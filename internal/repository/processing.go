package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/nexusknox/studymate/internal/models"
)

// ProcessingRepository is the document processing queue used by the
// background workers. The queue is the documents table itself: workers
// claim pending rows with FOR UPDATE SKIP LOCKED, so several workers (or
// server processes) never pick the same document.
//
// Every state change after a claim is conditional on the document still
// being in 'processing' with the claimed attempt number. If the user
// deleted or retried the document meanwhile, the stale worker's update
// matches nothing and models.ErrNotFound is returned.
type ProcessingRepository struct {
	db *sql.DB
}

func NewProcessingRepository(db *sql.DB) *ProcessingRepository {
	return &ProcessingRepository{db: db}
}

// ClaimNext marks the oldest pending document as processing, increments
// its attempt count and returns it. It returns models.ErrNotFound when the
// queue is empty.
func (r *ProcessingRepository) ClaimNext(ctx context.Context, now time.Time) (*models.Document, error) {
	return oneDocument(r.db.QueryRowContext(ctx, `
		UPDATE documents
		SET status = 'processing', status_message = '', processing_attempts = processing_attempts + 1,
		    processing_started_at = $1
		WHERE id = (
			SELECT id FROM documents WHERE status = 'pending'
			ORDER BY created_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING `+documentColumns, now))
}

// Complete stores the chunks of a claimed document and marks it ready, in
// one transaction. Existing chunks (and so their embeddings) are replaced,
// and the document is queued for embedding.
func (r *ProcessingRepository) Complete(ctx context.Context, d *models.Document, res models.ProcessingResult, at time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var userID int64
	err = tx.QueryRowContext(ctx, `
		SELECT user_id FROM documents
		WHERE id = $1 AND status = 'processing' AND processing_attempts = $2
		FOR UPDATE`, d.ID, d.ProcessingAttempts).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock document: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM document_chunks WHERE document_id = $1`, d.ID); err != nil {
		return fmt.Errorf("delete old chunks: %w", err)
	}
	if err := insertChunks(ctx, tx, d.ID, userID, res.Chunks); err != nil {
		return err
	}

	var pages any
	if res.PageCount > 0 {
		pages = res.PageCount
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE documents
		SET status = 'ready', status_message = $2, processed_at = $3, processing_started_at = NULL,
		    page_count = $4, char_count = $5, chunk_count = $6,
		    embedding_status = 'pending', embedding_message = '', embedding_attempts = 0,
		    embedding_started_at = NULL, embedding_model = '', embedding_dimensions = NULL, embedded_at = NULL
		WHERE id = $1`, d.ID, res.Notice, at, pages, res.CharCount, len(res.Chunks)); err != nil {
		return fmt.Errorf("mark document ready: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// chunkBatch bounds the number of rows sent in one INSERT.
const chunkBatch = 500

func insertChunks(ctx context.Context, tx *sql.Tx, documentID, userID int64, chunks []models.DocumentChunk) error {
	for len(chunks) > 0 {
		n := min(len(chunks), chunkBatch)
		batch := chunks[:n]
		chunks = chunks[n:]

		idx := make([]int64, n)
		content := make([]string, n)
		starts := make([]int64, n)
		ends := make([]int64, n)
		pageStarts := make([]int64, n)
		pageEnds := make([]int64, n)
		sections := make([]string, n)
		for i, c := range batch {
			idx[i], content[i], sections[i] = int64(c.Index), c.Content, c.Section
			starts[i], ends[i] = int64(c.CharStart), int64(c.CharEnd)
			pageStarts[i], pageEnds[i] = int64(c.PageStart), int64(c.PageEnd)
		}
		// Arrays keep this a single parameterized statement per batch.
		// Page 0 means "no page" and is stored as NULL.
		_, err := tx.ExecContext(ctx, `
			INSERT INTO document_chunks
				(document_id, user_id, chunk_index, content, char_start, char_end, page_start, page_end, section)
			SELECT $1, $2, c.idx, c.content, c.char_start, c.char_end,
			       NULLIF(c.page_start, 0), NULLIF(c.page_end, 0), c.section
			FROM unnest($3::int[], $4::text[], $5::int[], $6::int[], $7::int[], $8::int[], $9::text[])
			     AS c(idx, content, char_start, char_end, page_start, page_end, section)`,
			documentID, userID, idx, content, starts, ends, pageStarts, pageEnds, sections)
		if err != nil {
			return fmt.Errorf("insert chunks: %w", err)
		}
	}
	return nil
}

// Fail marks a claimed document as failed with a message for the user.
func (r *ProcessingRepository) Fail(ctx context.Context, d *models.Document, message string) error {
	return r.finish(ctx, d, models.StatusFailed, message)
}

// Requeue returns a claimed document to the queue after a transient error.
// Its attempt count is kept, so repeated failures eventually fail it.
func (r *ProcessingRepository) Requeue(ctx context.Context, d *models.Document, message string) error {
	return r.finish(ctx, d, models.StatusPending, message)
}

func (r *ProcessingRepository) finish(ctx context.Context, d *models.Document, status models.DocumentStatus, message string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE documents
		SET status = $3, status_message = $4, processing_started_at = NULL
		WHERE id = $1 AND status = 'processing' AND processing_attempts = $2`,
		d.ID, d.ProcessingAttempts, status, message)
	if err != nil {
		return fmt.Errorf("update document status: %w", err)
	}
	return expectOne(res)
}

// RecoverStale handles documents left in 'processing' since before
// startedBefore, which happens when the server stops mid-run. Documents
// with attempts left go back to the queue; the rest fail with
// failMessage. It returns the number of documents changed.
func (r *ProcessingRepository) RecoverStale(ctx context.Context, startedBefore time.Time, maxAttempts int, failMessage string) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE documents
		SET status = CASE WHEN processing_attempts >= $2 THEN 'failed' ELSE 'pending' END,
		    status_message = CASE WHEN processing_attempts >= $2 THEN $3 ELSE '' END,
		    processing_started_at = NULL
		WHERE status = 'processing' AND (processing_started_at IS NULL OR processing_started_at < $1)`,
		startedBefore, maxAttempts, failMessage)
	if err != nil {
		return 0, fmt.Errorf("recover stale documents: %w", err)
	}
	return res.RowsAffected()
}
