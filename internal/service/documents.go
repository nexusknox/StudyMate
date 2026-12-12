package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/nexusknox/studymate/internal/filetype"
	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/storage"
	"github.com/nexusknox/studymate/internal/validation"
)

// DocumentStore is the document persistence the services need. Every method
// is scoped to one user.
type DocumentStore interface {
	Create(ctx context.Context, d *models.Document, collectionID int64) error
	GetForUser(ctx context.Context, userID, id int64) (*models.Document, error)
	ListForUser(ctx context.Context, userID int64, f models.DocumentFilter) ([]models.Document, error)
	UpdateTitle(ctx context.Context, userID, id int64, title string) error
	DeleteForUser(ctx context.Context, userID, id int64) (*models.Document, error)
	RetryForUser(ctx context.Context, userID, id int64) error
}

// ChunkStore reads a user's document chunks.
type ChunkStore interface {
	ListForDocument(ctx context.Context, userID, documentID int64, offset, limit int) ([]models.DocumentChunk, error)
}

// Document field limits.
const (
	MaxTitleLength = 200
	// ChunksPerPage is the page size of the extracted text view.
	ChunksPerPage = 20
)

// DocumentService manages uploaded documents: validation, storage on disk
// and metadata in the database.
type DocumentService struct {
	docs           DocumentStore
	collections    CollectionStore
	chunks         ChunkStore
	files          storage.Store
	maxUploadBytes int64
	logger         *slog.Logger
	notify         func()
}

func NewDocumentService(docs DocumentStore, collections CollectionStore, chunks ChunkStore, files storage.Store,
	maxUploadBytes int64, logger *slog.Logger, opts ...Option) *DocumentService {
	o := applyOptions(opts)
	notify := o.notify
	if notify == nil {
		notify = func() {}
	}
	return &DocumentService{docs: docs, collections: collections, chunks: chunks, files: files,
		maxUploadBytes: maxUploadBytes, logger: logger, notify: notify}
}

// MaxUploadBytes is the configured per-file limit.
func (s *DocumentService) MaxUploadBytes() int64 { return s.maxUploadBytes }

// UploadContent is an uploaded file body. multipart.File satisfies it.
type UploadContent interface {
	io.Reader
	io.ReaderAt
	io.Seeker
}

// UploadInput is the upload form.
type UploadInput struct {
	Filename string
	Size     int64
	// Content is nil when no file was chosen.
	Content UploadContent
	// Title is optional; the file name is used when it is blank.
	Title string
	// CollectionID optionally files the document into one of the user's
	// collections.
	CollectionID int64
}

// Upload validates the file, stores it on disk and records its metadata.
// The document starts in the pending processing state.
func (s *DocumentService) Upload(ctx context.Context, userID int64, in UploadInput) (*models.Document, error) {
	v := validation.New()
	title := strings.TrimSpace(in.Title)
	v.Check(validation.LengthBetween(title, 0, MaxTitleLength), "title",
		fmt.Sprintf("Title must be at most %d characters.", MaxTitleLength))

	var ft filetype.Type
	switch {
	case in.Content == nil:
		v.Add("file", "Choose a file to upload.")
	case in.Size > s.maxUploadBytes:
		v.Add("file", fmt.Sprintf("The file is larger than the %s upload limit.", FormatBytes(s.maxUploadBytes)))
	default:
		var err error
		ft, err = filetype.Detect(in.Filename, in.Content, in.Size)
		if msg := fileProblem(err); msg != "" {
			v.Add("file", msg)
		} else if err != nil {
			return nil, err
		}
	}
	if in.CollectionID != 0 {
		if _, err := s.collections.GetForUser(ctx, userID, in.CollectionID); errors.Is(err, models.ErrNotFound) {
			v.Add("collection_id", "Choose one of your collections.")
		} else if err != nil {
			return nil, err
		}
	}
	if !v.Valid() {
		return nil, &ValidationError{Fields: v.Errors}
	}

	filename := filetype.CleanFilename(in.Filename)
	if title == "" {
		title = truncateRunes(filetype.Title(filename), MaxTitleLength)
	}

	if _, err := in.Content.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind upload: %w", err)
	}
	// The limit guards against content longer than the declared size.
	obj, err := s.files.Save(ctx, userID, io.LimitReader(in.Content, s.maxUploadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("store upload: %w", err)
	}
	if obj.Size != in.Size || obj.Size > s.maxUploadBytes {
		s.removeFile(ctx, obj.Key)
		return nil, fieldError("file", "The upload was incomplete. Please try again.")
	}

	d := &models.Document{
		UserID:           userID,
		Title:            title,
		OriginalFilename: filename,
		StorageKey:       obj.Key,
		FileType:         ft.Name,
		ContentType:      ft.ContentType,
		SizeBytes:        obj.Size,
		ChecksumSHA256:   obj.SHA256,
	}
	if err := s.docs.Create(ctx, d, in.CollectionID); err != nil {
		// Never leave an orphaned file behind.
		s.removeFile(ctx, obj.Key)
		if errors.Is(err, models.ErrNotFound) { // collection deleted meanwhile
			return nil, fieldError("collection_id", "Choose one of your collections.")
		}
		return nil, err
	}
	s.logger.InfoContext(ctx, "document uploaded", "user_id", userID, "document_id", d.ID,
		"file_type", d.FileType, "size_bytes", d.SizeBytes)
	s.notify()
	return d, nil
}

func fileProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, filetype.ErrUnsupportedType):
		return "Only PDF, DOCX, TXT and Markdown (.md) files are supported."
	case errors.Is(err, filetype.ErrEmpty):
		return "The file is empty."
	case errors.Is(err, filetype.ErrContentMismatch):
		return "The file's contents do not match its extension. Upload a real PDF, DOCX, " +
			"or UTF-8 text/Markdown file."
	}
	return ""
}

func (s *DocumentService) removeFile(ctx context.Context, key string) {
	// Use a fresh context: cleanup must happen even if the request was cancelled.
	if err := s.files.Delete(context.WithoutCancel(ctx), key); err != nil {
		s.logger.ErrorContext(ctx, "could not remove stored file", "storage_key", key, "err", err)
	}
}

// Get returns the user's document or models.ErrNotFound.
func (s *DocumentService) Get(ctx context.Context, userID, id int64) (*models.Document, error) {
	return s.docs.GetForUser(ctx, userID, id)
}

// List returns the user's documents, newest first.
func (s *DocumentService) List(ctx context.Context, userID int64, f models.DocumentFilter) ([]models.Document, error) {
	f.Query = truncateRunes(strings.TrimSpace(f.Query), 100)
	return s.docs.ListForUser(ctx, userID, f)
}

// Rename changes the document's display title.
func (s *DocumentService) Rename(ctx context.Context, userID, id int64, title string) error {
	title = strings.TrimSpace(title)
	if !validation.LengthBetween(title, 1, MaxTitleLength) {
		return fieldError("title", fmt.Sprintf("Enter a title (up to %d characters).", MaxTitleLength))
	}
	return s.docs.UpdateTitle(ctx, userID, id, title)
}

// Delete removes the document's metadata and then its file. The database
// row goes first so no record ever points at a missing file; a file that
// cannot be removed is logged.
func (s *DocumentService) Delete(ctx context.Context, userID, id int64) error {
	d, err := s.docs.DeleteForUser(ctx, userID, id)
	if err != nil {
		return err
	}
	s.removeFile(ctx, d.StorageKey)
	s.logger.InfoContext(ctx, "document deleted", "user_id", userID, "document_id", id)
	return nil
}

// Retry queues a document whose processing failed for another attempt. It
// returns models.ErrInvalidState if the document has not failed.
func (s *DocumentService) Retry(ctx context.Context, userID, id int64) error {
	if err := s.docs.RetryForUser(ctx, userID, id); err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "document processing retry requested", "user_id", userID, "document_id", id)
	s.notify()
	return nil
}

// TextPage is one page of a document's extracted text.
type TextPage struct {
	Document *models.Document
	Chunks   []models.DocumentChunk
	// Page is 1-based; Pages is the total number of pages (0 if none).
	Page, Pages int
}

// Text returns a page of the document's chunks. Pages out of range are
// clamped.
func (s *DocumentService) Text(ctx context.Context, userID, id int64, page int) (*TextPage, error) {
	d, err := s.docs.GetForUser(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	pages := (d.ChunkCount + ChunksPerPage - 1) / ChunksPerPage
	page = max(1, min(page, pages))
	tp := &TextPage{Document: d, Page: page, Pages: pages}
	if pages == 0 {
		return tp, nil
	}
	tp.Chunks, err = s.chunks.ListForDocument(ctx, userID, id, (page-1)*ChunksPerPage, ChunksPerPage)
	if err != nil {
		return nil, err
	}
	return tp, nil
}

// Open returns the document and its file for download. The caller must
// close the file.
func (s *DocumentService) Open(ctx context.Context, userID, id int64) (*models.Document, storage.File, error) {
	d, err := s.docs.GetForUser(ctx, userID, id)
	if err != nil {
		return nil, nil, err
	}
	f, err := s.files.Open(ctx, d.StorageKey)
	if errors.Is(err, storage.ErrNotFound) {
		s.logger.ErrorContext(ctx, "stored file missing", "document_id", d.ID, "storage_key", d.StorageKey)
		return nil, nil, models.ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	return d, f, nil
}

// FormatBytes renders a byte count such as "25 MB" or "312 KB".
func FormatBytes(n int64) string {
	const unit = 1024
	switch {
	case n >= unit*unit:
		mb := float64(n) / (unit * unit)
		if mb == float64(int64(mb)) {
			return fmt.Sprintf("%d MB", int64(mb))
		}
		return fmt.Sprintf("%.1f MB", mb)
	case n >= unit:
		return fmt.Sprintf("%d KB", (n+unit/2)/unit)
	}
	return fmt.Sprintf("%d bytes", n)
}

// truncateRunes shortens s to at most n runes.
func truncateRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
