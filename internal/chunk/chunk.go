// Package chunk splits extracted document text into overlapping chunks for
// retrieval.
//
// Sizes are measured in characters (Unicode code points), which is simple,
// deterministic and independent of any tokenizer. Chunks end at the best
// natural boundary found in the second half of the size window: the start
// of a segment (page or section), a paragraph break, then the end of a
// sentence, then a line break, then any whitespace. Only text without any
// of those (such as long runs of CJK characters) is cut at exactly Size
// characters.
//
// The same input and options always produce the same chunks.
package chunk

import (
	"errors"
	"sort"
	"unicode"
)

// Segment is a piece of source text with its location, e.g. one PDF page
// or one Markdown section.
type Segment struct {
	// Page is 1-based, or 0 when the format has no pages.
	Page    int
	Section string
	Text    string
}

// Chunk is a piece of the joined text.
type Chunk struct {
	// Index is the 0-based position of the chunk in the document.
	Index int
	Text  string
	// CharStart and CharEnd are code point offsets of Text in the joined
	// text (segments separated by a blank line); Text equals
	// joined[CharStart:CharEnd].
	CharStart, CharEnd int
	// PageStart and PageEnd are the first and last pages the chunk covers,
	// or 0 when unknown.
	PageStart, PageEnd int
	// Section is the section of the segment the chunk starts in.
	Section string
}

// Options configure Split.
type Options struct {
	// Size is the maximum chunk length in characters.
	Size int
	// Overlap is how many characters of the end of a chunk are repeated at
	// the start of the next, so that content cut at a boundary is still
	// retrievable with its context. The overlap start is moved forward to a
	// word boundary, so it may be slightly shorter.
	Overlap int
}

// ErrInvalidOptions is returned for a non-positive size or an overlap
// outside [0, Size).
var ErrInvalidOptions = errors.New("chunk: size must be positive and overlap in [0, size)")

// separator is placed between segments in the joined text.
const separator = "\n\n"

type span struct {
	start, end int // rune offsets in the joined text
	seg        int
}

// Split joins the segments and cuts the result into chunks.
func Split(segments []Segment, opt Options) ([]Chunk, error) {
	if opt.Size <= 0 || opt.Overlap < 0 || opt.Overlap >= opt.Size {
		return nil, ErrInvalidOptions
	}

	var text []rune
	spans := make([]span, 0, len(segments))
	for i, s := range segments {
		if len(spans) > 0 {
			text = append(text, []rune(separator)...)
		}
		start := len(text)
		text = append(text, []rune(s.Text)...)
		spans = append(spans, span{start: start, end: len(text), seg: i})
	}

	var chunks []Chunk
	n := len(text)
	start := skipSpace(text, 0, n)
	for start < n {
		end := n
		newSection := false
		if limit := start + opt.Size; limit < n {
			// A segment boundary (page or section start) in the second half
			// of the window is the best place to cut: headings then open
			// their chunk instead of trailing the previous one.
			if i, ok := lastBoundary(spans, start+opt.Size/2, limit); ok {
				end = spans[i].start
				newSection = segments[spans[i].seg].Section != segments[spans[i-1].seg].Section
			} else {
				end = breakPoint(text, start, limit)
			}
		}
		contentEnd := end
		for contentEnd > start && unicode.IsSpace(text[contentEnd-1]) {
			contentEnd--
		}
		if contentEnd > start {
			chunks = append(chunks, newChunk(len(chunks), text, start, contentEnd, segments, spans))
		}
		if end >= n {
			break
		}
		next := end
		if !newSection {
			// Overlap repeats context, but never across a section change:
			// it would put the previous section's text under the new one.
			next = overlapStart(text, start, end, opt.Overlap)
		}
		start = skipSpace(text, next, n)
	}
	return chunks, nil
}

// lastBoundary returns the index of the last span (other than the first)
// that starts in (after, limit].
func lastBoundary(spans []span, after, limit int) (int, bool) {
	i := sort.Search(len(spans), func(i int) bool { return spans[i].start > limit }) - 1
	if i >= 1 && spans[i].start > after {
		return i, true
	}
	return 0, false
}

// breakPoint picks where a chunk starting at start should end, at most at
// limit. It returns the end offset (exclusive).
func breakPoint(text []rune, start, limit int) int {
	minEnd := start + (limit-start)/2
	if minEnd <= start {
		minEnd = start + 1
	}
	sentence, line, space := -1, -1, -1
	for i := limit; i > minEnd; i-- {
		// A cut at i ends the chunk before text[i].
		prev, next := text[i-1], text[i]
		switch {
		case prev == '\n' && next == '\n', next == '\n' && i+1 < len(text) && text[i+1] == '\n':
			return i
		case sentence < 0 && isSentenceEnd(prev) && unicode.IsSpace(next):
			sentence = i
		case line < 0 && next == '\n':
			line = i
		case space < 0 && unicode.IsSpace(next):
			space = i
		}
	}
	for _, p := range []int{sentence, line, space} {
		if p > 0 {
			return p
		}
	}
	return limit
}

func isSentenceEnd(r rune) bool {
	switch r {
	case '.', '!', '?', ';', '\u3002', '\uFF01', '\uFF1F', '\u2026':
		return true
	}
	return false
}

// overlapStart returns where the next chunk begins: overlap characters
// before end, moved forward to the start of a word, and always after start
// so that splitting makes progress.
func overlapStart(text []rune, start, end, overlap int) int {
	if overlap <= 0 {
		return end
	}
	next := end - overlap
	if next <= start {
		next = start + 1
	}
	if next > 0 && !unicode.IsSpace(text[next-1]) && !unicode.IsSpace(text[next]) {
		// Mid-word: skip to the next whitespace.
		i := next
		for i < end && !unicode.IsSpace(text[i]) {
			i++
		}
		if i < end {
			next = i
		}
	}
	return next
}

func skipSpace(text []rune, i, n int) int {
	for i < n && unicode.IsSpace(text[i]) {
		i++
	}
	return i
}

func newChunk(index int, text []rune, start, end int, segments []Segment, spans []span) Chunk {
	c := Chunk{Index: index, Text: string(text[start:end]), CharStart: start, CharEnd: end}
	// First span that ends after start.
	first := sort.Search(len(spans), func(i int) bool { return spans[i].end > start })
	if first < len(spans) {
		c.Section = segments[spans[first].seg].Section
	}
	for i := first; i < len(spans) && spans[i].start < end; i++ {
		page := segments[spans[i].seg].Page
		if page <= 0 {
			continue
		}
		if c.PageStart == 0 || page < c.PageStart {
			c.PageStart = page
		}
		if page > c.PageEnd {
			c.PageEnd = page
		}
	}
	return c
}
