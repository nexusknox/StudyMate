package extract

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// pdfPage is the content stream of one test page.
type pdfPage struct {
	content    string
	compressed bool
}

// buildPDF writes a minimal valid PDF with one Courier font. When widths is
// false the font has no /Widths array.
func buildPDF(t *testing.T, pages []pdfPage, widths bool) []byte {
	t.Helper()
	var objs []string
	font := "<< /Type /Font /Subtype /Type1 /BaseFont /Courier"
	if widths {
		font += " /FirstChar 32 /LastChar 126 /Widths [" + strings.TrimSpace(strings.Repeat("600 ", 95)) + "]"
	}
	font += " >>"

	n := len(pages)
	kids := make([]string, n)
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	objs = append(objs,
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n),
		font,
	)
	for i, p := range pages {
		objs = append(objs, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] "+
			"/Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+2*i))
		body, filter := []byte(p.content), ""
		if p.compressed {
			var z bytes.Buffer
			zw, _ := zlib.NewWriterLevel(&z, zlib.BestCompression)
			zw.Write(body)
			zw.Close()
			body, filter = z.Bytes(), " /Filter /FlateDecode"
		}
		objs = append(objs, fmt.Sprintf("<< /Length %d%s >>\nstream\n%s\nendstream", len(body), filter, body))
	}

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return buf.Bytes()
}

// textPage renders lines of text, one per Td move of the given leading.
func textPage(lines ...string) pdfPage {
	var b strings.Builder
	b.WriteString("BT /F1 12 Tf 72 720 Td\n")
	for i, l := range lines {
		if i > 0 {
			b.WriteString("0 -14 Td\n")
		}
		fmt.Fprintf(&b, "(%s) Tj\n", l)
	}
	b.WriteString("ET")
	return pdfPage{content: b.String()}
}

func TestExtractPDFPages(t *testing.T) {
	pages := []pdfPage{
		textPage("Chapter 1: Cells", "Cells are the basic unit of life."),
		// Words separated only by TJ positioning, then a paragraph gap.
		{content: "BT /F1 12 Tf 72 720 Td [(Kerned)-600(words)-600(here)] TJ 0 -40 Td (New paragraph.) Tj ET"},
		{content: "q Q"}, // a page without text
		textPage("Last page (compressed)"),
	}
	pages[3].compressed = true
	data := buildPDF(t, pages, true)

	res, err := Extract(context.Background(), "pdf", data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	want := []Block{
		{Page: 1, Text: "Chapter 1: Cells\nCells are the basic unit of life."},
		{Page: 2, Text: "Kerned words here\n\nNew paragraph."},
		{Page: 4, Text: "Last page (compressed)"},
	}
	if !reflect.DeepEqual(res.Blocks, want) {
		t.Fatalf("blocks:\n got %#v\nwant %#v", res.Blocks, want)
	}
	if res.PageCount != 4 || res.Truncated {
		t.Errorf("PageCount=%d Truncated=%v", res.PageCount, res.Truncated)
	}
}

func TestExtractPDFWithoutWidthsFallsBack(t *testing.T) {
	data := buildPDF(t, []pdfPage{textPage("Plain text fallback")}, false)
	res, err := Extract(context.Background(), "pdf", data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Blocks) != 1 || res.Blocks[0].Text != "Plain text fallback" {
		t.Fatalf("got %+v", res.Blocks)
	}
}

func TestExtractPDFMaxPages(t *testing.T) {
	data := buildPDF(t, []pdfPage{textPage("one"), textPage("two"), textPage("three")}, true)
	res, err := Extract(context.Background(), "pdf", data, Limits{MaxPages: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Blocks) != 2 || res.Blocks[1].Text != "two" || !res.Truncated || res.PageCount != 3 {
		t.Fatalf("got %+v truncated=%v pages=%d", res.Blocks, res.Truncated, res.PageCount)
	}
}

func TestExtractPDFVersionTwoHeader(t *testing.T) {
	data := buildPDF(t, []pdfPage{textPage("Modern PDF")}, true)
	copy(data, "%PDF-2.0\n")
	res, err := Extract(context.Background(), "pdf", data, Limits{})
	if err != nil || res.Blocks[0].Text != "Modern PDF" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestExtractPDFErrors(t *testing.T) {
	ctx := context.Background()
	scanned := buildPDF(t, []pdfPage{{content: "q 1 0 0 1 0 0 cm Q"}}, true)
	broken := buildPDF(t, []pdfPage{textPage("x")}, true)
	broken = bytes.Replace(broken, []byte("startxref\n"), []byte("startxref\n999999"), 1)
	cases := map[string]struct {
		data []byte
		want error
	}{
		"garbage":         {[]byte("%PDF-1.4\nnot really a pdf\n%%EOF\n"), ErrMalformed},
		"truncated":       {[]byte("%PDF-1.4\n1 0 obj\n"), ErrMalformed},
		"bad xref offset": {broken, ErrMalformed},
		"no text layer":   {scanned, ErrNoText},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Extract(ctx, "pdf", c.data, Limits{}); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestExtractPDFRejectsFlateBomb(t *testing.T) {
	bomb := pdfPage{content: "BT /F1 12 Tf 72 720 Td (x) Tj ET\n" + strings.Repeat(" ", maxPageContentBytes+1024), compressed: true}
	data := buildPDF(t, []pdfPage{bomb}, true)
	if len(data) > 1<<20 {
		t.Fatalf("bomb fixture unexpectedly large: %d bytes", len(data))
	}
	if _, err := Extract(context.Background(), "pdf", data, Limits{}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
}

func TestExtractPDFHonoursCancellation(t *testing.T) {
	data := buildPDF(t, []pdfPage{textPage("a"), textPage("b")}, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Extract(ctx, "pdf", data, Limits{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestFixPDFHeader(t *testing.T) {
	for in, want := range map[string]string{
		"%PDF-1.4\nrest":    "%PDF-1.4\nrest",
		"%PDF-2.0\nrest":    "%PDF-1.7\nrest",
		"%PDF-1.4 %abc\n":   "%PDF-1.7\n%abc\n",
		"%PDF-1.4x":         "%PDF-1.4x",
		"not a pdf at all!": "not a pdf at all!",
	} {
		if got := string(fixPDFHeader([]byte(in))); got != want {
			t.Errorf("fixPDFHeader(%q) = %q, want %q", in, got, want)
		}
	}
}
