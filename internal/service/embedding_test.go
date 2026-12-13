package service_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/openai"
	"github.com/nexusknox/studymate/internal/service"
	"github.com/nexusknox/studymate/internal/testutil"
)

// fakeEmbedder returns vectors whose first component is the input length,
// unless the scripted error for the call is set.
type fakeEmbedder struct {
	mu     sync.Mutex
	calls  [][]string
	errs   map[int]error // by 0-based call number
	before func(call int)
}

func (f *fakeEmbedder) Embed(_ context.Context, req openai.EmbeddingRequest) (*openai.EmbeddingResult, error) {
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, req.Input)
	err := f.errs[n]
	before := f.before
	f.mu.Unlock()
	if before != nil {
		before(n)
	}
	if err != nil {
		return nil, err
	}
	res := &openai.EmbeddingResult{Model: req.Model + "-2026", Requests: 1,
		Usage: openai.Usage{PromptTokens: 7 * len(req.Input), TotalTokens: 7 * len(req.Input)}}
	for _, in := range req.Input {
		v := make([]float32, req.Dimensions)
		v[0] = float32(len(in))
		res.Vectors = append(res.Vectors, v)
	}
	return res, nil
}

func (f *fakeEmbedder) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type embedFixture struct {
	*procFixture
	queue    *testutil.MemoryEmbeddings
	usage    *testutil.MemoryUsage
	embedder *fakeEmbedder
	svc      *service.EmbeddingService
}

func defaultEmbedOptions() service.EmbeddingOptions {
	return service.EmbeddingOptions{Model: "emb", Dimensions: 4, BatchSize: 2, MaxAttempts: 3, StaleAfter: 10 * time.Minute}
}

