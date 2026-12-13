package service

import (
	"context"
	"log/slog"
)

// EmbeddingRetryStore resets failed embeddings; see
// repository.EmbeddingRepository.RetryForUser.
type EmbeddingRetryStore interface {
	RetryForUser(ctx context.Context, userID, id int64) error
}

// IndexingService is the user-facing side of search indexing (chunk
// embeddings): whether it is enabled, and retrying failed documents. It
// works whether or not an API key is configured, so pages can explain the
// state either way.
type IndexingService struct {
	store   EmbeddingRetryStore
	enabled bool
	notify  func()
	logger  *slog.Logger
}

// NewIndexingService returns the service. enabled tells whether embedding
// workers run (an API key is configured). WithQueueNotifier wakes them
// after a retry.
func NewIndexingService(store EmbeddingRetryStore, enabled bool, logger *slog.Logger, opts ...Option) *IndexingService {
	o := applyOptions(opts)
	notify := o.notify
	if notify == nil {
		notify = func() {}
	}
	return &IndexingService{store: store, enabled: enabled, notify: notify, logger: logger}
}

// Enabled reports whether documents are being indexed.
func (s *IndexingService) Enabled() bool { return s.enabled }

// Retry queues the user's document whose indexing failed for another try.
// It returns models.ErrNotFound for a missing or foreign document and
// models.ErrInvalidState unless indexing failed.
func (s *IndexingService) Retry(ctx context.Context, userID, id int64) error {
	if err := s.store.RetryForUser(ctx, userID, id); err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "search indexing retry requested", "user_id", userID, "document_id", id)
	s.notify()
	return nil
}
