// Package extract turns stored study documents into normalized plain text.
//
// Each format has its own extractor that produces Blocks: runs of text with
// the page number (when the format has pages) and the heading path they
// belong to. Extract then normalizes the text and enforces size limits.
//
// Every extractor treats its input as untrusted: archive sizes are checked
// before and while decompressing, parsers are bounded, and panics inside
// third-party parsers are turned into errors.
package extract

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Block is a run of text with its location in the source document.
type Block struct {
	// Page is the 1-based page number, or 0 when the format has no pages.
	Page int
	// Section is the heading path, e.g. "Chapter 2 > Enzymes", or "".
	Section string
	Text    string
}

// Result is the extracted, normalized text of a document.
type Result struct {
	// Blocks are in document order and never empty.
	Blocks []Block
	// PageCount is the number of pages in the source, or 0 when the format
	// has no pages.
	PageCount int
	// Chars is the number of characters (code points) across all blocks.
	Chars int
	// Truncated reports that pages or text beyond the limits were dropped.
	Truncated bool
}

// Limits bound the work done for one document.
type Limits struct {
	// MaxPages caps the number of PDF pages read.
	MaxPages int
	// MaxChars caps the normalized text kept.
	MaxChars int
	// MaxXMLBytes caps the decompressed size of a DOCX's main XML part.
	MaxXMLBytes int64
}

// DefaultMaxXMLBytes is used when Limits.MaxXMLBytes is zero.
const DefaultMaxXMLBytes = 128 << 20

// maxSectionRunes keeps heading paths well inside the database limit.
const maxSectionRunes = 300

// Errors describing why a document could not be extracted. They are safe to
// map to user-facing messages.
var (
	ErrUnsupported = errors.New("unsupported file type")
	ErrNoText      = errors.New("no extractable text")
	ErrMalformed   = errors.New("file is damaged or not in the expected format")
	ErrEncrypted   = errors.New("file is encrypted")
	ErrTooLarge    = errors.New("file content exceeds processing limits")
)

// extractor reads raw blocks from data. Extractors may return more text
// than the limits allow; Extract trims it.
type extractor func(ctx context.Context, data []byte, lim Limits) (blocks []Block, pages int, truncated bool, err error)

var extractors = map[string]extractor{
	"pdf":  extractPDF,
	"docx": extractDOCX,
	"txt":  extractText,
	"md":   extractMarkdown,
}

// Extract reads the text of a document of the given file type ("pdf",
// "docx", "txt" or "md"), normalizes it and applies the limits.
func Extract(ctx context.Context, fileType string, data []byte, lim Limits) (*Result, error) {
	fn, ok := extractors[fileType]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnsupported, fileType)
	}
	if lim.MaxXMLBytes <= 0 {
		lim.MaxXMLBytes = DefaultMaxXMLBytes
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, pages, truncated, err := fn(ctx, data, lim)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	res := &Result{PageCount: pages, Truncated: truncated}
	for _, b := range raw {
		text := Normalize(b.Text)
		if text == "" {
			continue
		}
		n := utf8.RuneCountInString(text)
		if lim.MaxChars > 0 && res.Chars+n > lim.MaxChars {
			text = strings.TrimSpace(truncateRunes(text, lim.MaxChars-res.Chars))
			res.Truncated = true
			if text != "" {
				res.Blocks = append(res.Blocks, Block{Page: b.Page, Section: cleanSection(b.Section), Text: text})
				res.Chars += utf8.RuneCountInString(text)
			}
			break
		}
		res.Blocks = append(res.Blocks, Block{Page: b.Page, Section: cleanSection(b.Section), Text: text})
		res.Chars += n
	}
	if len(res.Blocks) == 0 {
		return nil, ErrNoText
	}
	return res, nil
}

func cleanSection(s string) string {
	s = strings.Join(strings.Fields(Normalize(s)), " ")
	if utf8.RuneCountInString(s) > maxSectionRunes {
		s = strings.TrimSpace(truncateRunes(s, maxSectionRunes-1)) + "\u2026"
	}
	return s
}

// truncateRunes returns the first n runes of s.
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// headingPath tracks nested headings and renders them as "A > B > C".
type headingPath struct {
	levels [7]string // index 1..6
}

func (h *headingPath) set(level int, title string) {
	if level < 1 {
		level = 1
	}
	if level > 6 {
		level = 6
	}
	h.levels[level] = strings.TrimSpace(title)
	for i := level + 1; i < len(h.levels); i++ {
		h.levels[i] = ""
	}
}

func (h *headingPath) String() string {
	var parts []string
	for _, l := range h.levels[1:] {
		if l != "" {
			parts = append(parts, l)
		}
	}
	return strings.Join(parts, " > ")
}