func newEmbedFixture(t *testing.T) *embedFixture {
	t.Helper()
	pf := newProcFixture(t, defaultProcOptions())
	store := pf.store
	f := &embedFixture{procFixture: pf, queue: store.Embeddings(), usage: store.Usage(), embedder: &fakeEmbedder{errs: map[int]error{}}}
	svc, err := service.NewEmbeddingService(f.queue, f.embedder, f.usage, defaultEmbedOptions(), testutil.DiscardLogger(),
		service.WithClock(pf.clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	return f
}

// processed uploads a text document and runs text processing on it. The
// text gives five chunks with the fixture's chunk size.
func (f *embedFixture) processed(t *testing.T) *models.Document {
	t.Helper()
	d := f.add(t, "notes.txt", strings.Repeat("Cells are the basic unit of life. ", 7))
	f.next(t, service.OutcomeDone)
	d = f.get(t, d.ID)
	if d.Status != models.StatusReady || d.EmbeddingStatus != models.EmbeddingPending || d.ChunkCount < 3 {
		t.Fatalf("processed document: status=%q embedding=%q chunks=%d", d.Status, d.EmbeddingStatus, d.ChunkCount)
	}
	return d
}

func (f *embedFixture) embedNext(t *testing.T, want service.Outcome) {
	t.Helper()
	got, err := f.svc.ProcessNext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("outcome = %d, want %d", got, want)
	}
}

func (f *embedFixture) pending(t *testing.T, id int64) int {
	t.Helper()
	c, _ := f.queue.PendingChunks(context.Background(), id, 1000)
	return len(c)
}

func TestNewEmbeddingServiceValidatesOptions(t *testing.T) {
	for _, mod := range []func(*service.EmbeddingOptions){
		func(o *service.EmbeddingOptions) { o.Model = "" },
		func(o *service.EmbeddingOptions) { o.Dimensions = 0 },
		func(o *service.EmbeddingOptions) { o.BatchSize = 0 },
		func(o *service.EmbeddingOptions) { o.StaleAfter = 0 },
	} {
		o := defaultEmbedOptions()
		mod(&o)
		if _, err := service.NewEmbeddingService(nil, nil, nil, o, testutil.DiscardLogger()); err == nil {
			t.Errorf("options %+v accepted", o)
		}
	}
}

func TestEmbedsAllChunksInBatches(t *testing.T) {
	f := newEmbedFixture(t)
	f.embedNext(t, service.OutcomeIdle)
	d := f.processed(t)

	f.embedNext(t, service.OutcomeDone)
	got := f.get(t, d.ID)
	if got.EmbeddingStatus != models.EmbeddingReady || got.EmbeddingModel != "emb" || got.EmbeddingDimensions != 4 || got.EmbeddedAt == nil {
		t.Fatalf("embedded document: %+v", got)
	}
	wantCalls := (d.ChunkCount + 1) / 2
	if f.embedder.callCount() != wantCalls {
		t.Errorf("embed calls = %d, want %d for %d chunks", f.embedder.callCount(), wantCalls, d.ChunkCount)
	}
	chunks, _ := f.chunks.ListForDocument(context.Background(), 1, d.ID, 0, 100)
	for _, c := range chunks {
		v := f.queue.Vector(c.ID)
		if len(v) != 4 || v[0] != float32(len(c.Content)) {
			t.Errorf("chunk %d vector = %v", c.Index, v)
		}
	}
	entries := f.usage.Entries()
	total := 0
	for _, e := range entries {
		if e.UserID != 1 || e.DocumentID != d.ID || e.Operation != models.OperationEmbedding || e.Model != "emb-2026" {
			t.Errorf("usage entry: %+v", e)
		}
		total += e.TotalTokens
	}
	if len(entries) != wantCalls || total != 7*d.ChunkCount {
		t.Errorf("usage: %d entries, %d tokens", len(entries), total)
	}
	f.embedNext(t, service.OutcomeIdle)
}

func TestTemporaryErrorKeepsProgressAndRetries(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	f.embedder.errs[1] = &openai.APIError{StatusCode: 429, Code: "rate_limit_exceeded"}

	f.embedNext(t, service.OutcomeRetry)
	got := f.get(t, d.ID)
	if got.EmbeddingStatus != models.EmbeddingPending || got.EmbeddingAttempts != 1 || !strings.Contains(got.EmbeddingMessage, "retried automatically") {
		t.Fatalf("after rate limit: %+v", got)
	}
	if left := f.pending(t, d.ID); left != d.ChunkCount-2 {
		t.Errorf("first batch should be kept: %d chunks left of %d", left, d.ChunkCount)
	}

	f.embedNext(t, service.OutcomeDone)
	if got := f.get(t, d.ID); got.EmbeddingStatus != models.EmbeddingReady {
		t.Fatalf("after retry: %+v", got)
	}
	// Batches already stored were not sent again.
	sent := 0
	for _, c := range f.embedder.calls {
		sent += len(c)
	}
	if sent != d.ChunkCount+2 {
		t.Errorf("inputs sent = %d, want %d (all chunks plus the failed batch)", sent, d.ChunkCount+2)
	}
}

func TestFailsAfterMaxAttempts(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	for i := 0; i < 3; i++ {
		f.embedder.errs[i] = openai.ErrUnavailable
	}
	f.embedNext(t, service.OutcomeRetry)
	f.embedNext(t, service.OutcomeRetry)
	f.embedNext(t, service.OutcomeDone)
	got := f.get(t, d.ID)
	if got.EmbeddingStatus != models.EmbeddingFailed || !strings.Contains(got.EmbeddingMessage, "failed 3 times") {
		t.Fatalf("after max attempts: %+v", got)
	}
	if strings.Contains(got.EmbeddingMessage, "openai") {
		t.Errorf("internal error details shown to the user: %q", got.EmbeddingMessage)
	}
	f.embedNext(t, service.OutcomeIdle)

	if err := f.queue.RetryForUser(context.Background(), 1, d.ID); err != nil {
		t.Fatal(err)
	}
	f.embedNext(t, service.OutcomeDone)
	if got := f.get(t, d.ID); got.EmbeddingStatus != models.EmbeddingReady {
		t.Fatalf("after manual retry: %+v", got)
	}
}

func TestConfigurationErrorsPauseWithoutUsingAttempts(t *testing.T) {
	for name, err := range map[string]error{
		"auth":  &openai.APIError{StatusCode: 401, Code: "invalid_api_key"},
		"quota": &openai.APIError{StatusCode: 429, Code: "insufficient_quota"},
		"model": &openai.APIError{StatusCode: 404, Code: "model_not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newEmbedFixture(t)
			d := f.processed(t)
			for i := 0; i < 10; i++ {
				f.embedder.errs[i] = err
			}
			for i := 0; i < 5; i++ {
				f.embedNext(t, service.OutcomeRetry)
			}
			got := f.get(t, d.ID)
			if got.EmbeddingStatus != models.EmbeddingPending || got.EmbeddingAttempts != 0 ||
				!strings.Contains(got.EmbeddingMessage, "paused") {
				t.Fatalf("after configuration errors: %+v", got)
			}
		})
	}
}

