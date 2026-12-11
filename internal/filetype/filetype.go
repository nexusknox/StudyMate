// Package filetype decides whether an uploaded file is a supported study
// document. A file is accepted only when its extension and its content
// agree: the extension picks the expected format and the content must
// actually be in that format.
package filetype

import (
	"archive/zip"
	"bufio"
	"bytes"
	"errors"
	"io"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Type is a supported document format.
type Type struct {
	// Name is stored in documents.file_type.
	Name string
	// Label is shown to users.
	Label       string
	ContentType string
}

// Supported formats.
var (
	PDF      = Type{Name: "pdf", Label: "PDF", ContentType: "application/pdf"}
	DOCX     = Type{Name: "docx", Label: "Word (DOCX)", ContentType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document"}
	Text     = Type{Name: "txt", Label: "Text", ContentType: "text/plain; charset=utf-8"}
	Markdown = Type{Name: "md", Label: "Markdown", ContentType: "text/markdown; charset=utf-8"}
)

var byExtension = map[string]Type{
	".pdf":      PDF,
	".docx":     DOCX,
	".txt":      Text,
	".md":       Markdown,
	".markdown": Markdown,
}

// AcceptAttr is the value for the file input's accept attribute.
const AcceptAttr = ".pdf,.docx,.txt,.md,.markdown"

// Errors returned by Detect.
var (
	ErrEmpty           = errors.New("file is empty")
	ErrUnsupportedType = errors.New("unsupported file type")
	ErrContentMismatch = errors.New("file content does not match its type")

	errNotDocx      = errors.New("not a Word document")
	errBinaryText   = errors.New("text file contains binary data")
	errTextEncoding = errors.New("text file is not valid UTF-8")
)

const (
	maxPDFHeaderOffset = 1024
	textReadBufferSize = 64 << 10
)

var (
	pdfMagic            = []byte("%PDF-")
	zipLocalHeaderMagic = []byte("PK\x03\x04")
	utf8BOM             = []byte{0xEF, 0xBB, 0xBF}
	docxRequiredEntries = []string{"[Content_Types].xml", "word/document.xml"}
)

// Detect checks a file of the given size against the format implied by its
// name. It returns ErrUnsupportedType for unknown extensions and an error
// wrapping ErrContentMismatch when the bytes are not in the expected format.
func Detect(filename string, r io.ReaderAt, size int64) (Type, error) {
	t, ok := byExtension[strings.ToLower(path.Ext(baseName(filename)))]
	if !ok {
		return Type{}, ErrUnsupportedType
	}
	if size <= 0 {
		return Type{}, ErrEmpty
	}
	var err error
	switch t {
	case PDF:
		err = checkPDF(r, size)
	case DOCX:
		err = checkDOCX(r, size)
	default:
		err = checkText(io.NewSectionReader(r, 0, size))
	}
	if err != nil {
		return Type{}, errors.Join(ErrContentMismatch, err)
	}
	return t, nil
}

// checkPDF looks for the "%PDF-" header. The PDF specification lets readers
// tolerate a little junk before it, so the first 1 KiB is searched.
func checkPDF(r io.ReaderAt, size int64) error {
	head := make([]byte, min(size, int64(maxPDFHeaderOffset)))
	if _, err := r.ReadAt(head, 0); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if !bytes.Contains(head, pdfMagic) {
		return errors.New("missing PDF header")
	}
	return nil
}

// checkDOCX requires a ZIP archive containing the Word document parts. Only
// the central directory is read; nothing is decompressed.
func checkDOCX(r io.ReaderAt, size int64) error {
	head := make([]byte, len(zipLocalHeaderMagic))
	if _, err := r.ReadAt(head, 0); err != nil || !bytes.Equal(head, zipLocalHeaderMagic) {
		return errNotDocx
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return errNotDocx
	}
	found := map[string]bool{}
	for _, f := range zr.File {
		found[f.Name] = true
	}
	for _, name := range docxRequiredEntries {
		if !found[name] {
			return errNotDocx
		}
	}
	return nil
}

// checkText requires valid UTF-8 (an optional BOM is allowed) without NUL
// bytes or other control characters typical of binary files.
func checkText(r io.Reader) error {
	br := bufio.NewReaderSize(r, textReadBufferSize)
	if bom, _ := br.Peek(len(utf8BOM)); bytes.Equal(bom, utf8BOM) {
		br.Discard(len(utf8BOM))
	}
	for {
		c, size, err := br.ReadRune()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if c == utf8.RuneError && size == 1 {
			return errTextEncoding
		}
		if c == 0 || (unicode.IsControl(c) && c != '\n' && c != '\r' && c != '\t' && c != '\f') {
			return errBinaryText
		}
	}
}

// baseName strips any directory part, whichever separator the client used.
func baseName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// maxFilenameBytes matches the documents.original_filename limit and common
// filesystem limits.
const maxFilenameBytes = 255

// CleanFilename turns a client-supplied file name into safe display
// metadata: directory parts, control and invalid characters are removed and
// the result is limited to 255 bytes, keeping the extension. It never
// returns an empty string.
func CleanFilename(name string) string {
	name = strings.ToValidUTF8(baseName(name), "")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" {
		return "document"
	}
	if len(name) > maxFilenameBytes {
		ext := path.Ext(name)
		if len(ext) > 16 {
			ext = ""
		}
		stem := name[:maxFilenameBytes-len(ext)]
		for !utf8.ValidString(stem) {
			stem = stem[:len(stem)-1]
		}
		name = stem + ext
	}
	return name
}

// Title derives a default document title from a cleaned file name.
func Title(filename string) string {
	t := strings.TrimSpace(strings.TrimSuffix(filename, path.Ext(filename)))
	if t == "" {
		return filename
	}
	return t
}
