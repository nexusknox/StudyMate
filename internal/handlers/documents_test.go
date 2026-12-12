package handlers_test

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// upload submits the multipart upload form like a browser would.
func (b *browser) upload(filename string, content []byte, fields url.Values) response {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("csrf_token", b.csrfToken("/documents/upload"))
	for k, vs := range fields {
		for _, v := range vs {
			mw.WriteField(k, v)
		}
	}
	if filename != "" {
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			b.t.Fatal(err)
		}
		fw.Write(content)
	}
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, b.app.server.URL+"/documents", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return b.do(req)
}

var docPathRe = regexp.MustCompile(`^/documents/(\d+)$`)

// mustUpload uploads a file and returns the new document's path.
func (b *browser) mustUpload(filename string, content []byte, fields url.Values) string {
	b.t.Helper()
	res := b.upload(filename, content, fields)
	if res.status != http.StatusSeeOther || !docPathRe.MatchString(res.location) {
		b.t.Fatalf("upload %s: %d %q\n%s", filename, res.status, res.location, res.body)
	}
	return res.location
}

// storedFiles lists the files under the storage directory, relative to it.
func (a *app) storedFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(a.storageDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(a.storageDir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func registerAs(t *testing.T, a *app, name, email string) *browser {
	t.Helper()
	b := a.browser(t)
	form := url.Values{"display_name": {name}, "email": {email}, "password": {"secret123"}, "confirm_password": {"secret123"}}
	if res := b.post("/register", "/register", form); res.status != http.StatusSeeOther {
		t.Fatalf("register %s: %d", email, res.status)
	}
	return b
}

func TestUploadViewDownloadDelete(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	content := []byte("# Krebs cycle\n\nAcetyl-CoA enters...\n")

	path := b.mustUpload("Krebs Cycle.md", content, nil)

	page := b.get(path)
	if page.status != http.StatusOK || !strings.Contains(page.body, "Krebs Cycle") ||
		!strings.Contains(page.body, "Waiting for processing") || !strings.Contains(page.body, "extracted in the background") {
		t.Fatalf("detail page: %d\n%s", page.status, page.body)
	}
	if list := b.get("/documents"); !strings.Contains(list.body, `href="`+path+`"`) {
		t.Error("document missing from list")
	}
	if dash := b.get("/dashboard"); !strings.Contains(dash.body, "Krebs Cycle") {
		t.Error("document missing from dashboard")
	}

	// Stored under a random key in the user's directory, never under the client name.
	stored := a.storedFiles(t)
	if len(stored) != 1 || !regexp.MustCompile(`^\d+/[0-9a-f]{32}$`).MatchString(stored[0]) {
		t.Fatalf("stored files: %v", stored)
	}

	dl := b.get(path + "/download")
	if dl.status != http.StatusOK || dl.body != string(content) {
		t.Fatalf("download: %d %q", dl.status, dl.body)
	}
	for header, want := range map[string]string{
		"Content-Type":           "text/markdown; charset=utf-8",
		"Content-Disposition":    `attachment; filename="Krebs Cycle.md"`,
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "private, no-store",
	} {
		if got := dl.header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if csp := dl.header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("download CSP %q", csp)
	}

	res := b.post(path, path+"/delete", nil)
	if res.status != http.StatusSeeOther || res.location != "/documents" {
		t.Fatalf("delete: %d %q", res.status, res.location)
	}
	if res := b.get(path); res.status != http.StatusNotFound {
		t.Errorf("deleted document: %d", res.status)
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("file not removed from disk: %v", files)
	}
}

func TestUploadAllSupportedTypes(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	cases := map[string][]byte{
		"slides.pdf": []byte("%PDF-1.4\n1 0 obj\n"),
		"essay.docx": docxBytes(t),
		"notes.txt":  []byte("plain notes"),
		"README.md":  []byte("# readme"),
	}
	for name, content := range cases {
		path := b.mustUpload(name, content, nil)
		if dl := b.get(path + "/download"); dl.body != string(content) {
			t.Errorf("%s: downloaded content differs", name)
		}
	}
	if n := len(a.storedFiles(t)); n != len(cases) {
		t.Errorf("%d files stored", n)
	}
}

func TestUploadRejectsInvalidFiles(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	cases := []struct {
		name    string
		content []byte
		want    string
	}{
		{"", nil, "Choose a file"},
		{"malware.exe", []byte("MZ\x90\x00"), "Only PDF, DOCX, TXT and Markdown"},
		{"page.html", []byte("<html>"), "Only PDF, DOCX, TXT and Markdown"},
		{"fake.pdf", []byte("<script>alert(1)</script>"), "do not match"},
		{"fake.docx", []byte("PK\x03\x04not a zip"), "do not match"},
		{"binary.txt", []byte("abc\x00def"), "do not match"},
		{"empty.md", []byte{}, "empty"},
		{"big.txt", bytes.Repeat([]byte("a"), testMaxUpload+1), "larger than the 64 KB upload limit"},
	}
	for _, c := range cases {
		res := b.upload(c.name, c.content, url.Values{"title": {"Kept title"}})
		if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.body, c.want) {
			t.Errorf("%q: %d, body lacks %q", c.name, res.status, c.want)
			continue
		}
		if !strings.Contains(res.body, `value="Kept title"`) {
			t.Errorf("%q: form input not kept", c.name)
		}
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("rejected uploads left files: %v", files)
	}
}

func TestUploadOversizeBodyIsCutOff(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	// Far beyond the limit plus multipart allowance: the body is not read in full.
	res := b.upload("huge.txt", bytes.Repeat([]byte("a"), testMaxUpload+2<<20), nil)
	if res.status != http.StatusRequestEntityTooLarge || !strings.Contains(res.body, "File too large") ||
		!strings.Contains(res.body, "64 KB") {
		t.Fatalf("oversize: %d\n%s", res.status, res.body)
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("oversize upload left files: %v", files)
	}
}

func TestUploadRequiresCSRFToken(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "notes.txt")
	fw.Write([]byte("hello"))
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, a.server.URL+"/documents", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if res := b.do(req); res.status != http.StatusForbidden {
		t.Fatalf("upload without token: %d", res.status)
	}
	if files := a.storedFiles(t); len(files) != 0 {
		t.Errorf("forged upload stored: %v", files)
	}
}

