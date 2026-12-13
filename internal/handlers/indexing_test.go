package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nexusknox/studymate/internal/openai"
	"github.com/nexusknox/studymate/internal/service"
)

// vectorStub embeds every input as a fixed vector, or fails inputs that
// contain "REJECT" as the API would for invalid input.
type vectorStub struct{}

func (vectorStub) Embed(_ context.Context, req openai.EmbeddingRequest) (*openai.EmbeddingResult, error) {
	res := &openai.EmbeddingResult{Model: req.Model, Requests: 1}
	for _, in := range req.Input {
		if strings.Contains(in, "REJECT") {
			return nil, &openai.APIError{StatusCode: http.StatusBadRequest, Message: "invalid input"}
		}
		res.Vectors = append(res.Vectors, []float32{1, 0, 0})
		res.Usage.TotalTokens += len(in)
	}
	return res, nil
}

// indexAll runs the embedding queue until it is empty.
func (a *app) indexAll(t *testing.T) {
	t.Helper()
	for i := 0; i < 100; i++ {
		outcome, err := a.embedder.ProcessNext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if outcome == service.OutcomeIdle {
			return
		}
	}
	t.Fatal("embedding queue never drained")
}

func (b *browser) getJSON(path string, v any) {
	b.t.Helper()
	res := b.get(path)
	if res.status != http.StatusOK {
		b.t.Fatalf("GET %s: %d", path, res.status)
	}
	if err := json.Unmarshal([]byte(res.body), v); err != nil {
		b.t.Fatal(err)
	}
}

type indexJSON struct {
	Status       string `json:"status"`
	IndexStatus  string `json:"index_status"`
	IndexLabel   string `json:"index_label"`
	IndexEnabled bool   `json:"index_enabled"`
}

func TestProcessedDocumentIsIndexed(t *testing.T) {
	a := newAppWithIndexing(t, true)
	b := a.browser(t)
	b.register()
	path := b.mustUpload("cells.txt", []byte(strings.Repeat("Cells divide by mitosis. ", 20)), nil)
	if page := b.get(path); strings.Contains(page.body, "Search indexing") {
		t.Error("indexing section shown before text extraction finished")
	}
	a.processAll(t)

	var s indexJSON
	b.getJSON(path+"/status", &s)
	if s.Status != "ready" || s.IndexStatus != "pending" || s.IndexLabel != "Waiting" || !s.IndexEnabled {
		t.Fatalf("status before indexing: %+v", s)
	}
	page := b.get(path)
	if !strings.Contains(page.body, "Waiting for search indexing") ||
		!strings.Contains(page.body, `data-status-field="index_status"`) {
		t.Fatalf("pending indexing page:\n%s", page.body)
	}

	a.indexAll(t)
	b.getJSON(path+"/status", &s)
	if s.IndexStatus != "ready" {
		t.Fatalf("status after indexing: %+v", s)
	}
	page = b.get(path)
	if !strings.Contains(page.body, "Indexed") || !strings.Contains(page.body, "stub-embedding (3 dimensions)") ||
		strings.Contains(page.body, "data-status-url") {
		t.Fatalf("indexed page:\n%s", page.body)
	}
}

func TestFailedIndexingCanBeRetried(t *testing.T) {
	a := newAppWithIndexing(t, true)
	b := a.browser(t)
	b.register()
	path := b.mustUpload("bad.txt", []byte("This text says REJECT so the stub refuses it."), nil)
	a.processAll(t)
	a.indexAll(t)

	page := b.get(path)
	if !strings.Contains(page.body, "could not index this document") || !strings.Contains(page.body, `action="`+path+`/index/retry"`) {
		t.Fatalf("failed indexing page:\n%s", page.body)
	}
	before := a.indexingNotified.Load()
	res := b.post(path, path+"/index/retry", nil)
	if res.status != http.StatusSeeOther || res.location != path {
		t.Fatalf("retry: %d %q", res.status, res.location)
	}
	if a.indexingNotified.Load() != before+1 {
		t.Error("retry did not wake the embedding workers")
	}
	if page := b.get(path); !strings.Contains(page.body, "queued for search indexing again") {
		t.Fatalf("after retry:\n%s", page.body)
	}

	// Retrying again while pending is a no-op; retrying a ready document
	// explains why nothing happened.
	if res := b.post(path, path+"/index/retry", nil); res.status != http.StatusSeeOther {
		t.Errorf("second retry: %d", res.status)
	}
	ok := b.mustUpload("ok.txt", []byte("Readable notes."), nil)
	a.processAll(t)
	a.indexAll(t)
	b.post(ok, ok+"/index/retry", nil)
	if page := b.get(ok); !strings.Contains(page.body, "Only documents whose search indexing failed") {
		t.Error("retry of an indexed document should explain why nothing happened")
	}

	if res := b.postRaw(path+"/index/retry", nil); res.status != http.StatusForbidden {
		t.Errorf("retry without CSRF token: %d", res.status)
	}
	bob := registerAs(t, a, "Bob", "bob@example.com")
	if res := bob.post("/documents", path+"/index/retry", nil); res.status != http.StatusNotFound {
		t.Errorf("bob retry: %d", res.status)
	}
}

func TestIndexingDisabledWithoutAPIKey(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	path := b.mustUpload("notes.txt", []byte("Some notes to process."), nil)
	a.processAll(t)

	var s indexJSON
	b.getJSON(path+"/status", &s)
	if s.Status != "ready" || s.IndexStatus != "pending" || s.IndexEnabled {
		t.Fatalf("status: %+v", s)
	}
	page := b.get(path)
	if !strings.Contains(page.body, "Search indexing is turned off") || strings.Contains(page.body, "data-status-url") {
		t.Fatalf("disabled indexing page:\n%s", page.body)
	}
	if !strings.Contains(page.body, "View extracted text") {
		t.Error("documents must still be processed without an API key")
	}
}
