package service_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nexusknox/studymate/internal/models"
	"github.com/nexusknox/studymate/internal/service"
	"github.com/nexusknox/studymate/internal/testutil"
)

type docFixture struct {
	svc         *service.DocumentService
	collections *service.CollectionService
	docs        *testutil.MemoryDocuments
	files       *testutil.MemoryFiles
}

const maxUpload = 1 << 10

func newDocFixture() *docFixture {
	store := testutil.NewMemoryStore()
	docs, cols := store.Documents(), store.Collections()
	files := testutil.NewMemoryFiles()
	return &docFixture{
		svc:         service.NewDocumentService(docs, cols, store.Chunks(), files, maxUpload, testutil.DiscardLogger()),
		collections: service.NewCollectionService(cols),
		docs:        docs,
		files:       files,
	}
}

func upload(name string, content []byte) service.UploadInput {
	return service.UploadInput{Filename: name, Size: int64(len(content)), Content: bytes.NewReader(content)}
}

func fieldErr(t *testing.T, err error, field string) string {
	t.Helper()
	var ve *service.ValidationError
	if !errors.As(err, &ve) || ve.Fields[field] == "" {
		t.Fatalf("expected validation error on %q, got %v", field, err)
	}
	return ve.Fields[field]
}

func TestUploadStoresFileAndMetadata(t *testing.T) {
	f := newDocFixture()
	ctx := context.Background()
	content := []byte("# Photosynthesis\n\nLight reactions...")

	d, err := f.svc.Upload(ctx, 1, upload(`C:\fakepath\..\Bio Notes.md`, content))
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == 0 || d.Title != "Bio Notes" || d.OriginalFilename != "Bio Notes.md" || d.FileType != "md" ||
		d.ContentType != "text/markdown; charset=utf-8" || d.SizeBytes != int64(len(content)) ||
		d.Status != models.StatusPending || len(d.ChecksumSHA256) != 64 {
		t.Fatalf("unexpected document: %+v", d)
	}
	if !strings.HasPrefix(d.StorageKey, "1/") || strings.Contains(d.StorageKey, "Bio") {
		t.Errorf("storage key must not derive from the file name: %q", d.StorageKey)
	}
	if stored, ok := f.files.Get(d.StorageKey); !ok || !bytes.Equal(stored, content) {
		t.Error("file not stored")
	}

	in := upload("lecture.txt", []byte("hello"))
	in.Title = "  Week 1 lecture  "
	d, err = f.svc.Upload(ctx, 1, in)
	if err != nil || d.Title != "Week 1 lecture" {
		t.Fatalf("custom title: %+v %v", d, err)
	}
}

func TestUploadValidation(t *testing.T) {
	f := newDocFixture()
	ctx := context.Background()
	cases := []struct {
		in    service.UploadInput
		field string
		msg   string
	}{
		{service.UploadInput{}, "file", "Choose a file"},
		{upload("big.txt", bytes.Repeat([]byte("a"), maxUpload+1)), "file", "larger than the 1 KB upload limit"},
		{upload("app.exe", []byte("MZ")), "file", "Only PDF, DOCX, TXT and Markdown"},
		{upload("empty.txt", nil), "file", "empty"},
		{upload("fake.pdf", []byte("<html>")), "file", "do not match"},
		{upload("bin.txt", []byte{0, 1, 2}), "file", "do not match"},
		{func() service.UploadInput {
			in := upload("ok.txt", []byte("ok"))
			in.Title = strings.Repeat("x", 201)
			return in
		}(), "title", "at most 200"},
		{func() service.UploadInput {
			in := upload("ok.txt", []byte("ok"))
			in.CollectionID = 999
			return in
		}(), "collection_id", "your collections"},
	}
	for _, c := range cases {
		_, err := f.svc.Upload(ctx, 1, c.in)
		if msg := fieldErr(t, err, c.field); !strings.Contains(msg, c.msg) {
			t.Errorf("%s: message %q does not mention %q", c.in.Filename, msg, c.msg)
		}
	}
	if f.files.Count() != 0 || f.docs.Count() != 0 {
		t.Errorf("rejected uploads left %d files and %d documents", f.files.Count(), f.docs.Count())
	}
}

