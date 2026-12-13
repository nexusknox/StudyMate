package testutil

import (
	"context"
	"sort"
	"time"

	"github.com/nexusknox/studymate/internal/models"
)

// Embeddings returns the embedding queue view.
func (m *MemoryStore) Embeddings() *MemoryEmbeddings { return &MemoryEmbeddings{m: m} }

// Usage returns the AI usage log view.
func (m *MemoryStore) Usage() *MemoryUsage { return &MemoryUsage{m: m} }

// MemoryEmbeddings implements the embedding queue in memory with the same
// state rules as repository.EmbeddingRepository.
type MemoryEmbeddings struct {
	m *MemoryStore
	// FailClaim and FailSave make the corresponding calls fail.
	FailClaim error
	FailSave  error
}

func (q *MemoryEmbeddings) lock() func() {
	q.m.mu.Lock()
	q.m.init()
	return q.m.mu.Unlock
}

func (q *MemoryEmbeddings) ClaimNext(_ context.Context, now time.Time) (*models.Document, error) {
	defer q.lock()()
	if q.FailClaim != nil {
		return nil, q.FailClaim
	}
	var pending []*models.Document
	for _, d := range q.m.documents {
		if d.Status == models.StatusReady && d.EmbeddingStatus == models.EmbeddingPending {
			pending = append(pending, d)
		}
	}
	if len(pending) == 0 {
		return nil, models.ErrNotFound
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].ID < pending[j].ID })
	d := pending[0]
	d.EmbeddingStatus, d.EmbeddingMessage = models.EmbeddingProcessing, ""
	d.EmbeddingAttempts++
	started := now
	d.EmbeddingStartedAt = &started
	cp := *d
	return &cp, nil
}

func (q *MemoryEmbeddings) inRun(d *models.Document) (*models.Document, bool) {
	cur, ok := q.m.documents[d.ID]
	if !ok || cur.EmbeddingStatus != models.EmbeddingProcessing || cur.EmbeddingAttempts != d.EmbeddingAttempts {
		return nil, false
	}
	return cur, true
}

func (q *MemoryEmbeddings) PendingChunks(_ context.Context, documentID int64, limit int) ([]models.ChunkText, error) {
	defer q.lock()()
	var out []models.ChunkText
	for _, c := range q.m.chunks[documentID] {
		if q.m.vectors[c.ID] == nil && len(out) < limit {
			out = append(out, models.ChunkText{ID: c.ID, Content: c.Content})
		}
	}
	return out, nil
}

func (q *MemoryEmbeddings) ClearEmbeddings(_ context.Context, d *models.Document) error {
	defer q.lock()()
	cur, ok := q.inRun(d)
	if !ok {
		return models.ErrNotFound
	}
	for _, c := range q.m.chunks[d.ID] {
		delete(q.m.vectors, c.ID)
	}
	cur.EmbeddingModel, cur.EmbeddingDimensions = "", 0
	return nil
}

func (q *MemoryEmbeddings) SaveEmbeddings(_ context.Context, d *models.Document, model string, vectors []models.ChunkEmbedding, now time.Time) error {
	defer q.lock()()
	if q.FailSave != nil {
		return q.FailSave
	}
	cur, ok := q.inRun(d)
	if !ok {
		return models.ErrNotFound
	}
	if len(vectors) == 0 {
		return nil
	}
	exists := map[int64]bool{}
	for _, c := range q.m.chunks[d.ID] {
		exists[c.ID] = true
	}
	for _, v := range vectors {
		if exists[v.ChunkID] {
			q.m.vectors[v.ChunkID] = append([]float32(nil), v.Vector...)
		}
	}
	started := now
	cur.EmbeddingModel, cur.EmbeddingDimensions, cur.EmbeddingStartedAt = model, len(vectors[0].Vector), &started
	return nil
}

func (q *MemoryEmbeddings) Complete(_ context.Context, d *models.Document, model string, dims int, at time.Time) error {
	defer q.lock()()
	cur, ok := q.inRun(d)
	if !ok {
		return models.ErrNotFound
	}
	for _, c := range q.m.chunks[d.ID] {
		if q.m.vectors[c.ID] == nil {
			return models.ErrNotFound
		}
	}
	done := at
	cur.EmbeddingStatus, cur.EmbeddingMessage, cur.EmbeddingStartedAt = models.EmbeddingReady, "", nil
	cur.EmbeddingModel, cur.EmbeddingDimensions, cur.EmbeddedAt = model, dims, &done
	return nil
}

