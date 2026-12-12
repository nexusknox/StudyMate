package repository_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/repository"
	"github.com/nexusknox/studymate/internal/testutil"
)

func sampleResult() models.ProcessingResult {
	return models.ProcessingResult{
		PageCount: 2,
		CharCount: 42,
		Notice:    "Only the first part was processed.",
		Chunks: []models.DocumentChunk{
			{Index: 0, Content: "First chunk on page one.", CharStart: 0, CharEnd: 24, PageStart: 1, PageEnd: 1, Section: "Intro"},
			{Index: 1, Content: "Second chunk \u00E9t\u00E9.", CharStart: 20, CharEnd: 38, PageStart: 1, PageEnd: 2},
		},
	}
}

func TestProcessingQueueLifecycle(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	docs := repository.NewDocumentRepository(db)
	queue := repository.NewProcessingRepository(db)
	chunks := repository.NewChunkRepository(db)
	ctx := context.Background()
	alice := createUser(t, users, "alice@example.com")
	bob := createUser(t, users, "bob@example.com")

	if _, err := queue.ClaimNext(ctx, time.Now()); !errors.Is(err, models.ErrNotFound) {
		t.Fatalf("empty queue: %v", err)
	}

	first := newDocument(alice.ID, "first")
	second := newDocument(bob.ID, "second")
	for _, d := range []*models.Document{first, second} {
		if err := docs.Create(ctx, d, 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	claimed, err := queue.ClaimNext(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.ID != first.ID || claimed.Status != models.StatusProcessing || claimed.ProcessingAttempts != 1 ||
		claimed.ProcessingStartedAt == nil || !claimed.ProcessingStartedAt.Equal(now) {
		t.Fatalf("claimed oldest pending: %+v", claimed)
	}

	// Complete stores chunks and marks the document ready.
	res := sampleResult()
	if err := queue.Complete(ctx, claimed, res, now); err != nil {
		t.Fatal(err)
	}
	got, _ := docs.GetForUser(ctx, alice.ID, first.ID)
	if got.Status != models.StatusReady || got.StatusMessage != res.Notice || got.PageCount != 2 ||
		got.CharCount != 42 || got.ChunkCount != 2 || got.ProcessedAt == nil || got.ProcessingStartedAt != nil {
		t.Fatalf("ready document: %+v", got)
	}
	list, err := chunks.ListForDocument(ctx, alice.ID, first.ID, 0, 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("chunks: %v %v", list, err)
	}
	if c := list[1]; c.Content != "Second chunk \u00E9t\u00E9." || c.PageStart != 1 || c.PageEnd != 2 || c.Section != "" ||
		c.UserID != alice.ID || c.CharStart != 20 {
		t.Errorf("chunk round trip: %+v", c)
	}
	if page, _ := chunks.ListForDocument(ctx, alice.ID, first.ID, 1, 10); len(page) != 1 || page[0].Index != 1 {
		t.Errorf("offset: %+v", page)
	}
	if foreign, _ := chunks.ListForDocument(ctx, bob.ID, first.ID, 0, 10); len(foreign) != 0 {
		t.Error("bob listed alice's chunks")
	}

	// A completed claim cannot be completed or failed again.
	if err := queue.Complete(ctx, claimed, res, now); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("second Complete: %v", err)
	}
	if err := queue.Fail(ctx, claimed, "x"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Fail after Complete: %v", err)
	}

	// Fail, then retry (owner only) puts it back with a fresh attempt count.
	claimed2, err := queue.ClaimNext(ctx, now)
	if err != nil || claimed2.ID != second.ID {
		t.Fatalf("claim second: %+v %v", claimed2, err)
	}
	if err := queue.Fail(ctx, claimed2, "The file is damaged."); err != nil {
		t.Fatal(err)
	}
	got, _ = docs.GetForUser(ctx, bob.ID, second.ID)
	if got.Status != models.StatusFailed || got.StatusMessage != "The file is damaged." || got.ProcessingAttempts != 1 {
		t.Fatalf("failed document: %+v", got)
	}
	if err := docs.RetryForUser(ctx, alice.ID, second.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("alice retried bob's document: %v", err)
	}
	if err := docs.RetryForUser(ctx, alice.ID, first.ID); !errors.Is(err, models.ErrInvalidState) {
		t.Errorf("retry of a ready document: %v", err)
	}
	if err := docs.RetryForUser(ctx, bob.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = docs.GetForUser(ctx, bob.ID, second.ID)
	if got.Status != models.StatusPending || got.StatusMessage != "" || got.ProcessingAttempts != 0 {
		t.Fatalf("retried document: %+v", got)
	}
	if err := docs.RetryForUser(ctx, bob.ID, second.ID); err != nil {
		t.Errorf("retrying a pending document should be a no-op: %v", err)
	}

	// Requeue keeps the attempt count.
	claimed3, _ := queue.ClaimNext(ctx, now)
	if err := queue.Requeue(ctx, claimed3, "Temporary problem"); err != nil {
		t.Fatal(err)
	}
	got, _ = docs.GetForUser(ctx, bob.ID, second.ID)
	if got.Status != models.StatusPending || got.ProcessingAttempts != 1 || got.StatusMessage != "Temporary problem" {
		t.Fatalf("requeued: %+v", got)
	}

	// Deleting a document removes its chunks.
	if _, err := docs.DeleteForUser(ctx, alice.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRowContext(ctx, `SELECT count(*) FROM document_chunks WHERE document_id = $1`, first.ID).Scan(&n)
	if n != 0 {
		t.Errorf("%d chunks left after delete", n)
	}
}

func TestProcessingCompleteAfterDeleteOrRetry(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	docs := repository.NewDocumentRepository(db)
	queue := repository.NewProcessingRepository(db)
	ctx := context.Background()
	u := createUser(t, users, "u@example.com")

	d := newDocument(u.ID, "gone")
	docs.Create(ctx, d, 0)
	claimed, _ := queue.ClaimNext(ctx, time.Now())
	docs.DeleteForUser(ctx, u.ID, d.ID)
	if err := queue.Complete(ctx, claimed, sampleResult(), time.Now()); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("complete deleted document: %v", err)
	}

	// A stale worker (older attempt) must not overwrite a newer run.
	d2 := newDocument(u.ID, "rerun")
	docs.Create(ctx, d2, 0)
	stale, _ := queue.ClaimNext(ctx, time.Now())
	queue.Fail(ctx, stale, "failed")
	docs.RetryForUser(ctx, u.ID, d2.ID)
	fresh, _ := queue.ClaimNext(ctx, time.Now())
	fresh.ProcessingAttempts = 99 // simulate a different claim
	if err := queue.Complete(ctx, fresh, sampleResult(), time.Now()); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("mismatched attempt completed: %v", err)
	}
}

func TestProcessingRecoverStale(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	docs := repository.NewDocumentRepository(db)
	queue := repository.NewProcessingRepository(db)
	ctx := context.Background()
	u := createUser(t, users, "u@example.com")

	old := time.Now().Add(-time.Hour)
	retryable := newDocument(u.ID, "retryable")
	exhausted := newDocument(u.ID, "exhausted")
	fresh := newDocument(u.ID, "fresh")
	for _, d := range []*models.Document{retryable, exhausted, fresh} {
		docs.Create(ctx, d, 0)
	}
	db.ExecContext(ctx, `UPDATE documents SET status = 'processing', processing_attempts = 1, processing_started_at = $2 WHERE id = $1`, retryable.ID, old)
	db.ExecContext(ctx, `UPDATE documents SET status = 'processing', processing_attempts = 3, processing_started_at = $2 WHERE id = $1`, exhausted.ID, old)
	db.ExecContext(ctx, `UPDATE documents SET status = 'processing', processing_attempts = 1, processing_started_at = now() WHERE id = $1`, fresh.ID)

	n, err := queue.RecoverStale(ctx, time.Now().Add(-10*time.Minute), 3, "Processing was interrupted.")
	if err != nil || n != 2 {
		t.Fatalf("recovered %d, %v", n, err)
	}
	for id, want := range map[int64]models.DocumentStatus{retryable.ID: models.StatusPending, exhausted.ID: models.StatusFailed, fresh.ID: models.StatusProcessing} {
		got, _ := docs.GetForUser(ctx, u.ID, id)
		if got.Status != want {
			t.Errorf("document %q: status %s, want %s", got.Title, got.Status, want)
		}
		if want == models.StatusFailed && got.StatusMessage != "Processing was interrupted." {
			t.Errorf("failed message: %q", got.StatusMessage)
		}
	}
}

func TestProcessingConcurrentClaimsNeverOverlap(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	docs := repository.NewDocumentRepository(db)
	queue := repository.NewProcessingRepository(db)
	ctx := context.Background()
	u := createUser(t, users, "u@example.com")
	const total = 20
	for i := 0; i < total; i++ {
		docs.Create(ctx, newDocument(u.ID, "doc"), 0)
	}

	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for w := 0; w < 5; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				d, err := queue.ClaimNext(ctx, time.Now())
				if errors.Is(err, models.ErrNotFound) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				seen[d.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != total {
		t.Errorf("claimed %d distinct documents, want %d", len(seen), total)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("document %d claimed %d times", id, n)
		}
	}
}

func TestChunkConstraintsAndLargeBatches(t *testing.T) {
	db := testutil.TestDB(t)
	users := repository.NewUserRepository(db)
	docs := repository.NewDocumentRepository(db)
	queue := repository.NewProcessingRepository(db)
	chunks := repository.NewChunkRepository(db)
	ctx := context.Background()
	u := createUser(t, users, "u@example.com")

	// More chunks than one insert batch.
	d := newDocument(u.ID, "big")
	docs.Create(ctx, d, 0)
	claimed, _ := queue.ClaimNext(ctx, time.Now())
	var res models.ProcessingResult
	for i := 0; i < 1234; i++ {
		res.Chunks = append(res.Chunks, models.DocumentChunk{Index: i, Content: strings.Repeat("x", 10), CharStart: i * 10, CharEnd: i*10 + 10})
	}
	if err := queue.Complete(ctx, claimed, res, time.Now()); err != nil {
		t.Fatal(err)
	}
	all, err := chunks.ListForDocument(ctx, u.ID, d.ID, 0, 500)
	if err != nil || len(all) != 500 || all[499].Index != 499 {
		t.Fatalf("list: %d %v", len(all), err)
	}
	got, _ := docs.GetForUser(ctx, u.ID, d.ID)
	if got.ChunkCount != 1234 || got.PageCount != 0 {
		t.Errorf("counts: %+v", got)
	}

	// Invalid chunks roll back the whole transaction.
	d2 := newDocument(u.ID, "bad")
	docs.Create(ctx, d2, 0)
	claimed2, _ := queue.ClaimNext(ctx, time.Now())
	bad := models.ProcessingResult{Chunks: []models.DocumentChunk{
		{Index: 0, Content: "ok", CharStart: 0, CharEnd: 2},
		{Index: 1, Content: "", CharStart: 2, CharEnd: 2},
	}}
	if err := queue.Complete(ctx, claimed2, bad, time.Now()); err == nil {
		t.Fatal("empty chunk accepted")
	}
	got, _ = docs.GetForUser(ctx, u.ID, d2.ID)
	var n int
	db.QueryRowContext(ctx, `SELECT count(*) FROM document_chunks WHERE document_id = $1`, d2.ID).Scan(&n)
	if got.Status != models.StatusProcessing || n != 0 {
		t.Errorf("partial write: status %s, %d chunks", got.Status, n)
	}
}
