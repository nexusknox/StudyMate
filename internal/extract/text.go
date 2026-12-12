package extract

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"
)

// extractText handles plain text. Form feeds, which some tools write
// between pages, are treated as page breaks; otherwise the file is a single
// block without page numbers.
func extractText(ctx context.Context, data []byte, _ Limits) ([]Block, int, bool, error) {
	if !utf8.Valid(data) {
		return nil, 0, false, ErrMalformed
	}
	s := string(data)
	if !strings.Contains(s, "\f") {
		return []Block{{Text: s}}, 0, false, nil
	}
	pages := strings.Split(s, "\f")
	// A trailing form feed does not start another page.
	if len(pages) > 1 && strings.TrimSpace(pages[len(pages)-1]) == "" {
		pages = pages[:len(pages)-1]
	}
	blocks := make([]Block, 0, len(pages))
	for i, p := range pages {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, 0, false, err
			}
		}
		blocks = append(blocks, Block{Page: i + 1, Text: p})
	}
	return blocks, len(pages), false, nil
}

var (
	atxHeadingRe   = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	setextH1Re     = regexp.MustCompile(`^ {0,3}=+[ \t]*$`)
	setextH2Re     = regexp.MustCompile(`^ {0,3}-+[ \t]*$`)
	fenceRe        = regexp.MustCompile("^ {0,3}(```+|~~~+)")
	frontMatterEnd = regexp.MustCompile(`^(---|\.\.\.)[ \t]*$`)
)

// extractMarkdown keeps the Markdown source as text (it reads well and
// models understand it) but starts a new block at every heading, so chunks
// know which section they come from. Headings inside fenced code blocks are
// ignored, and YAML front matter is skipped.
func extractMarkdown(ctx context.Context, data []byte, _ Limits) ([]Block, int, bool, error) {
	if !utf8.Valid(data) {
		return nil, 0, false, ErrMalformed
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	lines = skipFrontMatter(lines)

	var (
		blocks  []Block
		path    headingPath
		current []string
		fence   string
	)
	flush := func() {
		if text := strings.Join(current, "\n"); strings.TrimSpace(text) != "" {
			blocks = append(blocks, Block{Section: path.String(), Text: text})
		}
		current = current[:0]
	}
	heading := func(level int, title string) {
		flush()
		path.set(level, title)
		current = append(current, title)
	}

	for i, line := range lines {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, 0, false, err
			}
		}
		if m := fenceRe.FindStringSubmatch(line); m != nil {
			marker := m[1][:1]
			switch {
			case fence == "":
				fence = marker
			case fence == marker:
				fence = ""
			}
			current = append(current, line)
			continue
		}
		if fence != "" {
			current = append(current, line)
			continue
		}
		if m := atxHeadingRe.FindStringSubmatch(line); m != nil {
			heading(len(m[1]), m[2])
			continue
		}
		// Setext heading: a paragraph line underlined with === or ---.
		if n := len(current); n > 0 && strings.TrimSpace(current[n-1]) != "" && !isListItem(current[n-1]) {
			level := 0
			if setextH1Re.MatchString(line) {
				level = 1
			} else if setextH2Re.MatchString(line) {
				level = 2
			}
			if level > 0 {
				title := strings.TrimSpace(current[n-1])
				current = current[:n-1]
				heading(level, title)
				continue
			}
		}
		current = append(current, line)
	}
	flush()
	return blocks, 0, false, nil
}

// skipFrontMatter drops a leading YAML front matter block.
func skipFrontMatter(lines []string) []string {
	if len(lines) == 0 || strings.TrimSpace(strings.TrimPrefix(lines[0], "\uFEFF")) != "---" {
		return lines
	}
	for i := 1; i < len(lines) && i < 200; i++ {
		if frontMatterEnd.MatchString(lines[i]) {
			return lines[i+1:]
		}
	}
	return lines
}

func isListItem(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "+ ")
}
