package extract

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// DOCX files are ZIP archives of XML parts. Only the main document part
// (and the style definitions, to recognise headings) is read. The archive
// is never extracted to disk, and every part is decompressed through a
// counting reader, so a "zip bomb" fails with ErrTooLarge instead of
// exhausting memory.

const (
	docxMainPart   = "word/document.xml"
	docxStylesPart = "word/styles.xml"
	// maxDOCXEntries bounds the central directory we accept.
	maxDOCXEntries = 10000
	// maxStylesBytes bounds the decompressed style definitions.
	maxStylesBytes = 16 << 20
)

// Namespaces of WordprocessingML (transitional and strict) and of markup
// compatibility, whose mc:Fallback branches duplicate mc:Choice content.
const (
	nsWordTransitional = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsWordStrict       = "http://purl.oclc.org/ooxml/wordprocessingml/main"
	nsMarkupCompat     = "http://schemas.openxmlformats.org/markup-compatibility/2006"
)

func isWord(n xml.Name, local string) bool {
	return n.Local == local && (n.Space == nsWordTransitional || n.Space == nsWordStrict)
}

func wordAttr(e xml.StartElement, local string) string {
	for _, a := range e.Attr {
		if a.Name.Local == local && (a.Name.Space == nsWordTransitional || a.Name.Space == nsWordStrict || a.Name.Space == "") {
			return a.Value
		}
	}
	return ""
}

func extractDOCX(ctx context.Context, data []byte, lim Limits) ([]Block, int, bool, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, 0, false, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if len(zr.File) > maxDOCXEntries {
		return nil, 0, false, fmt.Errorf("%w: %d archive entries", ErrTooLarge, len(zr.File))
	}
	var main, styles *zip.File
	for _, f := range zr.File {
		switch f.Name {
		case docxMainPart:
			main = f
		case docxStylesPart:
			styles = f
		}
	}
	if main == nil {
		return nil, 0, false, fmt.Errorf("%w: no %s", ErrMalformed, docxMainPart)
	}

	headingLevels := map[string]int{}
	if styles != nil {
		// Styles only improve section detection; a broken styles part is
		// not fatal, but a bomb in it still is.
		headingLevels, err = readDOCXStyles(styles)
		if errors.Is(err, ErrTooLarge) {
			return nil, 0, false, err
		}
		if err != nil {
			headingLevels = map[string]int{}
		}
	}

	rc, err := openZipPart(main, lim.MaxXMLBytes)
	if err != nil {
		return nil, 0, false, err
	}
	defer rc.Close()

	p := docxParser{ctx: ctx, headingLevels: headingLevels}
	if lim.MaxChars > 0 {
		// Text beyond the limit is dropped by Extract anyway; stop
		// collecting well past it to bound memory. Four bytes per rune
		// covers any UTF-8 text plus whitespace that normalization removes.
		p.maxBytes = 4*lim.MaxChars + 4096
	}
	if err := p.parse(rc); err != nil {
		return nil, 0, false, err
	}
	return p.blocks, 0, p.truncated, nil
}

// openZipPart opens an archive member, refusing it when its declared size
// exceeds max and failing reads once more than max bytes come out.
func openZipPart(f *zip.File, max int64) (io.ReadCloser, error) {
	if f.UncompressedSize64 > uint64(max) {
		return nil, fmt.Errorf("%w: %s expands to %d bytes", ErrTooLarge, f.Name, f.UncompressedSize64)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	return &cappedReader{rc: rc, remaining: max, name: f.Name}, nil
}

// cappedReader returns ErrTooLarge once more than the allowed number of
// bytes has been read, whatever the archive header claimed.
type cappedReader struct {
	rc        io.ReadCloser
	remaining int64
	name      string
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.remaining < 0 {
		return 0, fmt.Errorf("%w: %s is larger than declared", ErrTooLarge, c.name)
	}
	if int64(len(p)) > c.remaining+1 {
		p = p[:c.remaining+1]
	}
	n, err := c.rc.Read(p)
	c.remaining -= int64(n)
	if c.remaining < 0 {
		return n, fmt.Errorf("%w: %s is larger than declared", ErrTooLarge, c.name)
	}
	return n, err
}

func (c *cappedReader) Close() error { return c.rc.Close() }

var headingNameRe = regexp.MustCompile(`(?i)^heading\s*([1-9])$`)
var headingIDRe = regexp.MustCompile(`^[Hh]eading([1-9])$`)

// readDOCXStyles maps paragraph style IDs to heading levels. Built-in
// styles keep their English names ("heading 1") even in localized Word,
// whose style IDs differ; an explicit outline level also counts.
func readDOCXStyles(f *zip.File) (map[string]int, error) {
	rc, err := openZipPart(f, maxStylesBytes)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	levels := map[string]int{}
	dec := xml.NewDecoder(rc)
	var id string
	level := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return levels, nil
		}
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: styles: %v", ErrMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case isWord(t.Name, "style"):
				id, level = wordAttr(t, "styleId"), 0
			case isWord(t.Name, "name") && id != "":
				name := wordAttr(t, "val")
				if m := headingNameRe.FindStringSubmatch(name); m != nil {
					level, _ = strconv.Atoi(m[1])
				} else if strings.EqualFold(name, "title") {
					level = 1
				}
			case isWord(t.Name, "outlineLvl") && id != "" && level == 0:
				if n, err := strconv.Atoi(wordAttr(t, "val")); err == nil && n >= 0 && n < 9 {
					level = n + 1
				}
			}
		case xml.EndElement:
			if isWord(t.Name, "style") {
				if id != "" && level > 0 {
					levels[id] = level
				}
				id, level = "", 0
			}
		}
	}
}

