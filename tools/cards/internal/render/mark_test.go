package render

import (
	"strings"
	"testing"

	"github.com/mad01/thismoon/tools/cards/internal/protocol"
)

// underlined returns the text of s that is drawn underlined, read from its
// Select Graphic Rendition (SGR) sequences, with other escape sequences
// skipped.
func underlined(s string) string {
	var out strings.Builder
	on := false
	for len(s) > 0 {
		if rest, ok := strings.CutPrefix(s, "\x1b]"); ok {
			_, s, _ = strings.Cut(rest, "\x07")
			continue
		}
		if rest, ok := strings.CutPrefix(s, "\x1b["); ok {
			params, after, _ := strings.Cut(rest, "m")
			for _, p := range strings.Split(params, ";") {
				switch p {
				case "4":
					on = true
				case "", "0", "24":
					on = false
				}
			}
			s = after
			continue
		}
		if on {
			out.WriteByte(s[0])
		}
		s = s[1:]
	}
	return out.String()
}

func hit(s protocol.Span) protocol.Span {
	s.Hit = true
	return s
}

func TestMark(t *testing.T) {
	red := span("login", protocol.ColorRed)
	cases := []struct {
		name  string
		lines []protocol.Line
		hits  []int
		want  []protocol.Line
	}{
		{
			"a run in the middle splits the span in three",
			plainLines("a login b"),
			[]int{2, 3, 4},
			[]protocol.Line{{
				span("a ", protocol.ColorDefault),
				hit(span("log", protocol.ColorDefault)),
				span("in b", protocol.ColorDefault),
			}},
		},
		{
			"apart hits each get a span",
			plainLines("login"),
			[]int{0, 2, 4},
			[]protocol.Line{{
				hit(span("l", protocol.ColorDefault)),
				span("o", protocol.ColorDefault),
				hit(span("g", protocol.ColorDefault)),
				span("i", protocol.ColorDefault),
				hit(span("n", protocol.ColorDefault)),
			}},
		},
		{
			"a whole span",
			plainLines("log"),
			[]int{0, 1, 2},
			[]protocol.Line{{hit(span("log", protocol.ColorDefault))}},
		},
		{
			"a run across two spans keeps each span's style",
			[]protocol.Line{{boldSpan("fix ", protocol.ColorDefault), red}},
			[]int{2, 3, 4, 5},
			[]protocol.Line{{
				boldSpan("fi", protocol.ColorDefault),
				hit(boldSpan("x ", protocol.ColorDefault)),
				hit(span("lo", protocol.ColorRed)),
				span("gin", protocol.ColorRed),
			}},
		},
		{
			"the second line starts one past the first, for the space that joins them",
			plainLines("ab", "cd"),
			[]int{1, 3},
			[]protocol.Line{
				{span("a", protocol.ColorDefault), hit(span("b", protocol.ColorDefault))},
				{hit(span("c", protocol.ColorDefault)), span("d", protocol.ColorDefault)},
			},
		},
		{
			"a hit on a rune of several bytes",
			plainLines("Åsa"),
			[]int{0},
			[]protocol.Line{{
				hit(span("Å", protocol.ColorDefault)),
				span("sa", protocol.ColorDefault),
			}},
		},
		{
			"an empty span is dropped",
			[]protocol.Line{{span("", protocol.ColorRed), span("ab", protocol.ColorDefault)}},
			[]int{0},
			[]protocol.Line{{
				hit(span("a", protocol.ColorDefault)),
				span("b", protocol.ColorDefault),
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := cloneLines(tc.lines)
			got := Mark(tc.lines, tc.hits)
			if !equalLines(got, tc.want) {
				t.Errorf("Mark = %+v, want %+v", got, tc.want)
			}
			if !equalLines(tc.lines, before) {
				t.Errorf("Mark changed its input to %+v", tc.lines)
			}
		})
	}
}

func TestMarkWithNoHitsReturnsTheLines(t *testing.T) {
	lines := plainLines("login")
	if got := Mark(lines, nil); !equalLines(got, lines) {
		t.Errorf("Mark = %+v, want %+v", got, lines)
	}
}

func TestLineUnderlinesHits(t *testing.T) {
	var c Cells
	lines := Mark(plainLines("a login b"), []int{2, 3, 4})
	got := c.Line(lines[0], protocol.ColorRed, 80)
	if u := underlined(got); u != "log" {
		t.Errorf("underlined text = %q, want %q in %q", u, "log", got)
	}
}

func TestLineUnderlinesHitsOnBothRowsOfAWrappedLine(t *testing.T) {
	var c Cells
	// "fix" on the first row and "wrap" on the second are hits.
	lines := Mark(plainLines("fix the long wrap here"), []int{0, 1, 2, 13, 14, 15, 16})
	rows := c.WrapLast(lines, 12)
	if len(rows) != 2 {
		t.Fatalf("WrapLast gave %d rows, want 2", len(rows))
	}
	for i, want := range []string{"fix", "wrap"} {
		if u := underlined(c.Line(rows[i], protocol.ColorDefault, 12)); u != want {
			t.Errorf("row %d underlined %q, want %q", i+1, u, want)
		}
	}
}

func TestLineCutKeepsHitsBeforeTheCut(t *testing.T) {
	var c Cells
	lines := Mark(plainLines("login again"), []int{0, 1, 9, 10})
	got := c.Line(lines[0], protocol.ColorDefault, 6)
	if u := underlined(got); u != "lo" {
		t.Errorf("underlined text = %q, want %q in %q", u, "lo", got)
	}
}

const linkOpen, linkClose = "\x1b]8;;https://example.com/a\x07", "\x1b]8;;\x07"

func linked(text, link string) protocol.Span {
	return protocol.Span{Text: text, Color: protocol.ColorDefault, Link: link}
}

func TestLineDrawsALinkAsAHyperlink(t *testing.T) {
	var c Cells
	l := protocol.Line{span("see ", protocol.ColorDefault), linked("docs", "https://example.com/a")}
	got := c.Line(l, protocol.ColorDefault, 80)
	if want := "see " + linkOpen + "docs" + linkClose; got != want {
		t.Errorf("Line = %q, want %q", got, want)
	}
	if w := c.Width(got); w != 8 {
		t.Errorf("Width = %d, want 8: a link takes no cells", w)
	}
}

func TestLineCutClosesALink(t *testing.T) {
	var c Cells
	got := c.Line(protocol.Line{linked("a long link text", "https://example.com/a")},
		protocol.ColorDefault, 7)
	if !strings.HasPrefix(got, linkOpen+"a long") {
		t.Errorf("Line = %q, want the link opened before the text", got)
	}
	if !strings.HasSuffix(got, linkClose) {
		t.Errorf("Line = %q, want the link closed after the cut", got)
	}
	if w := c.Width(got); w != 7 {
		t.Errorf("Width = %d, want 7", w)
	}
}

func TestMarkAndWrapKeepALink(t *testing.T) {
	var c Cells
	const url = "https://example.com/a"
	lines := Mark([]protocol.Line{{linked("fix the long wrap here", url)}}, []int{0})
	for i, row := range c.WrapLast(lines, 12) {
		for _, s := range row {
			if s.Link != url {
				t.Errorf("row %d span %q has link %q, want %q", i+1, s.Text, s.Link, url)
			}
		}
	}
}
