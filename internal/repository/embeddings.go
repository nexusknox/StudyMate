package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nexusknox/studymate/internal/models"
)

// EmbeddingRepository is the embedding queue and vector storage. Like the
// processing queue it uses the documents table: workers claim documents
// whose chunks need embeddings with FOR UPDATE SKIP LOCKED, and every later
// write is conditional on the document still being in the claimed run
// (embedding_status 'processing' with the claimed attempt number).
// Re-processing a document replaces its chunks and resets the embedding
// state, so a stale worker's writes match nothing.
type EmbeddingRepository struct {
	db *sql.DB
}

func NewEmbeddingRepository(db *sql.DB) *EmbeddingRepository {
	return &EmbeddingRepository{db: db}
}

// StorageDimensions returns the dimension of the document_chunks.embedding
// column, which the configured embedding size must match.
func (r *EmbeddingRepository) StorageDimensions(ctx context.Context) (int, error) {
	var dims int
	err := r.db.QueryRowContext(ctx, `
		SELECT atttypmod FROM pg_attribute
		WHERE attrelid = 'document_chunks'::regclass AND attname = 'embedding' AND NOT attisdropped`).Scan(&dims)
	if err != nil {
		return 0, fmt.Errorf("read embedding column dimension: %w", err)
	}
	return dims, nil
}

// ClaimNext marks the oldest ready document waiting for embeddings as
// processing, increments its attempt count and returns it. It returns
// models.ErrNotFound when nothing is waiting.
func (r *EmbeddingRepository) ClaimNext(ctx context.Context, now time.Time) (*models.Document, error) {
	return oneDocument(r.db.QueryRowContext(ctx, `
		UPDATE documents
		SET embedding_status = 'processing', embedding_message = '',
		    embedding_attempts = embedding_attempts + 1, embedding_started_at = $1
		WHERE id = (
			SELECT id FROM documents
			WHERE embedding_status = 'pending' AND status = 'ready'
			ORDER BY processed_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING `+documentColumns, now))
}

// PendingChunks returns up to limit chunks of the document that have no
// embedding yet, in document order.
func (r *EmbeddingRepository) PendingChunks(ctx context.Context, documentID int64, limit int) ([]models.ChunkText, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, content FROM document_chunks
		WHERE document_id = $1 AND embedding IS NULL
		ORDER BY chunk_index
		LIMIT $2`, documentID, limit)
	if err != nil {
		return nil, fmt.Errorf("list chunks to embed: %w", err)
	}
	defer rows.Close()
	var out []models.ChunkText
	for rows.Next() {
		var c models.ChunkText
		if err := rows.Scan(&c.ID, &c.Content); err != nil {
			return nil, fmt.Errorf("scan chunk: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ClearEmbeddings removes the vectors of a claimed document's chunks, used
// when they were made with a different model or size.
func (r *EmbeddingRepository) ClearEmbeddings(ctx context.Context, d *models.Document) error {
	return r.inRun(ctx, d, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE document_chunks SET embedding = NULL WHERE document_id = $1`, d.ID); err != nil {
			return fmt.Errorf("clear embeddings: %w", err)
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE documents SET embedding_model = '', embedding_dimensions = NULL WHERE id = $1`, d.ID)
		return err
	})
}

// SaveEmbeddings stores vectors for chunks of a claimed document and
// records the model that made them. It also refreshes the run's start
// time, so a long document that keeps making progress is never treated as
// abandoned. Vectors for chunks that no longer exist are ignored.
func (r *EmbeddingRepository) SaveEmbeddings(ctx context.Context, d *models.Document, model string,
	vectors []models.ChunkEmbedding, now time.Time) error {
	if len(vectors) == 0 {
		return nil
	}
	ids := make([]int64, len(vectors))
	lits := make([]string, len(vectors))
	dims := len(vectors[0].Vector)
	for i, v := range vectors {
		if len(v.Vector) != dims {
			return fmt.Errorf("save embeddings: mixed vector sizes %d and %d", dims, len(v.Vector))
		}
		lit, err := VectorLiteral(v.Vector)
		if err != nil {
			return err
		}
		ids[i], lits[i] = v.ChunkID, lit
	}
	return r.inRun(ctx, d, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE document_chunks c SET embedding = v.embedding::vector
			FROM unnest($2::bigint[], $3::text[]) AS v(id, embedding)
			WHERE c.id = v.id AND c.document_id = $1`, d.ID, ids, lits)
		if err != nil {
			return fmt.Errorf("store embeddings: %w", err)
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE documents SET embedding_model = $2, embedding_dimensions = $3, embedding_started_at = $4
			WHERE id = $1`, d.ID, model, dims, now)
		return err
	})
}

// inRun runs fn in a transaction after locking the document, if it is
// still in the claimed embedding run; otherwise it returns
// models.ErrNotFound.
func (r *EmbeddingRepository) inRun(ctx context.Context, d *models.Document, fn func(tx *sql.Tx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var id int64
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM documents
		WHERE id = $1 AND embedding_status = 'processing' AND embedding_attempts = $2
		FOR UPDATE`, d.ID, d.EmbeddingAttempts).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock document: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// Complete marks a claimed document's embeddings ready. It returns
