package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nexusknox/studymate/internal/service"
)

// processAll runs the processing queue until it is empty.
func (a *app) processAll(t *testing.T) {
	t.Helper()
	for i := 0; i < 100; i++ {
		outcome, err := a.processor.ProcessNext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if outcome == service.OutcomeIdle {
			return
		}
	}
	t.Fatal("queue never drained")
}

type statusJSON struct {
	Status  string `json:"status"`
	Label   string `json:"label"`
	Message string `json:"message"`
	Chunks  int    `json:"chunks"`
}

func (b *browser) status(path string) statusJSON {
	b.t.Helper()
	res := b.get(path + "/status")
	if res.status != http.StatusOK || res.header.Get("Content-Type") != "application/json" ||
		res.header.Get("Cache-Control") != "no-store" {
		b.t.Fatalf("status endpoint: %d %v", res.status, res.header)
	}
	var s statusJSON
	if err := json.Unmarshal([]byte(res.body), &s); err != nil {
		b.t.Fatal(err)
	}
	return s
}

func TestUploadIsProcessedIntoChunks(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	content := "# Krebs cycle\n\nAcetyl-CoA enters the cycle and combines with oxaloacetate.\n\n" +
		"## Products\n\n" + strings.Repeat("Each turn produces NADH, FADH2 and ATP. ", 12)
	path := b.mustUpload("krebs.md", []byte(content), nil)
	if a.notified.Load() != 1 {
		t.Errorf("upload did not wake the workers")
	}
	if s := b.status(path); s.Status != "pending" || s.Label != "Waiting for processing" {
		t.Fatalf("before processing: %+v", s)
	}
	if page := b.get(path); !strings.Contains(page.body, `data-status-url="`+path+`/status"`) {
		t.Error("pending page does not poll for status")
	}

	a.processAll(t)

	s := b.status(path)
	if s.Status != "ready" || s.Chunks < 2 {
		t.Fatalf("after processing: %+v", s)
	}
	page := b.get(path)
	if !strings.Contains(page.body, "View extracted text") || strings.Contains(page.body, "data-status-url") {
		t.Fatalf("ready page:\n%s", page.body)
	}
	text := b.get(path + "/text")
	if text.status != http.StatusOK || !strings.Contains(text.body, "Acetyl-CoA enters the cycle") ||
		!strings.Contains(text.body, "Krebs cycle &gt; Products") || !strings.Contains(text.body, "Chunk 1") {
		t.Fatalf("text page: %d\n%s", text.status, text.body)
	}
	if res := b.get(path + "/text?page=abc"); res.status != http.StatusOK {
		t.Errorf("bad page parameter: %d", res.status)
	}
	if list := b.get("/documents"); !strings.Contains(list.body, "Ready") {
		t.Error("document list does not show the ready status")
	}
}

func TestFailedProcessingCanBeRetried(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	// Passes upload validation (PDF magic bytes) but is not a readable PDF.
	path := b.mustUpload("broken.pdf", []byte("%PDF-1.4\n1 0 obj\n"), nil)
	a.processAll(t)

	page := b.get(path)
	if !strings.Contains(page.body, "Processing failed") || !strings.Contains(page.body, "could not be read") ||
		!strings.Contains(page.body, `action="`+path+`/retry"`) {
		t.Fatalf("failed page:\n%s", page.body)
	}
	if text := b.get(path + "/text"); !strings.Contains(text.body, "Text extraction failed") {
		t.Error("text page should explain the failure")
	}

	before := a.notified.Load()
	res := b.post(path, path+"/retry", nil)
	if res.status != http.StatusSeeOther || res.location != path {
		t.Fatalf("retry: %d %q", res.status, res.location)
	}
	if a.notified.Load() != before+1 {
		t.Error("retry did not wake the workers")
	}
	if page := b.get(path); !strings.Contains(page.body, "queued for processing again") ||
		!strings.Contains(page.body, "Waiting for processing") {
		t.Fatalf("after retry:\n%s", page.body)
	}

	// Retrying a document that has not failed is refused politely.
	a.processAll(t) // fails again
	b.post(path, path+"/retry", nil)
	res = b.post(path, path+"/retry", nil) // now pending: no-op
	if res.status != http.StatusSeeOther {
		t.Errorf("second retry: %d", res.status)
	}

	ready := b.mustUpload("ok.txt", []byte("Some readable text."), nil)
	a.processAll(t)
	b.post(ready, ready+"/retry", nil)
	if page := b.get(ready); !strings.Contains(page.body, "Only documents whose processing failed") {
		t.Error("retry of a ready document should explain why nothing happened")
	}

	// Retry requires a CSRF token.
	if res := b.postRaw(path+"/retry", nil); res.status != http.StatusForbidden {
		t.Errorf("retry without CSRF token: %d", res.status)
	}
}

func TestProcessingEndpointsAreOwnerOnly(t *testing.T) {
	a := newApp(t)
	alice := registerAs(t, a, "Alice", "alice@example.com")
	path := alice.mustUpload("secret.txt", []byte("Alice's private notes."), nil)
	a.processAll(t)

	bob := registerAs(t, a, "Bob", "bob@example.com")
	for _, p := range []string{path + "/text", path + "/status"} {
		if res := bob.get(p); res.status != http.StatusNotFound || strings.Contains(res.body, "private notes") {
			t.Errorf("bob GET %s: %d", p, res.status)
		}
	}
	if res := bob.post("/documents", path+"/retry", nil); res.status != http.StatusNotFound {
		t.Errorf("bob retry: %d", res.status)
	}

	guest := a.browser(t)
	for _, p := range []string{path + "/text", path + "/status"} {
		if res := guest.get(p); res.status != http.StatusSeeOther || !strings.HasPrefix(res.location, "/login") {
			t.Errorf("guest GET %s: %d %q", p, res.status, res.location)
		}
	}
	for _, p := range []string{"/documents/abc/text", "/documents/0/status", "/documents/999/text"} {
		if res := alice.get(p); res.status != http.StatusNotFound {
			t.Errorf("GET %s: %d", p, res.status)
		}
	}
}