// docxParser walks document.xml and collects paragraphs into blocks, one
// block per heading section. Table rows become single lines with cells
// separated by " | ".
type docxParser struct {
	ctx           context.Context
	headingLevels map[string]int
	maxBytes      int

	blocks    []Block
	path      headingPath
	current   strings.Builder
	collected int
	truncated bool

	paras     []*docxPara // open paragraphs (text boxes nest them)
	inText    int         // depth inside w:t
	fallback  int         // depth inside mc:Fallback
	cells     []string    // finished cells of the current table row
	tableRows int         // depth of open w:tr elements
}

type docxPara struct {
	text  strings.Builder
	style string
	level int // explicit outline level + 1, or 0
}

func (p *docxParser) parse(r io.Reader) error {
	dec := xml.NewDecoder(r)
	for n := 0; ; n++ {
		if n%4096 == 0 {
			if err := p.ctx.Err(); err != nil {
				return err
			}
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return err
			}
			return fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			p.start(t)
		case xml.EndElement:
			p.end(t)
		case xml.CharData:
			if p.inText > 0 && p.fallback == 0 && len(p.paras) > 0 {
				p.paras[len(p.paras)-1].text.Write(t)
			}
		}
		if p.truncated {
			break
		}
	}
	p.flush()
	return nil
}

func (p *docxParser) para() *docxPara {
	if len(p.paras) == 0 {
		return nil
	}
	return p.paras[len(p.paras)-1]
}

func (p *docxParser) start(e xml.StartElement) {
	if e.Name.Space == nsMarkupCompat && e.Name.Local == "Fallback" {
		p.fallback++
		return
	}
	if p.fallback > 0 {
		return
	}
	switch {
	case isWord(e.Name, "p"):
		p.paras = append(p.paras, &docxPara{})
	case isWord(e.Name, "t"):
		p.inText++
	case isWord(e.Name, "tab"):
		if para := p.para(); para != nil && p.inText == 0 {
			para.text.WriteByte('\t')
		}
	case isWord(e.Name, "br"), isWord(e.Name, "cr"):
		if para := p.para(); para != nil {
			para.text.WriteByte('\n')
		}
	case isWord(e.Name, "pStyle"):
		if para := p.para(); para != nil {
			para.style = wordAttr(e, "val")
		}
	case isWord(e.Name, "outlineLvl"):
		if para := p.para(); para != nil {
			if n, err := strconv.Atoi(wordAttr(e, "val")); err == nil && n >= 0 && n < 9 {
				para.level = n + 1
			}
		}
	case isWord(e.Name, "tr"):
		p.tableRows++
		p.cells = p.cells[:0]
	}
}

func (p *docxParser) end(e xml.EndElement) {
	if e.Name.Space == nsMarkupCompat && e.Name.Local == "Fallback" {
		p.fallback--
		return
	}
	if p.fallback > 0 {
		return
	}
	switch {
	case isWord(e.Name, "t"):
		if p.inText > 0 {
			p.inText--
		}
	case isWord(e.Name, "p"):
		if len(p.paras) == 0 {
			return
		}
		para := p.paras[len(p.paras)-1]
		p.paras = p.paras[:len(p.paras)-1]
		p.finishParagraph(para)
	case isWord(e.Name, "tr"):
		if p.tableRows > 0 {
			p.tableRows--
		}
		row := strings.Join(p.cells, " | ")
		p.cells = p.cells[:0]
		if strings.TrimSpace(row) != "" {
			p.write("\n" + row)
		}
	}
}

func (p *docxParser) finishParagraph(para *docxPara) {
	text := strings.TrimSpace(para.text.String())
	if p.tableRows > 0 && len(p.paras) == 0 {
		// A paragraph in a table cell: collect it into the row.
		if text != "" {
			p.cells = append(p.cells, strings.Join(strings.Fields(text), " "))
		}
		return
	}
	if text == "" {
		return
	}
	level := para.level
	if l, ok := p.headingLevels[para.style]; ok {
		level = l
	} else if m := headingIDRe.FindStringSubmatch(para.style); m != nil && level == 0 {
		level, _ = strconv.Atoi(m[1])
	}
	if level > 0 {
		p.flush()
		p.path.set(level, strings.Join(strings.Fields(text), " "))
	}
	p.write("\n\n" + text)
}

func (p *docxParser) write(s string) {
	if p.maxBytes > 0 && p.collected+len(s) > p.maxBytes {
		p.truncated = true
		return
	}
	p.collected += len(s)
	p.current.WriteString(s)
}

func (p *docxParser) flush() {
	if text := p.current.String(); strings.TrimSpace(text) != "" {
		p.blocks = append(p.blocks, Block{Section: p.path.String(), Text: text})
	}
	p.current.Reset()
}