// models.ErrNotFound if the run is no longer current or a chunk still has
// no embedding.
func (r *EmbeddingRepository) Complete(ctx context.Context, d *models.Document, model string, dims int, at time.Time) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE documents
		SET embedding_status = 'ready', embedding_message = '', embedding_started_at = NULL,
		    embedding_model = $3, embedding_dimensions = $4, embedded_at = $5
		WHERE id = $1 AND embedding_status = 'processing' AND embedding_attempts = $2
		  AND NOT EXISTS (SELECT 1 FROM document_chunks WHERE document_id = $1 AND embedding IS NULL)`,
		d.ID, d.EmbeddingAttempts, model, dims, at)
	if err != nil {
		return fmt.Errorf("mark embeddings ready: %w", err)
	}
	return expectOne(res)
}

// Fail marks a claimed document's embeddings failed with a message for the
// user. Vectors already stored are kept, so a retry resumes.
func (r *EmbeddingRepository) Fail(ctx context.Context, d *models.Document, message string) error {
	return r.finish(ctx, d, models.EmbeddingFailed, message, true)
}

// Requeue puts a claimed document back in the queue. When countAttempt is
// false the run does not use up one of the document's attempts (used when
// the problem is the service configuration, not the document).
func (r *EmbeddingRepository) Requeue(ctx context.Context, d *models.Document, message string, countAttempt bool) error {
	return r.finish(ctx, d, models.EmbeddingPending, message, countAttempt)
}

func (r *EmbeddingRepository) finish(ctx context.Context, d *models.Document, status models.EmbeddingStatus,
	message string, countAttempt bool) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE documents
		SET embedding_status = $3, embedding_message = $4, embedding_started_at = NULL,
		    embedding_attempts = CASE WHEN $5 THEN embedding_attempts ELSE greatest(embedding_attempts - 1, 0) END
		WHERE id = $1 AND embedding_status = 'processing' AND embedding_attempts = $2`,
		d.ID, d.EmbeddingAttempts, status, message, countAttempt)
	if err != nil {
		return fmt.Errorf("update embedding status: %w", err)
	}
	return expectOne(res)
}

// RecoverStale handles documents left in embedding 'processing' with no
// progress since before startedBefore (the server stopped mid-run).
// Documents with attempts left go back to the queue; the rest fail with
// failMessage. It returns the number of documents changed.
func (r *EmbeddingRepository) RecoverStale(ctx context.Context, startedBefore time.Time, maxAttempts int, failMessage string) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE documents
		SET embedding_status = CASE WHEN embedding_attempts >= $2 THEN 'failed' ELSE 'pending' END,
		    embedding_message = CASE WHEN embedding_attempts >= $2 THEN $3 ELSE '' END,
		    embedding_started_at = NULL
		WHERE embedding_status = 'processing'
		  AND (embedding_started_at IS NULL OR embedding_started_at < $1)`,
		startedBefore, maxAttempts, failMessage)
	if err != nil {
		return 0, fmt.Errorf("recover stale embeddings: %w", err)
	}
	return res.RowsAffected()
}

// QueueOutdated queues documents whose embeddings were made with a
// different model or size than the given ones, so they are re-embedded
// (the worker clears the old vectors when it claims them). It returns the
// number of documents queued.
func (r *EmbeddingRepository) QueueOutdated(ctx context.Context, model string, dims int) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE documents
		SET embedding_status = 'pending', embedding_message = '', embedding_attempts = 0
		WHERE embedding_status IN ('ready', 'failed') AND embedding_model <> ''
		  AND (embedding_model <> $1 OR embedding_dimensions IS DISTINCT FROM $2)`, model, dims)
	if err != nil {
		return 0, fmt.Errorf("queue outdated embeddings: %w", err)
	}
	return res.RowsAffected()
}