func TestUploadFilenameIsSanitized(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	path := b.mustUpload(`..\..\évil "name".txt`, []byte("x"), nil)
	dl := b.get(path + "/download")
	cd := dl.header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") || strings.Contains(cd, "..") || strings.Contains(cd, `\`) {
		t.Errorf("Content-Disposition %q", cd)
	}
	if !strings.Contains(cd, "filename*=utf-8''%C3%A9vil%20%22name%22.txt") {
		t.Errorf("non-ASCII name not encoded: %q", cd)
	}
}

func TestDocumentsAreOwnerOnly(t *testing.T) {
	a := newApp(t)
	alice := registerAs(t, a, "Alice", "alice@example.com")
	bob := registerAs(t, a, "Bob", "bob@example.com")

	path := alice.mustUpload("private.txt", []byte("alice's notes"), nil)
	if res := alice.post("/collections", "/collections", url.Values{"name": {"Alice stuff"}}); res.status != http.StatusSeeOther {
		t.Fatal("create collection")
	}
	aliceCollection := alice.get("/collections").body
	cid := regexp.MustCompile(`href="/collections/(\d+)"`).FindStringSubmatch(aliceCollection)[1]

	// Bob's collection, to try linking alice's document into.
	bob.post("/collections", "/collections", url.Values{"name": {"Bob stuff"}})
	bobCID := regexp.MustCompile(`href="/collections/(\d+)"`).FindStringSubmatch(bob.get("/collections").body)[1]

	for _, p := range []string{path, path + "/download", "/collections/" + cid, "/documents?collection=" + cid} {
		if res := bob.get(p); res.status != http.StatusNotFound {
			t.Errorf("GET %s as bob: %d", p, res.status)
		}
	}
	posts := map[string]url.Values{
		path + "/rename":                         {"title": {"pwned"}},
		path + "/delete":                         nil,
		path + "/collections":                    {"collection_id": {bobCID}},
		path + "/collections/" + cid + "/remove": nil,
		"/collections/" + cid:                    {"name": {"pwned"}},
		"/collections/" + cid + "/delete":        nil,
		"/documents/999999/rename":               {"title": {"x"}},
	}
	for p, form := range posts {
		res := bob.post("/dashboard", p, form)
		if res.status != http.StatusNotFound {
			t.Errorf("POST %s as bob: %d", p, res.status)
		}
	}
	if list := bob.get("/documents"); strings.Contains(list.body, "private.txt") {
		t.Error("bob sees alice's document in his list")
	}

	page := alice.get(path)
	if page.status != http.StatusOK || !strings.Contains(page.body, "private") || strings.Contains(page.body, "pwned") {
		t.Errorf("alice's document was changed: %d", page.status)
	}
	if !strings.Contains(alice.get("/collections").body, "Alice stuff") {
		t.Error("alice's collection was changed")
	}
	if len(a.storedFiles(t)) != 1 {
		t.Error("alice's file was removed")
	}
}