func TestUploadIntoCollection(t *testing.T) {
	f := newDocFixture()
	ctx := context.Background()
	mine, _ := f.collections.Create(ctx, 1, service.CollectionInput{Name: "Physics"})
	theirs, _ := f.collections.Create(ctx, 2, service.CollectionInput{Name: "Secret"})

	in := upload("waves.txt", []byte("waves"))
	in.CollectionID = theirs.ID
	_, err := f.svc.Upload(ctx, 1, in)
	fieldErr(t, err, "collection_id")

	in = upload("waves.txt", []byte("waves"))
	in.CollectionID = mine.ID
	d, err := f.svc.Upload(ctx, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	in2, _ := f.collections.ForDocument(ctx, 1, d.ID)
	if len(in2) != 1 || in2[0].ID != mine.ID {
		t.Errorf("document not in collection: %+v", in2)
	}
}

func TestUploadDOCX(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range []string{"[Content_Types].xml", "word/document.xml"} {
		w, _ := zw.Create(n)
		w.Write([]byte("<x/>"))
	}
	zw.Close()
	d, err := newDocFixture().svc.Upload(context.Background(), 1, upload("essay.docx", buf.Bytes()))
	if err != nil || d.FileType != "docx" {
		t.Fatalf("docx upload: %+v %v", d, err)
	}
}

func TestUploadCleansUpFileWhenInsertFails(t *testing.T) {
	f := newDocFixture()
	f.docs.FailCreate = testutil.ErrInjected
	if _, err := f.svc.Upload(context.Background(), 1, upload("a.txt", []byte("a"))); !errors.Is(err, testutil.ErrInjected) {
		t.Fatalf("got %v", err)
	}
	if f.files.Count() != 0 {
		t.Error("file left behind after failed insert")
	}
}

func TestUploadStorageFailure(t *testing.T) {
	f := newDocFixture()
	f.files.FailSave = testutil.ErrInjected
	if _, err := f.svc.Upload(context.Background(), 1, upload("a.txt", []byte("a"))); !errors.Is(err, testutil.ErrInjected) {
		t.Fatalf("got %v", err)
	}
	if f.docs.Count() != 0 {
		t.Error("metadata saved without a file")
	}
}

func TestUploadRejectsSizeMismatch(t *testing.T) {
	f := newDocFixture()
	in := upload("a.txt", []byte("abc"))
	in.Size = 2 // declared size disagrees with the content
	if _, err := f.svc.Upload(context.Background(), 1, in); err == nil {
		t.Fatal("expected error")
	}
	if f.files.Count() != 0 || f.docs.Count() != 0 {
		t.Error("partial upload kept")
	}
}

func TestDocumentOwnership(t *testing.T) {
	f := newDocFixture()
	ctx := context.Background()
	d, err := f.svc.Upload(ctx, 1, upload("mine.txt", []byte("private")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, 2, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Get: %v", err)
	}
	if _, _, err := f.svc.Open(ctx, 2, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Open: %v", err)
	}
	if err := f.svc.Rename(ctx, 2, d.ID, "x"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Rename: %v", err)
	}
	if err := f.svc.Delete(ctx, 2, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("Delete: %v", err)
	}
	if list, _ := f.svc.List(ctx, 2, models.DocumentFilter{}); len(list) != 0 {
		t.Errorf("List leaked %d documents", len(list))
	}
	if f.files.Count() != 1 {
		t.Error("file removed by another user")
	}
}

func TestRenameOpenAndDelete(t *testing.T) {
	f := newDocFixture()
	ctx := context.Background()
	d, _ := f.svc.Upload(ctx, 1, upload("notes.txt", []byte("notes")))

	fieldErr(t, f.svc.Rename(ctx, 1, d.ID, "   "), "title")
	if err := f.svc.Rename(ctx, 1, d.ID, " Exam notes "); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, 1, d.ID); got.Title != "Exam notes" {
		t.Errorf("title %q", got.Title)
	}

	doc, file, err := f.svc.Open(ctx, 1, d.ID)
	if err != nil || doc.ID != d.ID {
		t.Fatalf("Open: %v", err)
	}
	file.Close()

	if err := f.svc.Delete(ctx, 1, d.ID); err != nil {
		t.Fatal(err)
	}
	if f.files.Count() != 0 {
		t.Error("file not deleted with the document")
	}
	if _, err := f.svc.Get(ctx, 1, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Error("document not deleted")
	}
}

func TestDeleteSucceedsWhenFileRemovalFails(t *testing.T) {
	f := newDocFixture()
	ctx := context.Background()
	d, _ := f.svc.Upload(ctx, 1, upload("notes.txt", []byte("notes")))
	f.files.FailDelete = testutil.ErrInjected
	if err := f.svc.Delete(ctx, 1, d.ID); err != nil {
		t.Fatalf("delete should succeed and log the leftover file: %v", err)
	}
	if f.docs.Count() != 0 {
		t.Error("metadata not deleted")
	}
}

func TestOpenMissingFile(t *testing.T) {
	f := newDocFixture()
	ctx := context.Background()
	d, _ := f.svc.Upload(ctx, 1, upload("notes.txt", []byte("notes")))
	f.files.Delete(ctx, d.StorageKey)
	if _, _, err := f.svc.Open(ctx, 1, d.ID); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{
		0: "0 bytes", 512: "512 bytes", 1024: "1 KB", 1536: "2 KB",
		25 << 20: "25 MB", 3<<20 + 1<<19: "3.5 MB",
	}
	for n, want := range cases {
		if got := service.FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
