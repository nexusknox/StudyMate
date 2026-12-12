package chunk

import (
	"errors"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func split(t *testing.T, segs []Segment, size, overlap int) []Chunk {
	t.Helper()
	chunks, err := Split(segs, Options{Size: size, Overlap: overlap})
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, segs, chunks, size)
	return chunks
}

// joined rebuilds the text that offsets refer to.
func joined(segs []Segment) []rune {
	parts := make([]string, len(segs))
	for i, s := range segs {
		parts[i] = s.Text
	}
	return []rune(strings.Join(parts, separator))
}

// checkInvariants verifies properties every split must have.
func checkInvariants(t *testing.T, segs []Segment, chunks []Chunk, size int) {
	t.Helper()
	text := joined(segs)
	covered := make([]bool, len(text))
	prevStart := -1
	for i, c := range chunks {
		if c.Index != i {
			t.Fatalf("chunk %d has index %d", i, c.Index)
		}
		if n := utf8.RuneCountInString(c.Text); n == 0 || n > size {
			t.Fatalf("chunk %d has %d runes (size %d)", i, n, size)
		}
		if got := string(text[c.CharStart:c.CharEnd]); got != c.Text {
			t.Fatalf("chunk %d offsets do not match text: %q vs %q", i, got, c.Text)
		}
		if c.Text != strings.TrimSpace(c.Text) {
			t.Fatalf("chunk %d not trimmed: %q", i, c.Text)
		}
		if c.CharStart <= prevStart {
			t.Fatalf("chunk %d does not advance: start %d after %d", i, c.CharStart, prevStart)
		}
		prevStart = c.CharStart
		for j := c.CharStart; j < c.CharEnd; j++ {
			covered[j] = true
		}
	}
	for i, r := range text {
		if !covered[i] && !unicode.IsSpace(r) {
			t.Fatalf("rune %d (%q) is in no chunk", i, r)
		}
	}
}

func TestSplitInvalidOptions(t *testing.T) {
	for _, o := range []Options{{0, 0}, {-1, 0}, {10, 10}, {10, -1}, {10, 11}} {
		if _, err := Split([]Segment{{Text: "x"}}, o); !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("%+v: err = %v", o, err)
		}
	}
}

func TestSplitEmpty(t *testing.T) {
	for _, segs := range [][]Segment{nil, {}, {{Text: ""}}, {{Text: "  \n\n "}, {Text: "\t"}}} {
		if chunks := split(t, segs, 10, 2); len(chunks) != 0 {
			t.Errorf("%+v: got %d chunks", segs, len(chunks))
		}
	}
}

func TestSplitShortTextIsOneChunk(t *testing.T) {
	chunks := split(t, []Segment{{Page: 3, Section: "Intro", Text: "  Short text.  "}}, 100, 10)
	want := []Chunk{{Index: 0, Text: "Short text.", CharStart: 2, CharEnd: 13, PageStart: 3, PageEnd: 3, Section: "Intro"}}
	if !reflect.DeepEqual(chunks, want) {
		t.Fatalf("got %+v", chunks)
	}
}

func TestSplitPrefersParagraphThenSentenceBoundaries(t *testing.T) {
	text := "First paragraph is here.\n\nSecond one. It has two sentences and more words"
	chunks := split(t, []Segment{{Text: text}}, 40, 0)
	if chunks[0].Text != "First paragraph is here." {
		t.Errorf("paragraph boundary not used: %q", chunks[0].Text)
	}
	if chunks[1].Text != "Second one. It has two sentences and" && !strings.HasPrefix(chunks[1].Text, "Second one.") {
		t.Errorf("second chunk: %q", chunks[1].Text)
	}

	text = "One sentence ends here. Another sentence follows on and on"
	chunks = split(t, []Segment{{Text: text}}, 35, 0)
	if chunks[0].Text != "One sentence ends here." {
		t.Errorf("sentence boundary not used: %+v", chunks)
	}

	// No sentence end: cut at a space, never mid-word.
	text = "alpha bravo charlie delta echo foxtrot golf hotel"
	for _, c := range split(t, []Segment{{Text: text}}, 12, 0) {
		for _, w := range strings.Fields(c.Text) {
			if !strings.Contains(text, " "+w+" ") && !strings.HasPrefix(text, w+" ") && !strings.HasSuffix(text, " "+w) {
				t.Errorf("word split: %q", c.Text)
			}
		}
	}
}

func TestSplitOverlap(t *testing.T) {
	words := make([]string, 60)
	for i := range words {
		words[i] = "word" + string(rune('a'+i%26))
	}
	text := strings.Join(words, " ")
	chunks := split(t, []Segment{{Text: text}}, 50, 15)
	if len(chunks) < 3 {
		t.Fatalf("expected several chunks, got %d", len(chunks))
	}
	for i := 1; i < len(chunks); i++ {
		prev, cur := chunks[i-1], chunks[i]
		if cur.CharStart >= prev.CharEnd {
			t.Errorf("chunk %d does not overlap the previous one", i)
		}
		if overlap := prev.CharEnd - cur.CharStart; overlap > 15 {
			t.Errorf("chunk %d overlaps by %d > 15", i, overlap)
		}
		// Overlap starts on a word boundary.
		if first := strings.Fields(cur.Text)[0]; !strings.HasPrefix(first, "word") || len(first) != 5 {
			t.Errorf("chunk %d starts mid-word: %q", i, cur.Text)
		}
	}

	noOverlap := split(t, []Segment{{Text: text}}, 50, 0)
	for i := 1; i < len(noOverlap); i++ {
		if noOverlap[i].CharStart < noOverlap[i-1].CharEnd {
			t.Errorf("overlap 0 still overlaps at chunk %d", i)
		}
	}
}

