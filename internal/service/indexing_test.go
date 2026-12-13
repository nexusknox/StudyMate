package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/service"
	"github.com/nexusknox/studymate/internal/testutil"
)

func TestIndexingRetry(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	notified := 0
	svc := service.NewIndexingService(f.queue, true, testutil.DiscardLogger(), service.WithQueueNotifier(func() { notified++ }))
	if !svc.Enabled() {
		t.Fatal("should be enabled")
	}
	if err := svc.Retry(context.Background(), 1, d.ID); err != nil {
		t.Errorf("retrying pending indexing should be a no-op: %v", err)
	}
	f.queue.SetEmbeddingState(d.ID, models.EmbeddingFailed, "", 0)
	if err := svc.Retry(context.Background(), 2, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("retry by another user: %v", err)
	}
	if err := svc.Retry(context.Background(), 1, d.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t, d.ID); got.EmbeddingStatus != models.EmbeddingPending || notified != 2 {
		t.Errorf("after retry: status=%q notified=%d", got.EmbeddingStatus, notified)
	}
	f.embedNext(t, service.OutcomeDone)
	if err := svc.Retry(context.Background(), 1, d.ID); !errors.Is(err, models.ErrInvalidState) {
		t.Errorf("retry of ready indexing: %v", err)
	}
}
