package voice

import (
	"regexp"
	"strings"
)

// Layout counts the markdown structure that ComputeMarkdown leaves out of
// the prose. Headings are ATX headings of level 2 and deeper, since a level
// 1 heading is the title. Rates are per 1000 prose words.
type Layout struct {
	HeadingCount          int     `json:"heading_count"`
	HeadingsPer1000Words  float64 `json:"headings_per_1000_words"`
	QuestionHeadingCount  int     `json:"question_heading_count"`
	ListLineCount         int     `json:"list_line_count"`
	ListLinesPer1000Words float64 `json:"list_lines_per_1000_words"`
	TableRowCount         int     `json:"table_row_count"`
}

var (
	reATXHeading = regexp.MustCompile(`^(#{1,6})(?:[ \t]+(.*))?$`)
	reListItem   = regexp.MustCompile(`^(?:[-*+]|\d+\.)[ \t]`)
)

// ComputeMarkdown profiles the prose of a markdown document and fills
// Profile.Layout. Frontmatter, fenced code, headings, list lines, table
// rows, images and blockquotes are left out before the metrics run, so the
// word count and every rate cover the prose alone.
func ComputeMarkdown(text string) Profile {
	prose, layout := splitMarkdown(text)
	p := Compute(prose)
	layout.HeadingsPer1000Words = per1000(layout.HeadingCount, p.WordCount)
	layout.ListLinesPer1000Words = per1000(layout.ListLineCount, p.WordCount)
	p.Layout = &layout
	return p
}

// splitMarkdown returns the prose of a markdown document and its layout
// counts. Frontmatter and fenced code go first, so a "# " line inside a
// code block is not a heading. Each layout line is then counted and
// blanked, which keeps it a paragraph break in the prose.
func splitMarkdown(text string) (string, Layout) {
	var layout Layout
	lines := strings.Split(stripFencedCode(stripFrontmatter(text)), "\n")
	for i, line := range lines {
		if layout.add(strings.TrimLeft(line, " \t")) {
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n"), layout
}

// add counts one line, trimmed of leading space, and reports whether it is
// a layout line: a heading, list line, table row, image or blockquote.
func (l *Layout) add(trimmed string) bool {
	if m := reATXHeading.FindStringSubmatch(trimmed); m != nil {
		if len(m[1]) > 1 {
			l.HeadingCount++
			if strings.HasSuffix(strings.TrimRight(m[2], " \t#"), "?") {
				l.QuestionHeadingCount++
			}
		}
		return true
	}
	switch {
	case reListItem.MatchString(trimmed):
		l.ListLineCount++
	case strings.HasPrefix(trimmed, "|"):
		l.TableRowCount++
	case strings.HasPrefix(trimmed, "!["), strings.HasPrefix(trimmed, ">"):
	default:
		return false
	}
	return true
}

// stripFrontmatter drops a YAML frontmatter block at the very top: a first
// line of "---" through the next "---" line. Without that closing line the
// text comes back unchanged.
func stripFrontmatter(text string) string {
	lines := strings.Split(text, "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return text
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return strings.Join(lines[i+1:], "\n")
		}
	}
	return text
}

func per1000(count, words int) float64 {
	if words == 0 {
		return 0
	}
	return float64(count) * 1000.0 / float64(words)
}