func TestSplitUnicode(t *testing.T) {
	// CJK text has no spaces: cut exactly at Size code points, never
	// inside a multi-byte sequence.
	cjk := strings.Repeat("\u5149\u5408\u4F5C\u7528\u662F\u690D\u7269\u7684\u8FC7\u7A0B", 10)
	for _, c := range split(t, []Segment{{Text: cjk}}, 17, 4) {
		if !utf8.ValidString(c.Text) {
			t.Fatalf("invalid UTF-8 in %q", c.Text)
		}
	}
	// Ideographic full stop counts as a sentence end.
	text := "\u7B2C\u4E00\u53E5\u8BDD\u3002 \u7B2C\u4E8C\u53E5\u8BDD\u5F88\u957F\u5F88\u957F\u5F88\u957F"
	chunks := split(t, []Segment{{Text: text}}, 9, 0)
	if chunks[0].Text != "\u7B2C\u4E00\u53E5\u8BDD\u3002" {
		t.Errorf("got %q", chunks[0].Text)
	}
	// Emoji and accented text keep offsets in code points.
	split(t, []Segment{{Text: "caf\u00E9 \U0001F600 na\u00EFve r\u00E9sum\u00E9 \U0001F680 " + strings.Repeat("\u00FC", 30)}}, 9, 3)
}

func TestSplitPagesAndSections(t *testing.T) {
	segs := []Segment{
		{Page: 1, Section: "Cells", Text: "Page one text that is long enough."},
		{Page: 2, Section: "Cells", Text: "Page two."},
		{Page: 3, Section: "Genes", Text: "Page three is here and it continues further."},
	}
	chunks := split(t, segs, 60, 10)
	if chunks[0].PageStart != 1 || chunks[0].PageEnd != 2 || chunks[0].Section != "Cells" {
		t.Errorf("first chunk: %+v", chunks[0])
	}
	last := chunks[len(chunks)-1]
	if last.PageEnd != 3 || last.Section == "" {
		t.Errorf("last chunk: %+v", last)
	}

	// Formats without pages report 0.
	for _, c := range split(t, []Segment{{Text: strings.Repeat("words ", 40)}}, 50, 5) {
		if c.PageStart != 0 || c.PageEnd != 0 {
			t.Errorf("unexpected pages: %+v", c)
		}
	}
}

func TestSplitIsDeterministicAndRobust(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	alphabet := []rune("abc de\nf.g h\u00E9\u4E2D \n\n!?\t")
	for iter := 0; iter < 300; iter++ {
		var segs []Segment
		for s := rng.Intn(4); s >= 0; s-- {
			r := make([]rune, rng.Intn(400))
			for i := range r {
				r[i] = alphabet[rng.Intn(len(alphabet))]
			}
			segs = append(segs, Segment{Page: rng.Intn(3), Text: string(r)})
		}
		size := 1 + rng.Intn(80)
		overlap := rng.Intn(size)
		a := split(t, segs, size, overlap)
		b := split(t, segs, size, overlap)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("non-deterministic for size %d overlap %d", size, overlap)
		}
	}
}

func TestSplitDefaultSizesOnLongText(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("The mitochondrion is the powerhouse of the cell. ")
		if i%7 == 0 {
			b.WriteString("\n\n")
		}
	}
	chunks := split(t, []Segment{{Text: b.String()}}, 1000, 150)
	for _, c := range chunks[:len(chunks)-1] {
		if n := utf8.RuneCountInString(c.Text); n < 500 {
			t.Errorf("chunk %d unexpectedly short: %d runes", c.Index, n)
		}
	}
}

func TestSplitStartsChunksAtSegmentBoundaries(t *testing.T) {
	body := strings.Repeat("Cells are the basic units of life. ", 3)
	segs := []Segment{
		{Section: "Cells", Text: "Cells\n\n" + body},
		{Section: "Cells > Organelles", Text: "Organelles\n\nMitochondria produce ATP."},
	}
	chunks := split(t, segs, 150, 40)
	if len(chunks) != 2 {
		t.Fatalf("got %d chunks: %+v", len(chunks), chunks)
	}
	if strings.Contains(chunks[0].Text, "Organelles") {
		t.Errorf("heading trails the previous chunk: %q", chunks[0].Text)
	}
	if !strings.HasPrefix(chunks[1].Text, "Organelles") || chunks[1].Section != "Cells > Organelles" {
		t.Errorf("new section chunk: %+v", chunks[1])
	}

	// Page boundaries within one section still overlap for continuity.
	pages := []Segment{
		{Page: 1, Text: strings.Repeat("alpha beta gamma ", 6)},
		{Page: 2, Text: strings.Repeat("delta epsilon ", 6)},
	}
	chunks = split(t, pages, 120, 30)
	if len(chunks) != 2 || chunks[1].CharStart >= chunks[0].CharEnd || chunks[1].PageStart != 1 || chunks[1].PageEnd != 2 {
		t.Errorf("page boundary: %+v", chunks)
	}
	if chunks[0].PageEnd != 1 {
		t.Errorf("first chunk should end on page 1: %+v", chunks[0])
	}
}
