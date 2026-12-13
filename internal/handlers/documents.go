package handlers

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strconv"

	"github.com/nexusknox/studymate/internal/filetype"
	"github.com/nexusknox/studymate/internal/middleware"
	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/render"
	"github.com/nexusknox/studymate/internal/service"
	"github.com/nexusknox/studymate/internal/storage"
)

// DocumentService is the document behaviour the handlers need.
type DocumentService interface {
	Upload(ctx context.Context, userID int64, in service.UploadInput) (*models.Document, error)
	Get(ctx context.Context, userID, id int64) (*models.Document, error)
	List(ctx context.Context, userID int64, f models.DocumentFilter) ([]models.Document, error)
	Rename(ctx context.Context, userID, id int64, title string) error
	Delete(ctx context.Context, userID, id int64) error
	Open(ctx context.Context, userID, id int64) (*models.Document, storage.File, error)
	Retry(ctx context.Context, userID, id int64) error
	Text(ctx context.Context, userID, id int64, page int) (*service.TextPage, error)
}

// uploadOverhead allows for the multipart framing and the other form fields
// on top of the file itself.
const uploadOverhead = 1 << 20

// UploadRequestLimit is the largest request body accepted for an upload of a
// file of at most maxFileBytes. Files slightly over the limit still reach
// the service and get a validation message on the form; bigger bodies are
// cut off while reading.
func UploadRequestLimit(maxFileBytes int64) int64 {
	return maxFileBytes + uploadOverhead
}

// pathID parses a positive integer path parameter.
func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

// formID parses an optional ID form/query value: "" is 0, anything that is
// not a positive integer is -1 (which never matches a record).
func formID(v string) int64 {
	if v == "" {
		return 0
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		return -1
	}
	return id
}

func currentUserID(r *http.Request) int64 {
	return middleware.UserFrom(r.Context()).ID
}

// notFoundOrError renders 404 for models.ErrNotFound (including other users'
// records) and 500 for anything else.
func (h *Handlers) notFoundOrError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, models.ErrNotFound) {
		h.NotFound(w, r)
		return
	}
	h.serverError(w, r, err)
}

// BodyTooLarge renders the response for request bodies over the upload limit.
func (h *Handlers) BodyTooLarge(w http.ResponseWriter, r *http.Request) {
	h.errorPage(w, r, http.StatusRequestEntityTooLarge, "File too large",
		"The file is larger than the "+service.FormatBytes(h.MaxUploadBytes)+
			" upload limit. Choose a smaller file and try again.")
}

// ListDocuments shows the user's documents, optionally filtered by
// collection or a search term.
func (h *Handlers) ListDocuments(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	q := r.URL.Query()
	filter := models.DocumentFilter{CollectionID: formID(q.Get("collection")), Query: q.Get("q")}

	var active *models.Collection
	if filter.CollectionID != 0 {
		c, err := h.Collections.Get(r.Context(), userID, filter.CollectionID)
		if err != nil {
			h.notFoundOrError(w, r, err)
			return
		}
		active = c
	}
	docs, err := h.Docs.List(r.Context(), userID, filter)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	collections, err := h.Collections.List(r.Context(), userID)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	p := h.page(w, r, "My documents", "documents")
	p.Form = map[string]string{"q": filter.Query}
	p.Data = map[string]any{
		"Documents":   docs,
		"Collections": collections,
		"Active":      active,
		"Filtered":    filter.Query != "" || active != nil,
	}
	h.Renderer.Render(w, http.StatusOK, "documents", p)
}

func (h *Handlers) renderUploadForm(w http.ResponseWriter, r *http.Request, status int, form map[string]string, errs map[string]string) {
	collections, err := h.Collections.List(r.Context(), currentUserID(r))
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	p := h.page(w, r, "Upload a document", "documents")
	p.Form = form
	p.Errors = errs
	p.Data = map[string]any{
		"Collections": collections,
		"MaxBytes":    h.MaxUploadBytes,
		"MaxSize":     service.FormatBytes(h.MaxUploadBytes),
		"Accept":      filetype.AcceptAttr,
	}
	h.Renderer.Render(w, status, "document_upload", p)
}

// UploadForm shows the upload page. ?collection= preselects a collection.
func (h *Handlers) UploadForm(w http.ResponseWriter, r *http.Request) {
	h.renderUploadForm(w, r, http.StatusOK, map[string]string{"collection_id": r.URL.Query().Get("collection")}, nil)
}

