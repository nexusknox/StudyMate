package testutil

import (
	"context"
	"sort"
	"time"

	"github.com/nexusknox/studymate/internal/models"
)

// RetryForUser mirrors repository.DocumentRepository.RetryForUser.
func (s *MemoryDocuments) RetryForUser(_ context.Context, userID, id int64) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.init()
	d, ok := s.m.documents[id]
	if !ok || d.UserID != userID {
		return models.ErrNotFound
	}
	switch d.Status {
	case models.StatusPending:
		return nil
	case models.StatusFailed:
		d.Status, d.StatusMessage, d.ProcessingAttempts, d.ProcessingStartedAt = models.StatusPending, "", 0, nil
		return nil
	}
	return models.ErrInvalidState
}

// SetStatus changes a document's status directly (test setup).
func (s *MemoryDocuments) SetStatus(id int64, status models.DocumentStatus, message string) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if d, ok := s.m.documents[id]; ok {
		d.Status, d.StatusMessage = status, message
	}
}

// Processing returns the processing queue view.
func (m *MemoryStore) Processing() *MemoryProcessing { return &MemoryProcessing{m: m} }

// Chunks returns the chunk store view.
func (m *MemoryStore) Chunks() *MemoryChunks { return &MemoryChunks{m: m} }

// MemoryProcessing implements the processing queue in memory with the
// same state rules as repository.ProcessingRepository.
type MemoryProcessing struct {
	m *MemoryStore
	// FailClaim and FailComplete make the corresponding calls fail.
	FailClaim    error
	FailComplete error
}

func (q *MemoryProcessing) ClaimNext(_ context.Context, now time.Time) (*models.Document, error) {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	q.m.init()
	if q.FailClaim != nil {
		return nil, q.FailClaim
	}
	var pending []*models.Document
	for _, d := range q.m.documents {
		if d.Status == models.StatusPending {
			pending = append(pending, d)
		}
	}
	if len(pending) == 0 {
		return nil, models.ErrNotFound
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].ID < pending[j].ID })
	d := pending[0]
	d.Status, d.StatusMessage = models.StatusProcessing, ""
	d.ProcessingAttempts++
	started := now
	d.ProcessingStartedAt = &started
	cp := *d
	return &cp, nil
}

// claimed returns the stored document if it is still in the claimed run.
func (q *MemoryProcessing) claimed(d *models.Document) (*models.Document, bool) {
	cur, ok := q.m.documents[d.ID]
	if !ok || cur.Status != models.StatusProcessing || cur.ProcessingAttempts != d.ProcessingAttempts {
		return nil, false
	}
	return cur, true
}

func (q *MemoryProcessing) Complete(_ context.Context, d *models.Document, res models.ProcessingResult, at time.Time) error {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	q.m.init()
	if q.FailComplete != nil {
		return q.FailComplete
	}
	cur, ok := q.claimed(d)
	if !ok {
		return models.ErrNotFound
	}
	chunks := make([]models.DocumentChunk, len(res.Chunks))
	for i, c := range res.Chunks {
		c.ID = q.m.id()
		c.DocumentID, c.UserID, c.CreatedAt = cur.ID, cur.UserID, at
		chunks[i] = c
	}
	q.m.chunks[cur.ID] = chunks
	processed := at
	cur.Status, cur.StatusMessage, cur.ProcessedAt, cur.ProcessingStartedAt = models.StatusReady, res.Notice, &processed, nil
	cur.PageCount, cur.CharCount, cur.ChunkCount = res.PageCount, res.CharCount, len(chunks)
	cur.EmbeddingStatus, cur.EmbeddingMessage, cur.EmbeddingAttempts = models.EmbeddingPending, "", 0
	cur.EmbeddingStartedAt, cur.EmbeddingModel, cur.EmbeddingDimensions, cur.EmbeddedAt = nil, "", 0, nil
	return nil
}

func (q *MemoryProcessing) Fail(_ context.Context, d *models.Document, message string) error {
	return q.finish(d, models.StatusFailed, message)
}

func (q *MemoryProcessing) Requeue(_ context.Context, d *models.Document, message string) error {
	return q.finish(d, models.StatusPending, message)
}

func (q *MemoryProcessing) finish(d *models.Document, status models.DocumentStatus, message string) error {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	q.m.init()
	cur, ok := q.claimed(d)
	if !ok {
		return models.ErrNotFound
	}
	cur.Status, cur.StatusMessage, cur.ProcessingStartedAt = status, message, nil
	return nil
}

func (q *MemoryProcessing) RecoverStale(_ context.Context, before time.Time, maxAttempts int, failMessage string) (int64, error) {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	q.m.init()
	var n int64
	for _, d := range q.m.documents {
		if d.Status != models.StatusProcessing || (d.ProcessingStartedAt != nil && !d.ProcessingStartedAt.Before(before)) {
			continue
		}
		if d.ProcessingAttempts >= maxAttempts {
			d.Status, d.StatusMessage = models.StatusFailed, failMessage
		} else {
			d.Status, d.StatusMessage = models.StatusPending, ""
		}
		d.ProcessingStartedAt = nil
		n++
	}
	return n, nil
}

// MemoryChunks implements the chunk store in memory.
type MemoryChunks struct{ m *MemoryStore }

func (c *MemoryChunks) ListForDocument(_ context.Context, userID, documentID int64, offset, limit int) ([]models.DocumentChunk, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.init()
	d, ok := c.m.documents[documentID]
	if !ok || d.UserID != userID {
		return nil, nil
	}
	all := c.m.chunks[documentID]
	if offset >= len(all) {
		return nil, nil
	}
	all = all[offset:]
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return append([]models.DocumentChunk(nil), all...), nil
}
