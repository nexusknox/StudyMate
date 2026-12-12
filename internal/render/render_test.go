package render_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/render"
	"github.com/nexusknox/studymate/internal/testutil"
	"github.com/nexusknox/studymate/internal/validation"
	"github.com/nexusknox/studymate/web"
)

func newRenderer(t *testing.T) *render.Renderer {
	t.Helper()
	r, err := render.New(web.Templates(), testutil.DiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var user = &models.User{ID: 1, DisplayName: "Amina Student", Email: "amina@example.com"}

var (
	doc = models.Document{ID: 7, UserID: 1, Title: "Cell biology", OriginalFilename: "cells.pdf",
		FileType: "pdf", SizeBytes: 2048, Status: models.StatusPending, CreatedAt: time.Now()}
	failedDoc = models.Document{ID: 8, UserID: 1, Title: "Scan", OriginalFilename: "scan.pdf", FileType: "pdf",
		SizeBytes: 10, Status: models.StatusFailed, StatusMessage: "No text was found.", CreatedAt: time.Now()}
	readyDoc = models.Document{ID: 9, UserID: 1, Title: "Notes", OriginalFilename: "notes.pdf", FileType: "pdf",
		SizeBytes: 10, Status: models.StatusReady, PageCount: 3, CharCount: 1200, ChunkCount: 2, CreatedAt: time.Now()}
	chunks = []models.DocumentChunk{
		{Index: 0, Content: "First chunk\nwith a line break", PageStart: 1, PageEnd: 1, Section: "Intro"},
		{Index: 1, Content: "Second chunk", PageStart: 1, PageEnd: 2},
	}
	collection = models.Collection{ID: 3, UserID: 1, Name: "Biology", Description: "BIO 101", DocumentCount: 1}
	other      = models.Collection{ID: 4, UserID: 1, Name: "Chemistry"}
)

func pages() map[string]*render.PageData {
	return map[string]*render.PageData{
		"home":     {CSRFToken: "tok"},
		"login":    {CSRFToken: "tok", Form: map[string]string{"email": "a@b.co"}},
		"register": {CSRFToken: "tok", Errors: validation.Errors{"email": "bad"}},
		"dashboard": {CSRFToken: "tok", CurrentUser: user, Nav: "dashboard", Data: map[string]any{
			"Recent": []models.Document{doc}, "Collections": []models.Collection{collection}}},
		"documents": {CSRFToken: "tok", CurrentUser: user, Nav: "documents", Data: map[string]any{
			"Documents": []models.Document{doc}, "Collections": []models.Collection{collection},
			"Active": &collection, "Filtered": true}},
		"document_upload": {CSRFToken: "tok", CurrentUser: user, Errors: validation.Errors{"file": "bad"},
			Form: map[string]string{"collection_id": "3"}, Data: map[string]any{
				"Collections": []models.Collection{collection}, "MaxBytes": int64(1 << 20), "MaxSize": "1 MB", "Accept": ".pdf"}},
		"document": {CSRFToken: "tok", CurrentUser: user, Form: map[string]string{"title": "x"}, Data: map[string]any{
			"Document": &doc, "Collections": []models.Collection{collection},
			"Available": []models.Collection{other}, "HasAny": true}},
		"document_failed": {CSRFToken: "tok", CurrentUser: user, Form: map[string]string{"title": "x"}, Data: map[string]any{
			"Document": &failedDoc, "HasAny": false}},
		"document_ready": {CSRFToken: "tok", CurrentUser: user, Form: map[string]string{"title": "x"}, Data: map[string]any{
			"Document": &readyDoc, "HasAny": false}},
		"document_text": {CSRFToken: "tok", CurrentUser: user, Data: map[string]any{
			"Document": &readyDoc, "Chunks": chunks, "Page": 2, "Pages": 3, "Prev": 1, "Next": 3}},
		"document_text_empty": {CSRFToken: "tok", CurrentUser: user, Data: map[string]any{
			"Document": &failedDoc, "Chunks": []models.DocumentChunk(nil), "Page": 1, "Pages": 0, "Prev": 0, "Next": 0}},
		"collections": {CSRFToken: "tok", CurrentUser: user, Data: map[string]any{
			"Collections": []models.Collection{collection, other}}},
		"collection": {CSRFToken: "tok", CurrentUser: user, Data: map[string]any{
			"Collection": &collection, "Documents": []models.Document{doc}}},
		"settings": {CSRFToken: "tok", CurrentUser: user, Nav: "settings", Flash: "Saved"},
		"error":    {CSRFToken: "tok", Data: map[string]any{"Status": 404, "Heading": "Not found", "Message": "x"}},
	}
}

// templateFor maps a test case name such as "document_failed" to its page
// template.
func templateFor(name string) string {
	switch name {
	case "document_failed", "document_ready":
		return "document"
	case "document_text_empty":
		return "document_text"
	}
	return name
}

func TestAllPagesRender(t *testing.T) {
	r := newRenderer(t)
	for page, data := range pages() {
		t.Run(page, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.Render(rec, http.StatusOK, templateFor(page), data)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), "</html>") {
				t.Error("layout not rendered")
			}
		})
	}
}