// UploadDocument handles the multipart upload form.
func (h *Handlers) UploadDocument(w http.ResponseWriter, r *http.Request) {
	// The CSRF middleware normally parsed the form already (within the same
	// limit); this covers requests that sent the token in a header.
	r.Body = http.MaxBytesReader(w, r.Body, UploadRequestLimit(h.MaxUploadBytes))
	if err := r.ParseMultipartForm(middleware.MultipartMemory); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			h.BodyTooLarge(w, r)
			return
		}
		h.badRequest(w, r)
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()

	in := service.UploadInput{
		Title:        r.PostForm.Get("title"),
		CollectionID: formID(r.PostForm.Get("collection_id")),
	}
	file, header, err := r.FormFile("file")
	switch {
	case err == nil:
		defer file.Close()
		in.Filename, in.Size, in.Content = header.Filename, header.Size, file
	case errors.Is(err, http.ErrMissingFile):
		// Content stays nil; the service reports "choose a file".
	default:
		h.badRequest(w, r)
		return
	}

	doc, err := h.Docs.Upload(r.Context(), currentUserID(r), in)
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		form := map[string]string{"title": in.Title, "collection_id": r.PostForm.Get("collection_id")}
		h.renderUploadForm(w, r, http.StatusUnprocessableEntity, form, ve.Fields)
		return
	}
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	h.flash.set(w, "document_uploaded")
	http.Redirect(w, r, "/documents/"+strconv.FormatInt(doc.ID, 10), http.StatusSeeOther)
}

// documentPage renders the document detail page.
func (h *Handlers) documentPage(w http.ResponseWriter, r *http.Request, status int, doc *models.Document, p *render.PageData) {
	userID := currentUserID(r)
	in, err := h.Collections.ForDocument(r.Context(), userID, doc.ID)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	all, err := h.Collections.List(r.Context(), userID)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	member := map[int64]bool{}
	for _, c := range in {
		member[c.ID] = true
	}
	var available []models.Collection
	for _, c := range all {
		if !member[c.ID] {
			available = append(available, c)
		}
	}
	if p.Form == nil {
		p.Form = map[string]string{"title": doc.Title}
	}
	p.Data = map[string]any{
		"Document":    doc,
		"Collections": in,
		"Available":   available,
		"HasAny":      len(all) > 0,
		// Whether search indexing runs, for explaining pending embeddings.
		"IndexingEnabled": h.indexingEnabled(),
	}
	h.Renderer.Render(w, status, "document", p)
}

// ShowDocument renders one of the user's documents.
func (h *Handlers) ShowDocument(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	doc, err := h.Docs.Get(r.Context(), currentUserID(r), id)
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.documentPage(w, r, http.StatusOK, doc, h.page(w, r, doc.Title, "documents"))
}

// RenameDocument changes a document's title.
func (h *Handlers) RenameDocument(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	userID := currentUserID(r)
	title := r.PostForm.Get("title")
	err := h.Docs.Rename(r.Context(), userID, id, title)
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		doc, gerr := h.Docs.Get(r.Context(), userID, id)
		if gerr != nil {
			h.notFoundOrError(w, r, gerr)
			return
		}
		p := h.page(w, r, doc.Title, "documents")
		p.Form = map[string]string{"title": title}
		p.Errors = ve.Fields
		h.documentPage(w, r, http.StatusUnprocessableEntity, doc, p)
		return
	}
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.flash.set(w, "document_renamed")
	http.Redirect(w, r, "/documents/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// DeleteDocument removes a document and its stored file.
func (h *Handlers) DeleteDocument(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	if err := h.Docs.Delete(r.Context(), currentUserID(r), id); err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.flash.set(w, "document_deleted")
	http.Redirect(w, r, "/documents", http.StatusSeeOther)
}

// DownloadDocument streams the original file as an attachment. The browser
// is told not to sniff or render it, so an uploaded file can never run as
// part of this site.
func (h *Handlers) DownloadDocument(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	doc, f, err := h.Docs.Open(r.Context(), currentUserID(r), id)
	if err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	defer f.Close()

	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": doc.OriginalFilename})
	if disposition == "" {
		disposition = "attachment"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", doc.ContentType)
	hdr.Set("Content-Disposition", disposition)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hdr.Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", doc.CreatedAt, f)
}

// AddDocumentToCollection files a document into one of the user's collections.
func (h *Handlers) AddDocumentToCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.NotFound(w, r)
		return
	}
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	collectionID := formID(r.PostForm.Get("collection_id"))
	if collectionID <= 0 {
		h.badRequest(w, r)
		return
	}
	if err := h.Collections.AddDocument(r.Context(), currentUserID(r), collectionID, id); err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	h.flash.set(w, "collection_added")
	http.Redirect(w, r, "/documents/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// RemoveDocumentFromCollection takes a document out of a collection. The
// optional "next" field (a local path) chooses where to go afterwards.
func (h *Handlers) RemoveDocumentFromCollection(w http.ResponseWriter, r *http.Request) {
	id, ok1 := pathID(r, "id")
	collectionID, ok2 := pathID(r, "collectionID")
	if !ok1 || !ok2 {
		h.NotFound(w, r)
		return
	}
	if err := parseForm(w, r); err != nil {
		h.badRequest(w, r)
		return
	}
	if err := h.Collections.RemoveDocument(r.Context(), currentUserID(r), collectionID, id); err != nil {
		h.notFoundOrError(w, r, err)
		return
	}
	next := safeRedirectPath(r.PostForm.Get("next"))
	if next == "" {
		next = "/documents/" + strconv.FormatInt(id, 10)
	}
	h.flash.set(w, "collection_removed")
	http.Redirect(w, r, next, http.StatusSeeOther)
}