func TestRenameDocument(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()
	path := b.mustUpload("lecture.txt", []byte("x"), url.Values{"title": {"Lecture 1"}})

	if res := b.post(path, path+"/rename", url.Values{"title": {"  "}}); res.status != http.StatusUnprocessableEntity ||
		!strings.Contains(res.body, "Enter a title") {
		t.Fatalf("blank title: %d", res.status)
	}
	res := b.post(path, path+"/rename", url.Values{"title": {"Lecture 1: Cells"}})
	if res.status != http.StatusSeeOther || res.location != path {
		t.Fatalf("rename: %d %q", res.status, res.location)
	}
	if page := b.get(path); !strings.Contains(page.body, "Lecture 1: Cells") || !strings.Contains(page.body, "was renamed") {
		t.Error("rename not shown")
	}
	if res := b.get("/documents/abc"); res.status != http.StatusNotFound {
		t.Errorf("non-numeric id: %d", res.status)
	}
}

func TestCollections(t *testing.T) {
	a := newApp(t)
	b := a.browser(t)
	b.register()

	res := b.post("/collections", "/collections", url.Values{"name": {"Biology"}, "description": {"BIO 101"}})
	if res.status != http.StatusSeeOther {
		t.Fatalf("create: %d", res.status)
	}
	bio := res.location
	bioID := strings.TrimPrefix(bio, "/collections/")
	if res := b.post("/collections", "/collections", url.Values{"name": {"biology"}}); res.status != http.StatusUnprocessableEntity ||
		!strings.Contains(res.body, "already have a collection") {
		t.Errorf("duplicate: %d", res.status)
	}
	if res := b.post("/collections", "/collections", url.Values{"name": {""}}); res.status != http.StatusUnprocessableEntity {
		t.Errorf("blank name: %d", res.status)
	}

	// Upload straight into the collection; a bogus collection id is rejected.
	if res := b.upload("x.txt", []byte("x"), url.Values{"collection_id": {"abc"}}); res.status != http.StatusUnprocessableEntity {
		t.Errorf("bogus collection: %d", res.status)
	}
	inBio := b.mustUpload("cells.txt", []byte("cells"), url.Values{"collection_id": {bioID}})
	other := b.mustUpload("history.txt", []byte("history"), url.Values{"title": {"History essay"}})

	page := b.get(bio)
	if !strings.Contains(page.body, "cells") || strings.Contains(page.body, "History essay") || !strings.Contains(page.body, "BIO 101") {
		t.Errorf("collection page contents wrong")
	}
	if list := b.get("/documents?collection=" + bioID); strings.Contains(list.body, "History essay") || !strings.Contains(list.body, inBio) {
		t.Error("collection filter wrong")
	}
	if list := b.get("/documents?q=essay"); !strings.Contains(list.body, "History essay") || strings.Contains(list.body, inBio+`"`) {
		t.Error("search filter wrong")
	}

	// Add the other document, then remove it again from the collection page.
	if res := b.post(other, other+"/collections", url.Values{"collection_id": {bioID}}); res.status != http.StatusSeeOther {
		t.Fatalf("add: %d", res.status)
	}
	if !strings.Contains(b.get(bio).body, "History essay") {
		t.Error("document not added")
	}
	res = b.post(bio, other+"/collections/"+bioID+"/remove", url.Values{"next": {bio}})
	if res.status != http.StatusSeeOther || res.location != bio {
		t.Fatalf("remove: %d %q", res.status, res.location)
	}
	if strings.Contains(b.get(bio).body, "History essay") {
		t.Error("document not removed")
	}

	if res := b.post(bio, bio, url.Values{"name": {"Cell biology"}, "description": {""}}); res.status != http.StatusSeeOther {
		t.Fatalf("update: %d", res.status)
	}
	if !strings.Contains(b.get("/collections").body, "Cell biology") {
		t.Error("rename not shown")
	}

	if res := b.post(bio, bio+"/delete", nil); res.status != http.StatusSeeOther || res.location != "/collections" {
		t.Fatalf("delete: %d", res.status)
	}
	if res := b.get(bio); res.status != http.StatusNotFound {
		t.Error("collection not deleted")
	}
	if res := b.get(inBio); res.status != http.StatusOK {
		t.Error("documents must survive collection deletion")
	}
}

func TestDocumentPagesRequireLogin(t *testing.T) {
	a := newApp(t)
	owner := a.browser(t)
	owner.register()
	path := owner.mustUpload("a.txt", []byte("a"), nil)

	anon := a.browser(t)
	for _, p := range []string{"/documents", "/documents/upload", path, path + "/download", "/collections"} {
		if res := anon.get(p); res.status != http.StatusSeeOther || !strings.HasPrefix(res.location, "/login") {
			t.Errorf("%s: %d %q", p, res.status, res.location)
		}
	}
}

func docxBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte("<xml/>"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