// RetryForUser puts the user's document whose embeddings failed back in the
// queue with a fresh attempt count. It returns models.ErrNotFound for a
// missing or foreign document and models.ErrInvalidState unless the
// embeddings failed (retrying pending embeddings is a no-op).
func (r *EmbeddingRepository) RetryForUser(ctx context.Context, userID, id int64) error {
	var status models.EmbeddingStatus
	err := r.db.QueryRowContext(ctx, `
		WITH target AS (
			SELECT id, embedding_status FROM documents WHERE id = $1 AND user_id = $2
		), retried AS (
			UPDATE documents d
			SET embedding_status = 'pending', embedding_message = '', embedding_attempts = 0,
			    embedding_started_at = NULL
			FROM target
			WHERE d.id = target.id AND target.embedding_status = 'failed'
			RETURNING d.id
		)
		SELECT CASE WHEN EXISTS (SELECT 1 FROM retried) THEN 'pending' ELSE target.embedding_status END
		FROM target`, id, userID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("retry embeddings: %w", err)
	}
	if status != models.EmbeddingPending {
		return models.ErrInvalidState
	}
	return nil
}

// SearchSimilar returns the user's chunks nearest to the query vector by
// cosine distance, among chunks embedded with the given model. It uses the
// HNSW index with an iterative scan, so filtering by owner and model does
// not cut the result short.
func (r *EmbeddingRepository) SearchSimilar(ctx context.Context, userID int64, query []float32, model string, limit int) ([]models.ChunkMatch, error) {
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	lit, err := VectorLiteral(query)
	if err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL hnsw.iterative_scan = strict_order`); err != nil {
		return nil, fmt.Errorf("configure vector search: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT c.id, c.document_id, c.user_id, c.chunk_index, c.content, c.char_start, c.char_end,
		       c.page_start, c.page_end, c.section, c.created_at, d.title,
		       c.embedding <=> $2::vector AS distance
		FROM document_chunks c
		JOIN documents d ON d.id = c.document_id
		WHERE c.user_id = $1 AND c.embedding IS NOT NULL AND d.embedding_model = $3
		ORDER BY c.embedding <=> $2::vector, c.id
		LIMIT $4`, userID, lit, model, limit)
	if err != nil {
		return nil, fmt.Errorf("search similar chunks: %w", err)
	}
	defer rows.Close()
	var out []models.ChunkMatch
	for rows.Next() {
		var m models.ChunkMatch
		c := &m.Chunk
		var ps, pe sql.NullInt32
		if err := rows.Scan(&c.ID, &c.DocumentID, &c.UserID, &c.Index, &c.Content, &c.CharStart, &c.CharEnd,
			&ps, &pe, &c.Section, &c.CreatedAt, &m.DocumentTitle, &m.Distance); err != nil {
			return nil, fmt.Errorf("scan match: %w", err)
		}
		c.PageStart, c.PageEnd = int(ps.Int32), int(pe.Int32)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// VectorLiteral formats v in pgvector's text form, e.g. "[0.1,-2,3e-05]".
// Values are sent as text parameters and cast with ::vector, so no driver
// support for the type is needed.
func VectorLiteral(v []float32) (string, error) {
	if len(v) == 0 {
		return "", errors.New("vector is empty")
	}
	var b strings.Builder
	b.Grow(len(v) * 12)
	b.WriteByte('[')
	for i, f := range v {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return "", errors.New("vector contains a non-finite value")
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String(), nil
}
