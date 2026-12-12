package extract

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"whitespace only", " \t\r\n \u00A0\n", ""},
		{"crlf and trailing spaces", "line one  \r\nline two\t\r\n", "line one\nline two"},
		{"collapses spaces and tabs", "a  \t b\u00A0\u00A0c\u2003d", "a b c d"},
		{"collapses blank lines", "para one\n\n\n\n  \npara two", "para one\n\npara two"},
		{"trims line edges", "   indented\n\t tabbed  ", "indented\ntabbed"},
		{"drops controls and NUL", "a\x00b\x07c\u0085d", "abcd"},
		{"drops zero-width and soft hyphen", "\uFEFFzero\u200Bwidth hy\u00ADphen", "zerowidth hyphen"},
		{"expands ligatures", "\uFB01nal e\uFB00ort \uFB02ow", "final effort flow"},
		{"composes to NFC", "cafe\u0301", "caf\u00E9"},
		{"keeps superscripts", "x\u00B2 + y\u00B2", "x\u00B2 + y\u00B2"},
		{"unicode separators", "a\u2028b\u2029c", "a\nb\nc"},
		{"invalid utf-8", "ok\xff\xfeok", "okok"},
		{"keeps non-latin text", "\u5149\u5408\u4F5C\u7528  \u0444\u043E\u0442\u043E\u0441\u0438\u043D\u0442\u0435\u0437", "\u5149\u5408\u4F5C\u7528 \u0444\u043E\u0442\u043E\u0441\u0438\u043D\u0442\u0435\u0437"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Normalize(c.in); got != c.want {
				t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestNormalizeIsIdempotent(t *testing.T) {
	in := "  Title \r\n\r\n\r\nBody\u00A0text\twith  \uFB01x\n\n\n"
	once := Normalize(in)
	if twice := Normalize(once); twice != once {
		t.Errorf("not idempotent: %q then %q", once, twice)
	}
}

func extractString(t *testing.T, fileType, data string, lim Limits) *Result {
	t.Helper()
	res, err := Extract(context.Background(), fileType, []byte(data), lim)
	if err != nil {
		t.Fatalf("Extract(%s): %v", fileType, err)
	}
	return res
}

func TestExtractText(t *testing.T) {
	res := extractString(t, "txt", "\uFEFFPhotosynthesis  notes\r\n\r\n\r\nLight reactions.\n", Limits{})
	want := []Block{{Text: "Photosynthesis notes\n\nLight reactions."}}
	if !reflect.DeepEqual(res.Blocks, want) || res.PageCount != 0 || res.Truncated {
		t.Fatalf("got %+v", res)
	}
	if res.Chars != utf8.RuneCountInString(want[0].Text) {
		t.Errorf("Chars = %d", res.Chars)
	}
}

func TestExtractTextFormFeedPages(t *testing.T) {
	res := extractString(t, "txt", "page one\fpage two\f\fpage four\f", Limits{})
	want := []Block{{Page: 1, Text: "page one"}, {Page: 2, Text: "page two"}, {Page: 4, Text: "page four"}}
	if !reflect.DeepEqual(res.Blocks, want) || res.PageCount != 4 {
		t.Fatalf("got %+v (pages %d)", res.Blocks, res.PageCount)
	}
}

func TestExtractEmptyAndInvalid(t *testing.T) {
	ctx := context.Background()
	for _, ft := range []string{"txt", "md"} {
		if _, err := Extract(ctx, ft, []byte(" \n\t\n"), Limits{}); !errors.Is(err, ErrNoText) {
			t.Errorf("%s blank: err = %v, want ErrNoText", ft, err)
		}
		if _, err := Extract(ctx, ft, []byte("ok\xffbad"), Limits{}); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s invalid UTF-8: err = %v, want ErrMalformed", ft, err)
		}
	}
	if _, err := Extract(ctx, "exe", []byte("MZ"), Limits{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("unsupported type: %v", err)
	}
}

func TestExtractHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Extract(ctx, "txt", []byte("text"), Limits{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestExtractTruncatesAtMaxChars(t *testing.T) {
	res := extractString(t, "txt", "alpha\fbravo charlie\fdelta", Limits{MaxChars: 9})
	want := []Block{{Page: 1, Text: "alpha"}, {Page: 2, Text: "brav"}}
	if !reflect.DeepEqual(res.Blocks, want) || !res.Truncated || res.Chars != 9 {
		t.Fatalf("got %+v truncated=%v chars=%d", res.Blocks, res.Truncated, res.Chars)
	}

	// Multi-byte text is cut on rune boundaries.
	res = extractString(t, "txt", strings.Repeat("\u00E9", 20), Limits{MaxChars: 7})
	if res.Blocks[0].Text != strings.Repeat("\u00E9", 7) || !utf8.ValidString(res.Blocks[0].Text) {
		t.Errorf("multi-byte truncation: %q", res.Blocks[0].Text)
	}
}

func TestExtractMarkdownSections(t *testing.T) {
	src := strings.Join([]string{
		"---",
		"title: ignored front matter",
		"---",
		"Intro paragraph.",
		"",
		"# Cells",
		"Cells are the unit of life.",
		"",
		"## Mitochondria ##",
		"Powerhouse.",
		"",
		"```python",
		"# not a heading",
		"print('hi')",
		"```",
		"",
		"Membranes",
		"---------",
		"Lipid bilayer.",
		"",
		"# Genetics",
		"DNA.",
	}, "\n")
	res := extractString(t, "md", src, Limits{})
	want := []Block{
		{Section: "", Text: "Intro paragraph."},
		{Section: "Cells", Text: "Cells\nCells are the unit of life."},
		{Section: "Cells > Mitochondria", Text: "Mitochondria\nPowerhouse.\n\n```python\n# not a heading\nprint('hi')\n```"},
		{Section: "Cells > Membranes", Text: "Membranes\nLipid bilayer."},
		{Section: "Genetics", Text: "Genetics\nDNA."},
	}
	if !reflect.DeepEqual(res.Blocks, want) {
		t.Fatalf("blocks:\n got %#v\nwant %#v", res.Blocks, want)
	}
}

func TestExtractMarkdownLongSectionIsShortened(t *testing.T) {
	res := extractString(t, "md", "# "+strings.Repeat("word ", 200)+"\nbody", Limits{})
	if n := utf8.RuneCountInString(res.Blocks[0].Section); n > maxSectionRunes {
		t.Errorf("section has %d runes", n)
	}
}

func TestHeadingPath(t *testing.T) {
	var h headingPath
	h.set(1, "A")
	h.set(3, "C")
	if h.String() != "A > C" {
		t.Errorf("got %q", h.String())
	}
	h.set(2, "B")
	if h.String() != "A > B" {
		t.Errorf("deeper levels not cleared: %q", h.String())
	}
	h.set(9, "deep")
	if h.String() != "A > B > deep" {
		t.Errorf("level clamp: %q", h.String())
	}
}
