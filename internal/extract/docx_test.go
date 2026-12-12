package extract

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" ` +
	`xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006"`

// buildDOCX zips the given parts into a DOCX archive.
func buildDOCX(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := []string{"[Content_Types].xml"}
	for name := range parts {
		names = append(names, name)
	}
	for _, name := range names {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		content, ok := parts[name]
		if !ok {
			content = `<?xml version="1.0"?><Types/>`
		}
		w.Write([]byte(content))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func documentXML(body string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:document ` + wNS + `><w:body>` +
		body + `</w:body></w:document>`
}

func para(style, text string) string {
	ppr := ""
	if style != "" {
		ppr = `<w:pPr><w:pStyle w:val="` + style + `"/></w:pPr>`
	}
	return `<w:p>` + ppr + `<w:r><w:t xml:space="preserve">` + text + `</w:t></w:r></w:p>`
}

const stylesXML = `<?xml version="1.0"?><w:styles ` + wNS + `>` +
	`<w:style w:type="paragraph" w:styleId="berschrift1"><w:name w:val="heading 1"/></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Custom2"><w:name w:val="My Heading"/><w:pPr><w:outlineLvl w:val="1"/></w:pPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Normal"><w:name w:val="Normal"/></w:style>` +
	`</w:styles>`

func TestExtractDOCX(t *testing.T) {
	body := para("", "Course overview &amp; goals") +
		para("berschrift1", "Cell Biology") +
		`<w:p><w:r><w:t>Cells</w:t></w:r><w:r><w:tab/><w:t xml:space="preserve"> are </w:t></w:r>` +
		`<w:r><w:t>small.</w:t><w:br/><w:t>New line.</w:t></w:r></w:p>` +
		`<w:p><w:r><w:delText>deleted text</w:delText><w:instrText>PAGE</w:instrText></w:r></w:p>` +
		para("Custom2", "Organelles") +
		`<w:tbl><w:tr><w:tc>` + para("", "Mitochondria") + `</w:tc><w:tc>` + para("", "Energy") + `</w:tc></w:tr>` +
		`<w:tr><w:tc>` + para("", "Ribosome") + `</w:tc><w:tc>` + para("", "Protein") + `</w:tc></w:tr></w:tbl>` +
		`<w:p><w:r><mc:AlternateContent><mc:Choice Requires="wps"><w:txbxContent>` + para("", "Text box") +
		`</w:txbxContent></mc:Choice><mc:Fallback><w:txbxContent>` + para("", "Text box") +
		`</w:txbxContent></mc:Fallback></mc:AlternateContent></w:r></w:p>` +
		para("Heading1", "Genetics") +
		para("", "DNA \u00E9t\u00E9")
	data := buildDOCX(t, map[string]string{"word/document.xml": documentXML(body), "word/styles.xml": stylesXML})

	res, err := Extract(context.Background(), "docx", data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	want := []Block{
		{Section: "", Text: "Course overview & goals"},
		{Section: "Cell Biology", Text: "Cell Biology\n\nCells are small.\nNew line."},
		{Section: "Cell Biology > Organelles", Text: "Organelles\nMitochondria | Energy\nRibosome | Protein\n\nText box"},
		{Section: "Genetics", Text: "Genetics\n\nDNA \u00E9t\u00E9"},
	}
	if !reflect.DeepEqual(res.Blocks, want) {
		t.Fatalf("blocks:\n got %#v\nwant %#v", res.Blocks, want)
	}
	if res.PageCount != 0 {
		t.Errorf("PageCount = %d", res.PageCount)
	}
}

func TestExtractDOCXWithoutStylesUsesStyleIDs(t *testing.T) {
	data := buildDOCX(t, map[string]string{"word/document.xml": documentXML(para("Heading2", "Intro") + para("", "Body"))})
	res, err := Extract(context.Background(), "docx", data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Blocks) != 1 || res.Blocks[0].Section != "Intro" {
		t.Fatalf("got %+v", res.Blocks)
	}
}

func TestExtractDOCXErrors(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		data []byte
		want error
	}{
		"not a zip":     {[]byte("PK\x03\x04 nope"), ErrMalformed},
		"missing part":  {buildDOCX(t, map[string]string{"word/other.xml": "<x/>"}), ErrMalformed},
		"broken xml":    {buildDOCX(t, map[string]string{"word/document.xml": "<w:document><w:body>"}), ErrMalformed},
		"no text":       {buildDOCX(t, map[string]string{"word/document.xml": documentXML(para("", "  "))}), ErrNoText},
		"entity attack": {buildDOCX(t, map[string]string{"word/document.xml": `<!DOCTYPE x [<!ENTITY a "aaaa">]><w:document ` + wNS + `><w:body><w:p><w:r><w:t>&a;&a;</w:t></w:r></w:p></w:body></w:document>`}), ErrMalformed},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Extract(ctx, "docx", c.data, Limits{}); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestExtractDOCXRejectsZipBombs(t *testing.T) {
	ctx := context.Background()
	big := documentXML(para("", strings.Repeat("a", 64<<10)))

	// Honest header: the declared size is over the limit.
	data := buildDOCX(t, map[string]string{"word/document.xml": big})
	if _, err := Extract(ctx, "docx", data, Limits{MaxXMLBytes: 16 << 10}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("declared size over limit: err = %v", err)
	}

	// Lying header: claims to be tiny but inflates far beyond the limit.
	// archive/zip stops at the declared size, and cappedReader would stop
	// at the limit; either way extraction fails without inflating it all.
	var compressed bytes.Buffer
	fw, _ := flate.NewWriter(&compressed, flate.BestCompression)
	fw.Write([]byte(big))
	fw.Close()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateRaw(&zip.FileHeader{
		Name: "word/document.xml", Method: zip.Deflate,
		CompressedSize64: uint64(compressed.Len()), UncompressedSize64: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Write(compressed.Bytes())
	zw.Close()
	if _, err := Extract(ctx, "docx", buf.Bytes(), Limits{MaxXMLBytes: 16 << 10}); !errors.Is(err, ErrTooLarge) && !errors.Is(err, ErrMalformed) {
		t.Errorf("lying header: err = %v", err)
	}
}

func TestCappedReader(t *testing.T) {
	r := &cappedReader{rc: io.NopCloser(strings.NewReader(strings.Repeat("x", 100))), remaining: 10, name: "part"}
	n, err := io.Copy(io.Discard, r)
	if !errors.Is(err, ErrTooLarge) || n > 11 {
		t.Errorf("read %d bytes, err %v", n, err)
	}
	ok := &cappedReader{rc: io.NopCloser(strings.NewReader("12345")), remaining: 5, name: "part"}
	if b, err := io.ReadAll(ok); err != nil || string(b) != "12345" {
		t.Errorf("exact size: %q %v", b, err)
	}
}

func TestExtractDOCXStopsCollectingPastMaxChars(t *testing.T) {
	var body strings.Builder
	for i := 0; i < 500; i++ {
		body.WriteString(para("", "Paragraph with some words in it."))
	}
	data := buildDOCX(t, map[string]string{"word/document.xml": documentXML(body.String())})
	res, err := Extract(context.Background(), "docx", data, Limits{MaxChars: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.Chars > 100 {
		t.Errorf("truncated=%v chars=%d", res.Truncated, res.Chars)
	}
}