func (q *MemoryEmbeddings) Fail(_ context.Context, d *models.Document, message string) error {
	return q.finish(d, models.EmbeddingFailed, message, true)
}

func (q *MemoryEmbeddings) Requeue(_ context.Context, d *models.Document, message string, countAttempt bool) error {
	return q.finish(d, models.EmbeddingPending, message, countAttempt)
}

func (q *MemoryEmbeddings) finish(d *models.Document, status models.EmbeddingStatus, message string, countAttempt bool) error {
	defer q.lock()()
	cur, ok := q.inRun(d)
	if !ok {
		return models.ErrNotFound
	}
	cur.EmbeddingStatus, cur.EmbeddingMessage, cur.EmbeddingStartedAt = status, message, nil
	if !countAttempt && cur.EmbeddingAttempts > 0 {
		cur.EmbeddingAttempts--
	}
	return nil
}

func (q *MemoryEmbeddings) RecoverStale(_ context.Context, before time.Time, maxAttempts int, failMessage string) (int64, error) {
	defer q.lock()()
	var n int64
	for _, d := range q.m.documents {
		if d.EmbeddingStatus != models.EmbeddingProcessing || (d.EmbeddingStartedAt != nil && !d.EmbeddingStartedAt.Before(before)) {
			continue
		}
		if d.EmbeddingAttempts >= maxAttempts {
			d.EmbeddingStatus, d.EmbeddingMessage = models.EmbeddingFailed, failMessage
		} else {
			d.EmbeddingStatus, d.EmbeddingMessage = models.EmbeddingPending, ""
		}
		d.EmbeddingStartedAt = nil
		n++
	}
	return n, nil
}

func (q *MemoryEmbeddings) QueueOutdated(_ context.Context, model string, dims int) (int64, error) {
	defer q.lock()()
	var n int64
	for _, d := range q.m.documents {
		if (d.EmbeddingStatus == models.EmbeddingReady || d.EmbeddingStatus == models.EmbeddingFailed) &&
			d.EmbeddingModel != "" && (d.EmbeddingModel != model || d.EmbeddingDimensions != dims) {
			d.EmbeddingStatus, d.EmbeddingMessage, d.EmbeddingAttempts = models.EmbeddingPending, "", 0
			n++
		}
	}
	return n, nil
}

// RetryForUser mirrors repository.EmbeddingRepository.RetryForUser.
func (q *MemoryEmbeddings) RetryForUser(_ context.Context, userID, id int64) error {
	defer q.lock()()
	d, ok := q.m.documents[id]
	if !ok || d.UserID != userID {
		return models.ErrNotFound
	}
	switch d.EmbeddingStatus {
	case models.EmbeddingPending:
		return nil
	case models.EmbeddingFailed:
		d.EmbeddingStatus, d.EmbeddingMessage, d.EmbeddingAttempts, d.EmbeddingStartedAt = models.EmbeddingPending, "", 0, nil
		return nil
	}
	return models.ErrInvalidState
}

// Vector returns the stored embedding of a chunk, or nil.
func (q *MemoryEmbeddings) Vector(chunkID int64) []float32 {
	defer q.lock()()
	return q.m.vectors[chunkID]
}

// SetEmbeddingState changes a document's embedding fields directly (test
// setup).
func (q *MemoryEmbeddings) SetEmbeddingState(id int64, status models.EmbeddingStatus, model string, dims int) {
	defer q.lock()()
	if d, ok := q.m.documents[id]; ok {
		d.EmbeddingStatus, d.EmbeddingModel, d.EmbeddingDimensions = status, model, dims
	}
}

// MemoryUsage implements the AI usage log in memory.
type MemoryUsage struct{ m *MemoryStore }

func (u *MemoryUsage) Record(_ context.Context, e models.AIUsage) error {
	u.m.mu.Lock()
	defer u.m.mu.Unlock()
	u.m.usage = append(u.m.usage, e)
	return nil
}

// Entries returns the recorded usage.
func (u *MemoryUsage) Entries() []models.AIUsage {
	u.m.mu.Lock()
	defer u.m.mu.Unlock()
	return append([]models.AIUsage(nil), u.m.usage...)
}
