package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/extract"
	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/service"
	"github.com/nexusknox/studymate/internal/testutil"
)

type procFixture struct {
	store  *testutil.MemoryStore
	docs   *testutil.MemoryDocuments
	queue  *testutil.MemoryProcessing
	chunks *testutil.MemoryChunks
	files  *testutil.MemoryFiles
	upload *service.DocumentService
	proc   *service.ProcessingService
	clock  *testutil.Clock
}

func defaultProcOptions() service.ProcessingOptions {
	return service.ProcessingOptions{ChunkSize: 50, ChunkOverlap: 10, Timeout: time.Second,
		MaxAttempts: 3, MaxPages: 100, MaxChars: 10000}
}

func newProcFixture(t *testing.T, opts service.ProcessingOptions) *procFixture {
	t.Helper()
	store := testutil.NewMemoryStore()
	files := testutil.NewMemoryFiles()
	clock := testutil.NewClock(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	queue := store.Processing()
	proc, err := service.NewProcessingService(queue, files, opts, testutil.DiscardLogger(),
		service.WithClock(clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	return &procFixture{
		store:  store,
		docs:   store.Documents(),
		queue:  queue,
		chunks: store.Chunks(),
		files:  files,
		upload: service.NewDocumentService(store.Documents(), store.Collections(), store.Chunks(), files, 1<<20, testutil.DiscardLogger()),
		proc:   proc,
		clock:  clock,
	}
}

func (f *procFixture) add(t *testing.T, name, content string) *models.Document {
	t.Helper()
	d, err := f.upload.Upload(context.Background(), 1, upload(name, []byte(content)))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *procFixture) get(t *testing.T, id int64) *models.Document {
	t.Helper()
	d, err := f.docs.GetForUser(context.Background(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *procFixture) next(t *testing.T, want service.Outcome) {
	t.Helper()
	got, err := f.proc.ProcessNext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("outcome = %d, want %d", got, want)
	}
}

const studyText = "# Photosynthesis\n\nPlants convert light energy into chemical energy. " +
	"This happens in the chloroplasts.\n\n## Light reactions\n\nWater is split and oxygen is released."

func TestProcessNextIdle(t *testing.T) {
	f := newProcFixture(t, defaultProcOptions())
	f.next(t, service.OutcomeIdle)
}

func TestProcessNextSuccess(t *testing.T) {
	f := newProcFixture(t, defaultProcOptions())
	d := f.add(t, "bio.md", studyText)

	f.next(t, service.OutcomeDone)
	got := f.get(t, d.ID)
	if got.Status != models.StatusReady || got.StatusMessage != "" || got.ProcessingAttempts != 1 ||
		got.ChunkCount == 0 || got.CharCount == 0 || got.PageCount != 0 || got.ProcessedAt == nil {
		t.Fatalf("document: %+v", got)
	}
	chunks, _ := f.chunks.ListForDocument(context.Background(), 1, d.ID, 0, 100)
	if len(chunks) != got.ChunkCount || len(chunks) < 2 {
		t.Fatalf("chunks: %d (count %d)", len(chunks), got.ChunkCount)
	}
	if chunks[0].Section != "Photosynthesis" || chunks[len(chunks)-1].Section != "Photosynthesis > Light reactions" {
		t.Errorf("sections: %q ... %q", chunks[0].Section, chunks[len(chunks)-1].Section)
	}
	for i, c := range chunks {
		if c.Index != i || c.DocumentID != d.ID || c.UserID != 1 || len([]rune(c.Content)) > 50 {
			t.Errorf("chunk %d: %+v", i, c)
		}
	}
	f.next(t, service.OutcomeIdle)
}

func TestProcessNextPermanentFailuresAndRetry(t *testing.T) {
	ctx := context.Background()
	f := newProcFixture(t, defaultProcOptions())

	broken := f.add(t, "slides.pdf", "%PDF-1.4\n1 0 obj\n")
	f.next(t, service.OutcomeDone)
	got := f.get(t, broken.ID)
	if got.Status != models.StatusFailed || !strings.Contains(got.StatusMessage, "could not be read") {
		t.Fatalf("broken PDF: %+v", got)
	}

	blank := f.add(t, "blank.txt", "   \n\n  ")
	f.next(t, service.OutcomeDone)
	if got := f.get(t, blank.ID); got.Status != models.StatusFailed || !strings.Contains(got.StatusMessage, "No text") {
		t.Fatalf("blank text: %+v", got)
	}

	corrupt := f.add(t, "notes.txt", "original text")
	f.files.Put(corrupt.StorageKey, []byte("tampered text"))
	f.next(t, service.OutcomeDone)
	if got := f.get(t, corrupt.ID); got.Status != models.StatusFailed || !strings.Contains(got.StatusMessage, "does not match") {
		t.Fatalf("checksum: %+v", got)
	}

	missing := f.add(t, "gone.txt", "text")
	f.files.Delete(ctx, missing.StorageKey)
	f.next(t, service.OutcomeDone)
	if got := f.get(t, missing.ID); got.Status != models.StatusFailed || !strings.Contains(got.StatusMessage, "missing") {
		t.Fatalf("missing file: %+v", got)
	}

	// Retrying after fixing the file succeeds.
	f.files.Put(corrupt.StorageKey, []byte("original text"))
	if err := f.docs.RetryForUser(ctx, 1, corrupt.ID); err != nil {
		t.Fatal(err)
	}
	f.next(t, service.OutcomeDone)
	if got := f.get(t, corrupt.ID); got.Status != models.StatusReady || got.ProcessingAttempts != 1 || got.StatusMessage != "" {
		t.Fatalf("after retry: %+v", got)
	}
}

func TestProcessNextTransientErrorsRetryThenFail(t *testing.T) {
	f := newProcFixture(t, defaultProcOptions())
	d := f.add(t, "notes.txt", "Some notes to keep.")
	f.queue.FailComplete = testutil.ErrInjected

	for attempt := 1; attempt < 3; attempt++ {
		f.next(t, service.OutcomeRetry)
		got := f.get(t, d.ID)
		if got.Status != models.StatusPending || got.ProcessingAttempts != attempt || !strings.Contains(got.StatusMessage, "retried") {
			t.Fatalf("attempt %d: %+v", attempt, got)
		}
	}
	f.next(t, service.OutcomeDone)
	got := f.get(t, d.ID)
	if got.Status != models.StatusFailed || !strings.Contains(got.StatusMessage, "3 times") {
		t.Fatalf("after max attempts: %+v", got)
	}

	// The queue itself failing is reported to the caller.
	f.queue.FailClaim = testutil.ErrInjected
	if _, err := f.proc.ProcessNext(context.Background()); !errors.Is(err, testutil.ErrInjected) {
		t.Errorf("claim error: %v", err)
	}
}

func TestProcessNextTimeoutStopsHungExtractor(t *testing.T) {
	opts := defaultProcOptions()
	opts.Timeout = 50 * time.Millisecond
	f := newProcFixture(t, opts)
	release := make(chan struct{})
	defer close(release)
	// An extractor that ignores its context entirely.
	f.proc.SetExtractor(func(context.Context, string, []byte, extract.Limits) (*extract.Result, error) {
		<-release
		return nil, errors.New("unreachable")
	})
	d := f.add(t, "notes.txt", "text")

	start := time.Now()
	f.next(t, service.OutcomeDone)
	if time.Since(start) > 2*time.Second {
		t.Fatal("worker was held past the timeout")
	}
	if got := f.get(t, d.ID); got.Status != models.StatusFailed || !strings.Contains(got.StatusMessage, "longer than") {
		t.Fatalf("timed out: %+v", got)
	}
}

func TestProcessNextRecoversExtractorPanic(t *testing.T) {
	f := newProcFixture(t, defaultProcOptions())
	f.proc.SetExtractor(func(context.Context, string, []byte, extract.Limits) (*extract.Result, error) {
		panic("parser bug")
	})
	d := f.add(t, "notes.txt", "text")
	f.next(t, service.OutcomeDone)
	if got := f.get(t, d.ID); got.Status != models.StatusFailed || !strings.Contains(got.StatusMessage, "could not be read") {
		t.Fatalf("panic: %+v", got)
	}
}

func TestProcessNextShutdownRequeues(t *testing.T) {
	f := newProcFixture(t, defaultProcOptions())
	ctx, cancel := context.WithCancel(context.Background())
	f.proc.SetExtractor(func(ctx context.Context, _ string, _ []byte, _ extract.Limits) (*extract.Result, error) {
		cancel() // the server is stopping
		<-ctx.Done()
		return nil, ctx.Err()
	})
	d := f.add(t, "notes.txt", "text")
	outcome, err := f.proc.ProcessNext(ctx)
	if err != nil || outcome != service.OutcomeRetry {
		t.Fatalf("outcome %d, err %v", outcome, err)
	}
	if got := f.get(t, d.ID); got.Status != models.StatusPending || got.StatusMessage != "" {
		t.Fatalf("after shutdown: %+v", got)
	}
}

func TestProcessNextDiscardsResultForDeletedDocument(t *testing.T) {
	f := newProcFixture(t, defaultProcOptions())
	var d *models.Document
	f.proc.SetExtractor(func(ctx context.Context, ft string, data []byte, lim extract.Limits) (*extract.Result, error) {
		f.docs.DeleteForUser(ctx, 1, d.ID) // user deletes it mid-run
		return extract.Extract(ctx, ft, data, lim)
	})
	d = f.add(t, "notes.txt", "text")
	f.next(t, service.OutcomeDone)
	if _, err := f.docs.GetForUser(context.Background(), 1, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Error("deleted document came back")
	}
	if chunks, _ := f.chunks.ListForDocument(context.Background(), 1, d.ID, 0, 10); len(chunks) != 0 {
		t.Error("chunks stored for a deleted document")
	}
}

func TestProcessNextTruncationNotice(t *testing.T) {
	opts := defaultProcOptions()
	opts.MaxChars = 60
	f := newProcFixture(t, opts)
	d := f.add(t, "long.txt", strings.Repeat("Mitochondria make energy. ", 20))
	f.next(t, service.OutcomeDone)
	got := f.get(t, d.ID)
	if got.Status != models.StatusReady || got.CharCount > 60 || !strings.Contains(got.StatusMessage, "first 60 characters") {
		t.Fatalf("truncated: %+v", got)
	}
}

func TestRecoverStale(t *testing.T) {
	ctx := context.Background()
	f := newProcFixture(t, defaultProcOptions())
	d := f.add(t, "notes.txt", "text")
	if _, err := f.queue.ClaimNext(ctx, f.clock.Now()); err != nil {
		t.Fatal(err)
	}

	if n, _ := f.proc.RecoverStale(ctx); n != 0 {
		t.Fatalf("fresh claim recovered: %d", n)
	}
	f.clock.Advance(f.proc.StaleAfter() + time.Second)
	if n, err := f.proc.RecoverStale(ctx); err != nil || n != 1 {
		t.Fatalf("recovered %d, %v", n, err)
	}
	if got := f.get(t, d.ID); got.Status != models.StatusPending {
		t.Fatalf("after recovery: %+v", got)
	}
	f.next(t, service.OutcomeDone)
	if got := f.get(t, d.ID); got.Status != models.StatusReady {
		t.Fatalf("processed after recovery: %+v", got)
	}
}

func TestNewProcessingServiceValidatesOptions(t *testing.T) {
	store := testutil.NewMemoryStore()
	for _, o := range []service.ProcessingOptions{
		{ChunkSize: 0, Timeout: time.Second, MaxAttempts: 1},
		{ChunkSize: 10, ChunkOverlap: 10, Timeout: time.Second, MaxAttempts: 1},
		{ChunkSize: 10, Timeout: 0, MaxAttempts: 1},
		{ChunkSize: 10, Timeout: time.Second, MaxAttempts: 0},
	} {
		if _, err := service.NewProcessingService(store.Processing(), testutil.NewMemoryFiles(), o, testutil.DiscardLogger()); err == nil {
			t.Errorf("%+v accepted", o)
		}
	}
}

func TestDocumentServiceRetryTextAndNotify(t *testing.T) {
	ctx := context.Background()
	store := testutil.NewMemoryStore()
	files := testutil.NewMemoryFiles()
	var notified int
	docs := service.NewDocumentService(store.Documents(), store.Collections(), store.Chunks(), files, 1<<20,
		testutil.DiscardLogger(), service.WithQueueNotifier(func() { notified++ }))
	queue := store.Processing()
	proc, _ := service.NewProcessingService(queue, files, service.ProcessingOptions{ChunkSize: 20, ChunkOverlap: 0,
		Timeout: time.Second, MaxAttempts: 1, MaxChars: 100000}, testutil.DiscardLogger())

	d, err := docs.Upload(ctx, 1, upload("notes.txt", []byte(strings.Repeat("Cells divide often. ", 30))))
	if err != nil || notified != 1 {
		t.Fatalf("upload: %v, notified %d", err, notified)
	}

	// Only failed documents can be retried; pending is a no-op.
	if err := docs.Retry(ctx, 1, d.ID); err != nil {
		t.Errorf("retry pending: %v", err)
	}
	if err := docs.Retry(ctx, 2, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("retry by another user: %v", err)
	}
	if tp, err := docs.Text(ctx, 1, d.ID, 1); err != nil || tp.Pages != 0 || len(tp.Chunks) != 0 {
		t.Fatalf("text before processing: %+v %v", tp, err)
	}

	proc.ProcessNext(ctx)
	if err := docs.Retry(ctx, 1, d.ID); !errors.Is(err, models.ErrInvalidState) {
		t.Errorf("retry ready document: %v", err)
	}
	tp, err := docs.Text(ctx, 1, d.ID, 1)
	if err != nil || tp.Pages < 2 || len(tp.Chunks) != service.ChunksPerPage || tp.Chunks[0].Index != 0 {
		t.Fatalf("text page 1: pages %d chunks %d err %v", tp.Pages, len(tp.Chunks), err)
	}
	last, _ := docs.Text(ctx, 1, d.ID, 999)
	if last.Page != last.Pages || last.Chunks[0].Index != (last.Pages-1)*service.ChunksPerPage {
		t.Errorf("clamped page: %d of %d", last.Page, last.Pages)
	}
	if _, err := docs.Text(ctx, 2, d.ID, 1); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("another user's text: %v", err)
	}

	store.Documents().SetStatus(d.ID, models.StatusFailed, "boom")
	before := notified
	if err := docs.Retry(ctx, 1, d.ID); err != nil || notified != before+1 {
		t.Fatalf("retry failed document: %v (notified %d)", err, notified-before)
	}
}

func TestProcessedDocumentsAreQueuedForEmbedding(t *testing.T) {
	store := testutil.NewMemoryStore()
	files := testutil.NewMemoryFiles()
	notified := 0
	proc, err := service.NewProcessingService(store.Processing(), files, defaultProcOptions(), testutil.DiscardLogger(),
		service.WithQueueNotifier(func() { notified++ }))
	if err != nil {
		t.Fatal(err)
	}
	docs := service.NewDocumentService(store.Documents(), store.Collections(), store.Chunks(), files, 1<<20, testutil.DiscardLogger())
	d, err := docs.Upload(context.Background(), 1, upload("notes.txt", []byte("Some study notes about cells.")))
	if err != nil {
		t.Fatal(err)
	}
	if d.EmbeddingStatus != models.EmbeddingNone {
		t.Errorf("new upload embedding status = %q", d.EmbeddingStatus)
	}
	if out, err := proc.ProcessNext(context.Background()); err != nil || out != service.OutcomeDone {
		t.Fatalf("ProcessNext = %v, %v", out, err)
	}
	got, _ := store.Documents().GetForUser(context.Background(), 1, d.ID)
	if got.EmbeddingStatus != models.EmbeddingPending || notified != 1 {
		t.Errorf("embedding status = %q, notified = %d", got.EmbeddingStatus, notified)
	}
}
