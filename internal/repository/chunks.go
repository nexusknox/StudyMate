package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/nexusknox/studymate/internal/models"
)

// ChunkRepository reads document chunks. Every query is scoped by user_id.
type ChunkRepository struct {
	db DBTX
}

func NewChunkRepository(db DBTX) *ChunkRepository {
	return &ChunkRepository{db: db}
}

// ListForDocument returns a page of the user's document's chunks in
// document order. A foreign document yields no chunks.
func (r *ChunkRepository) ListForDocument(ctx context.Context, userID, documentID int64, offset, limit int) ([]models.DocumentChunk, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, document_id, user_id, chunk_index, content, char_start, char_end,
		       page_start, page_end, section, created_at
		FROM document_chunks
		WHERE document_id = $1 AND user_id = $2
		ORDER BY chunk_index
		OFFSET $3 LIMIT $4`, documentID, userID, offset, limit)
	if err != nil {
		return nil, fmt.Errorf("list chunks: %w", err)
	}
	defer rows.Close()
	var out []models.DocumentChunk
	for rows.Next() {
		var c models.DocumentChunk
		var ps, pe sql.NullInt32
		if err := rows.Scan(&c.ID, &c.DocumentID, &c.UserID, &c.Index, &c.Content, &c.CharStart, &c.CharEnd,
			&ps, &pe, &c.Section, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan chunk: %w", err)
		}
		c.PageStart, c.PageEnd = int(ps.Int32), int(pe.Int32)
		out = append(out, c)
	}
	return out, rows.Err()
}