func TestRejectedInputFailsDocument(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	f.embedder.errs[0] = &openai.APIError{StatusCode: 400, Code: "invalid_request_error", Message: "input too long"}
	f.embedNext(t, service.OutcomeDone)
	got := f.get(t, d.ID)
	if got.EmbeddingStatus != models.EmbeddingFailed || got.EmbeddingMessage == "" || strings.Contains(got.EmbeddingMessage, "too long") {
		t.Fatalf("after rejection: %+v", got)
	}
}

func TestModelChangeReembedsDocument(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	f.embedNext(t, service.OutcomeDone)

	// Pretend the document was embedded with an older model.
	f.queue.SetEmbeddingState(d.ID, models.EmbeddingReady, "old-model", 4)
	n, err := f.svc.QueueOutdated(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("QueueOutdated = %d, %v", n, err)
	}
	before := f.embedder.callCount()
	f.embedNext(t, service.OutcomeDone)
	got := f.get(t, d.ID)
	if got.EmbeddingStatus != models.EmbeddingReady || got.EmbeddingModel != "emb" {
		t.Fatalf("re-embedded: %+v", got)
	}
	sent := 0
	for _, c := range f.embedder.calls[before:] {
		sent += len(c)
	}
	if sent != d.ChunkCount {
		t.Errorf("re-embedding sent %d chunks, want all %d", sent, d.ChunkCount)
	}
	if n, _ := f.svc.QueueOutdated(context.Background()); n != 0 {
		t.Errorf("up-to-date document queued again")
	}
}

func TestDocumentChangedDuringRunIsDiscarded(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	// The user deletes the document while the first batch is embedded.
	f.embedder.before = func(call int) {
		if call == 0 {
			if err := f.upload.Delete(context.Background(), 1, d.ID); err != nil {
				t.Error(err)
			}
		}
	}
	f.embedNext(t, service.OutcomeDone)
	if f.embedder.callCount() != 1 {
		t.Errorf("embedding continued after the document was deleted: %d calls", f.embedder.callCount())
	}
}

func TestShutdownRequeuesWithoutUsingAttempt(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.embedder.errs[0] = context.Canceled
	f.embedder.before = func(int) { cancel() }
	out, err := f.svc.ProcessNext(ctx)
	if err != nil || out != service.OutcomeRetry {
		t.Fatalf("ProcessNext = %v, %v", out, err)
	}
	got := f.get(t, d.ID)
	if got.EmbeddingStatus != models.EmbeddingPending || got.EmbeddingAttempts != 0 || got.EmbeddingMessage != "" {
		t.Errorf("after shutdown: %+v", got)
	}
}

func TestStoreFailureIsTemporary(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	f.queue.FailSave = errors.New("connection reset")
	f.embedNext(t, service.OutcomeRetry)
	if got := f.get(t, d.ID); got.EmbeddingStatus != models.EmbeddingPending || got.EmbeddingAttempts != 1 {
		t.Fatalf("after store failure: %+v", got)
	}
	if len(f.usage.Entries()) != 1 {
		t.Errorf("tokens spent before the failure must still be recorded")
	}
	f.queue.FailSave = nil
	f.embedNext(t, service.OutcomeDone)
}

func TestClaimFailureIsReported(t *testing.T) {
	f := newEmbedFixture(t)
	f.queue.FailClaim = errors.New("db down")
	if _, err := f.svc.ProcessNext(context.Background()); err == nil {
		t.Fatal("expected error")
	}
}

func TestEmbeddingRecoverStale(t *testing.T) {
	f := newEmbedFixture(t)
	d := f.processed(t)
	if _, err := f.queue.ClaimNext(context.Background(), f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.svc.RecoverStale(context.Background()); n != 0 {
		t.Fatal("fresh run recovered")
	}
	f.clock.Advance(11 * time.Minute)
	if n, err := f.svc.RecoverStale(context.Background()); err != nil || n != 1 {
		t.Fatalf("RecoverStale = %d, %v", n, err)
	}
	if got := f.get(t, d.ID); got.EmbeddingStatus != models.EmbeddingPending {
		t.Errorf("recovered: %+v", got)
	}
}
