package filetype_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nexusknox/studymate/internal/filetype"
)

// zipWith builds a ZIP archive containing the named (empty) entries.
func zipWith(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range names {
		w, err := zw.Create(n)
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

func detect(name string, content []byte) (filetype.Type, error) {
	return filetype.Detect(name, bytes.NewReader(content), int64(len(content)))
}

func TestDetectAccepts(t *testing.T) {
	docx := zipWith(t, "[Content_Types].xml", "_rels/.rels", "word/document.xml")
	cases := []struct {
		name    string
		content []byte
		want    filetype.Type
	}{
		{"notes.pdf", []byte("%PDF-1.7\n%âãÏÓ\n1 0 obj"), filetype.PDF},
		{"NOTES.PDF", []byte("%PDF-1.4"), filetype.PDF},
		{"junk-prefix.pdf", append(bytes.Repeat([]byte{' '}, 100), "%PDF-1.4"...), filetype.PDF},
		{"essay.docx", docx, filetype.DOCX},
		{"todo.txt", []byte("Revise chapter 3\r\n\tThermodynamics\n"), filetype.Text},
		{"bom.txt", []byte("\xEF\xBB\xBFHello"), filetype.Text},
		{"unicode.txt", []byte("Gr\u00fc\u00dfe \u65e5\u672c \U0001F4DA \uFFFD"), filetype.Text},
		{"README.md", []byte("# Heading\n\n* item"), filetype.Markdown},
		{"guide.markdown", []byte("text"), filetype.Markdown},
		{`C:\Users\x\lecture.txt`, []byte("path stripped"), filetype.Text},
	}
	for _, c := range cases {
		got, err := detect(c.name, c.content)
		if err != nil || got != c.want {
			t.Errorf("%s: got %v, %v; want %v", c.name, got.Name, err, c.want.Name)
		}
	}
}

func TestDetectRejects(t *testing.T) {
	pdf := []byte("%PDF-1.7 ...")
	cases := []struct {
		name    string
		content []byte
		want    error
	}{
		{"virus.exe", []byte("MZ\x90\x00"), filetype.ErrUnsupportedType},
		{"page.html", []byte("<html>"), filetype.ErrUnsupportedType},
		{"noext", []byte("hello"), filetype.ErrUnsupportedType},
		{"notes.pdf.exe", pdf, filetype.ErrUnsupportedType},
		{"old.doc", []byte("\xD0\xCF\x11\xE0"), filetype.ErrUnsupportedType},
		{"empty.txt", nil, filetype.ErrEmpty},
		{"fake.pdf", []byte("<html><script>alert(1)</script>"), filetype.ErrContentMismatch},
		{"late-header.pdf", append(bytes.Repeat([]byte{' '}, 2000), "%PDF-1.4"...), filetype.ErrContentMismatch},
		{"fake.docx", pdf, filetype.ErrContentMismatch},
		{"plain-zip.docx", zipWith(t, "a.txt"), filetype.ErrContentMismatch},
		{"xlsx.docx", zipWith(t, "[Content_Types].xml", "xl/workbook.xml"), filetype.ErrContentMismatch},
		{"truncated.docx", []byte("PK\x03\x04garbage"), filetype.ErrContentMismatch},
		{"binary.txt", []byte("hello\x00world"), filetype.ErrContentMismatch},
		{"latin1.txt", []byte("caf\xe9"), filetype.ErrContentMismatch},
		{"control.md", []byte("bell\x07"), filetype.ErrContentMismatch},
		{"utf16.txt", []byte("\xFF\xFEh\x00i\x00"), filetype.ErrContentMismatch},
	}
	for _, c := range cases {
		_, err := detect(c.name, c.content)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

func TestDetectTextChecksWholeFile(t *testing.T) {
	// The invalid byte sits beyond the first read buffer.
	content := append(bytes.Repeat([]byte("a"), 200<<10), 0x00)
	if _, err := detect("big.txt", content); !errors.Is(err, filetype.ErrContentMismatch) {
		t.Errorf("late NUL byte not detected: %v", err)
	}
	// A multi-byte rune straddling a buffer boundary is fine.
	content = append(bytes.Repeat([]byte("a"), 64<<10-1), "\u00e9\u00e9"...)
	if _, err := detect("ok.txt", content); err != nil {
		t.Errorf("valid text rejected: %v", err)
	}
}

func TestCleanFilename(t *testing.T) {
	long := strings.Repeat("\u00e9", 200) + ".pdf" // 404 bytes
	cases := map[string]string{
		"notes.pdf":                  "notes.pdf",
		"../../etc/passwd":           "passwd",
		`C:\Users\me\Lecture 1.docx`: "Lecture 1.docx",
		"bad\x00name\r\n.txt":        "badname.txt",
		"  .hidden.md ":              "hidden.md",
		"\u202Eexe.txt":              "exe.txt", // right-to-left override removed
		"":                           "document",
		"..":                         "document",
		"/":                          "document",
		"caf\xe9.txt":                "caf.txt",
	}
	for in, want := range cases {
		if got := filetype.CleanFilename(in); got != want {
			t.Errorf("CleanFilename(%q) = %q, want %q", in, got, want)
		}
	}
	got := filetype.CleanFilename(long)
	if len(got) > 255 || !strings.HasSuffix(got, ".pdf") || !utf8.ValidString(got) {
		t.Errorf("long name: %d bytes, %q", len(got), got[len(got)-8:])
	}
}

func TestTitle(t *testing.T) {
	cases := map[string]string{
		"Lecture 1.docx": "Lecture 1",
		"notes":          "notes",
		".md":            ".md",
		"a.b.pdf":        "a.b",
	}
	for in, want := range cases {
		if got := filetype.Title(in); got != want {
			t.Errorf("Title(%q) = %q, want %q", in, got, want)
		}
	}
}
