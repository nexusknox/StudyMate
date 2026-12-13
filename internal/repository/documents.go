package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nexusknox/studymate/internal/models"
)

// DocumentRepository persists document metadata. Every query that reads or
// changes an existing document is scoped by user_id, so one user can never
// see or modify another user's documents.
type DocumentRepository struct {
	db DBTX
}

func NewDocumentRepository(db DBTX) *DocumentRepository {
	return &DocumentRepository{db: db}
}

const documentColumns = `id, user_id, title, original_filename, storage_key, file_type, content_type,
	size_bytes, checksum_sha256, status, status_message, processed_at, processing_attempts,
	processing_started_at, page_count, char_count, chunk_count, embedding_status, embedding_message,
	embedding_attempts, embedding_started_at, embedding_model, embedding_dimensions, embedded_at,
	created_at, updated_at`

func scanDocument(row scanner) (*models.Document, error) {
	var d models.Document
	var processed, started, embedStarted, embedded sql.NullTime
	var pages, dims sql.NullInt32
	err := row.Scan(&d.ID, &d.UserID, &d.Title, &d.OriginalFilename, &d.StorageKey, &d.FileType,
		&d.ContentType, &d.SizeBytes, &d.ChecksumSHA256, &d.Status, &d.StatusMessage, &processed,
		&d.ProcessingAttempts, &started, &pages, &d.CharCount, &d.ChunkCount, &d.EmbeddingStatus,
		&d.EmbeddingMessage, &d.EmbeddingAttempts, &embedStarted, &d.EmbeddingModel, &dims, &embedded,
		&d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		return nil, err
	}
	d.ProcessedAt = timePtr(processed)
	d.ProcessingStartedAt = timePtr(started)
	d.PageCount = int(pages.Int32)
	d.EmbeddingStartedAt = timePtr(embedStarted)
	d.EmbeddedAt = timePtr(embedded)
	d.EmbeddingDimensions = int(dims.Int32)
	return &d, nil
}

func timePtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

func oneDocument(row *sql.Row) (*models.Document, error) {
	d, err := scanDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, models.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("select document: %w", err)
	}
	return d, nil
}

// Create inserts d and fills in its ID, status and timestamps. When
// collectionID is non-zero the document is added to that collection in the
// same statement; models.ErrNotFound is returned if the collection does not
// belong to d.UserID.
func (r *DocumentRepository) Create(ctx context.Context, d *models.Document, collectionID int64) error {
	err := r.db.QueryRowContext(ctx, `
		WITH doc AS (
			INSERT INTO documents (user_id, title, original_filename, storage_key, file_type,
				content_type, size_bytes, checksum_sha256)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			RETURNING id, user_id, status, status_message, created_at, updated_at
		), link AS (
			INSERT INTO collection_documents (collection_id, document_id, user_id)
			SELECT $9::bigint, doc.id, doc.user_id FROM doc WHERE $9::bigint > 0
		)
		SELECT id, status, status_message, created_at, updated_at FROM doc`,
		d.UserID, d.Title, d.OriginalFilename, d.StorageKey, d.FileType, d.ContentType,
		d.SizeBytes, d.ChecksumSHA256, collectionID,
	).Scan(&d.ID, &d.Status, &d.StatusMessage, &d.CreatedAt, &d.UpdatedAt)
	if foreignKeyViolation(err) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("insert document: %w", err)
	}
	d.EmbeddingStatus = models.EmbeddingNone
	return nil
}

// GetForUser returns the user's document, or models.ErrNotFound if it does
// not exist or belongs to someone else.
func (r *DocumentRepository) GetForUser(ctx context.Context, userID, id int64) (*models.Document, error) {
	return oneDocument(r.db.QueryRowContext(ctx,
		`SELECT `+documentColumns+` FROM documents WHERE id = $1 AND user_id = $2`, id, userID))
}

// ListForUser returns the user's documents, newest first.
func (r *DocumentRepository) ListForUser(ctx context.Context, userID int64, f models.DocumentFilter) ([]models.Document, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	pattern := ""
	if q := strings.TrimSpace(f.Query); q != "" {
		pattern = "%" + escapeLike(q) + "%"
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+documentColumns+` FROM documents d
		WHERE d.user_id = $1
		  AND ($2::bigint = 0 OR EXISTS (
		        SELECT 1 FROM collection_documents cd
		        WHERE cd.document_id = d.id AND cd.collection_id = $2 AND cd.user_id = $1))
		  AND ($3::text = '' OR d.title ILIKE $3 OR d.original_filename ILIKE $3)
		ORDER BY d.created_at DESC, d.id DESC
		LIMIT $4`, userID, f.CollectionID, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("list documents: %w", err)
	}
	defer rows.Close()
	var out []models.Document
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, fmt.Errorf("scan document: %w", err)
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// UpdateTitle renames the user's document.
func (r *DocumentRepository) UpdateTitle(ctx context.Context, userID, id int64, title string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE documents SET title = $3 WHERE id = $1 AND user_id = $2`, id, userID, title)
	if err != nil {
		return fmt.Errorf("update document title: %w", err)
	}
	return expectOne(res)
}

// DeleteForUser removes the user's document and returns it, so the caller
// can remove the stored file.
func (r *DocumentRepository) DeleteForUser(ctx context.Context, userID, id int64) (*models.Document, error) {
	return oneDocument(r.db.QueryRowContext(ctx,
		`DELETE FROM documents WHERE id = $1 AND user_id = $2 RETURNING `+documentColumns, id, userID))
}

// RetryForUser puts the user's failed document back in the processing
// queue with a fresh attempt count. It returns models.ErrNotFound for a
// missing or foreign document and models.ErrInvalidState when it is being
// processed or is ready. Retrying a document that is already pending is a
// no-op.
func (r *DocumentRepository) RetryForUser(ctx context.Context, userID, id int64) error {
	var status models.DocumentStatus
	err := r.db.QueryRowContext(ctx, `
		WITH target AS (
			SELECT id, status FROM documents WHERE id = $1 AND user_id = $2
		), retried AS (
			UPDATE documents d
			SET status = 'pending', status_message = '', processing_attempts = 0,
			    processing_started_at = NULL
			FROM target
			WHERE d.id = target.id AND target.status = 'failed'
			RETURNING d.id
		)
		SELECT CASE WHEN EXISTS (SELECT 1 FROM retried) THEN 'pending' ELSE target.status END
		FROM target`, id, userID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("retry document: %w", err)
	}
	if status != models.StatusPending {
		return models.ErrInvalidState
	}
	return nil
}

// escapeLike escapes the LIKE wildcards in s (the default escape is '\').
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