// Every POST form must carry the CSRF token, otherwise the CSRF middleware
// would reject it.
func TestEveryPostFormHasCSRFToken(t *testing.T) {
	r := newRenderer(t)
	formRe := regexp.MustCompile(`(?s)<form[^>]*method="post"[^>]*>(.*?)</form>`)
	for page, data := range pages() {
		rec := httptest.NewRecorder()
		r.Render(rec, http.StatusOK, templateFor(page), data)
		for _, m := range formRe.FindAllStringSubmatch(rec.Body.String(), -1) {
			if !strings.Contains(m[1], `name="csrf_token" value="tok"`) {
				t.Errorf("page %s has a POST form without a CSRF token", page)
			}
		}
	}
}

func TestRenderEscapesUserInput(t *testing.T) {
	r := newRenderer(t)
	rec := httptest.NewRecorder()
	evil := &models.User{DisplayName: `<script>alert(1)</script>`, Email: "x@y.z"}
	r.Render(rec, http.StatusOK, "dashboard", &render.PageData{CurrentUser: evil, Data: map[string]any{}})
	if strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
		t.Error("user input was not escaped")
	}
}

func TestRenderUnknownPage(t *testing.T) {
	r := newRenderer(t)
	rec := httptest.NewRecorder()
	r.Render(rec, http.StatusOK, "nope", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d", rec.Code)
	}
}

func TestUploadFormIsMultipart(t *testing.T) {
	r := newRenderer(t)
	rec := httptest.NewRecorder()
	r.Render(rec, http.StatusOK, "document_upload", pages()["document_upload"])
	body := rec.Body.String()
	if !strings.Contains(body, `enctype="multipart/form-data"`) || !strings.Contains(body, `<option value="3" selected>`) {
		t.Errorf("upload form wrong:\n%s", body)
	}
}

func TestDocumentPagesEscapeUserContent(t *testing.T) {
	r := newRenderer(t)
	evil := doc
	evil.Title = `<img src=x onerror=alert(1)>`
	evil.OriginalFilename = `<script>x</script>.pdf`
	rec := httptest.NewRecorder()
	r.Render(rec, http.StatusOK, "document", &render.PageData{CurrentUser: user, Data: map[string]any{"Document": &evil}})
	if body := rec.Body.String(); strings.Contains(body, "<img src=x") || strings.Contains(body, "<script>x") {
		t.Error("document metadata was not escaped")
	}
}

func TestDocumentProcessingStates(t *testing.T) {
	r := newRenderer(t)
	render := func(name string) string {
		rec := httptest.NewRecorder()
		r.Render(rec, http.StatusOK, templateFor(name), pages()[name])
		return rec.Body.String()
	}
	if body := render("document"); !strings.Contains(body, `data-status-url="/documents/7/status"`) ||
		strings.Contains(body, "/retry") {
		t.Error("pending document should poll its status and offer no retry")
	}
	if body := render("document_failed"); !strings.Contains(body, `action="/documents/8/retry"`) ||
		!strings.Contains(body, "No text was found.") || strings.Contains(body, "data-status-url") {
		t.Error("failed document should show the error and a retry form")
	}
	if body := render("document_ready"); !strings.Contains(body, `href="/documents/9/text"`) {
		t.Error("ready document should link to its extracted text")
	}
	body := render("document_text")
	for _, want := range []string{"Chunk 0", "Page 1", "Pages 1\u20132", "Intro", "First chunk\nwith a line break",
		`href="/documents/9/text?page=1"`, `href="/documents/9/text?page=3"`, "Page 2 of 3"} {
		if !strings.Contains(body, want) {
			t.Errorf("text page missing %q", want)
		}
	}
}
