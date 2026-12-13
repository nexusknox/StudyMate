package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/nexusknox/studymate/internal/models"
)

// UsageRepository stores the AI token usage log.
type UsageRepository struct {
	db DBTX
}

func NewUsageRepository(db DBTX) *UsageRepository {
	return &UsageRepository{db: db}
}

// Record appends an entry to the usage log. A zero DocumentID is stored as
// NULL; a zero CreatedAt uses the database clock.
func (r *UsageRepository) Record(ctx context.Context, u models.AIUsage) error {
	var doc, at any
	if u.DocumentID != 0 {
		doc = u.DocumentID
	}
	if !u.CreatedAt.IsZero() {
		at = u.CreatedAt
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO ai_usage (user_id, document_id, operation, model, requests, prompt_tokens,
			completion_tokens, total_tokens, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE($9::timestamptz, now()))`,
		u.UserID, doc, u.Operation, u.Model, u.Requests, u.PromptTokens, u.CompletionTokens, u.TotalTokens, at)
	if err != nil {
		return fmt.Errorf("record ai usage: %w", err)
	}
	return nil
}

// TotalsForUser sums the user's usage since the given time, per operation
// and model.
func (r *UsageRepository) TotalsForUser(ctx context.Context, userID int64, since time.Time) ([]models.UsageTotal, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT operation, model, sum(requests), sum(prompt_tokens), sum(completion_tokens), sum(total_tokens)
		FROM ai_usage
		WHERE user_id = $1 AND created_at >= $2
		GROUP BY operation, model
		ORDER BY operation, model`, userID, since)
	if err != nil {
		return nil, fmt.Errorf("sum ai usage: %w", err)
	}
	defer rows.Close()
	var out []models.UsageTotal
	for rows.Next() {
		var t models.UsageTotal
		if err := rows.Scan(&t.Operation, &t.Model, &t.Requests, &t.PromptTokens, &t.CompletionTokens, &t.TotalTokens); err != nil {
			return nil, fmt.Errorf("scan ai usage: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
