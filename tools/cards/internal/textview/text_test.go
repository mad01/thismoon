package textview

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/mad01/thismoon/tools/cards/internal/render"
)

// family is a ZWJ sequence: 6 cells by wcwidth, one 2-cell cluster by
// grapheme width.
const family = "👨‍👩‍👧"

// methods are the two ways the renderer counts cells.
var methods = []render.Cells{{Method: ansi.WcWidth}, {Method: ansi.GraphemeWidth}}

func TestSplit(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"\n", nil},
		{"one", []string{"one"}},
		{"one\n", []string{"one"}},
		{"one\n\ntwo\n", []string{"one", "", "two"}},
		{"one\n\n", []string{"one", ""}},
	} {
		got := split(tc.in)
		if !slices.Equal(got.lines, tc.want) || got.cut {
			t.Errorf("split(%q) = %q, cut %v; want %q, not cut", tc.in, got.lines, got.cut, tc.want)
		}
	}
}

func TestSplitKeepsTheFirstMaxLines(t *testing.T) {
	got := split(numbered(maxLines + 3))
	if len(got.lines) != maxLines || !got.cut {
		t.Fatalf("split kept %d lines, cut %v; want %d, cut", len(got.lines), got.cut, maxLines)
	}
	if last := got.lines[maxLines-1]; last != fmt.Sprintf("line %d", maxLines) {
		t.Errorf("last line = %q, want line %d", last, maxLines)
	}

	exact := split(numbered(maxLines) + "\n")
	if len(exact.lines) != maxLines || exact.cut {
		t.Errorf("split of exactly %d lines kept %d, cut %v; want all, not cut",
			maxLines, len(exact.lines), exact.cut)
	}
}

func TestWrap(t *testing.T) {
	for _, tc := range []struct {
		name  string
		line  string
		width int
		want  []string
	}{
		{"fits", "go test ./...", 20, []string{"go test ./..."}},
		{"empty", "", 10, []string{""}},
		{"at a space", "ok  acme/api 0.4s", 10, []string{"ok", "acme/api", "0.4s"}},
		{"space right after the row", "abcd efgh", 4, []string{"abcd", "efgh"}},
		{"no space", "abcdefghij", 4, []string{"abcd", "efgh", "ij"}},
		{"trailing spaces", "abc   ", 3, []string{"abc"}},
		{"leading spaces kept", "    x y", 5, []string{"    x", "y"}},
		{"only spaces before the break", "     xyz", 5, []string{"     ", "xyz"}},
		{"wide runes", "日本語のテキスト", 5, []string{"日本", "語の", "テキ", "スト"}},
		{"wide rune wider than the row", "日本", 1, []string{"日", "本"}},
		{"no width", "abc def", 0, []string{"abc def"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, c := range methods {
				if got := wrap(c, tc.line, tc.width, nil); !slices.Equal(got, tc.want) {
					t.Errorf("method %d: wrap(%q, %d) = %q, want %q",
						c.Method, tc.line, tc.width, got, tc.want)
				}
			}
		})
	}
}

func TestWrapKeepsAZWJSequenceWholeAndWithinWidth(t *testing.T) {
	line := strings.Repeat("fix "+family+" login ", 5) + strings.Repeat(family, 4)
	for _, c := range methods {
		for width := 6; width <= 40; width++ {
			rows := wrap(c, line, width, nil)
			for i, r := range rows {
				if w := c.Width(r); w > width {
					t.Errorf(
						"method %d width %d: row %d = %q is %d cells",
						c.Method,
						width,
						i,
						r,
						w,
					)
				}
			}
			if got, want := strings.Count(strings.Join(rows, "\n"), family), 9; got != want {
				t.Errorf("method %d width %d: %d whole families in %q, want %d",
					c.Method, width, got, rows, want)
			}
		}
	}
}

func TestClean(t *testing.T) {
	sp := func(n int) string { return strings.Repeat(" ", n) }
	for _, tc := range []struct{ in, want string }{
		{"a\tb", "a" + sp(7) + "b"},
		{"\tx", sp(8) + "x"},
		{"12345678\tx", "12345678" + sp(8) + "x"},
		{"a\t\tb", "a" + sp(15) + "b"},
		{"日本\tx", "日本" + sp(4) + "x"},
		{"\x1b[31mred\x1b[0m", " [31mred [0m"},
		// The escape is a space, one cell before the stop.
		{"\x1b\tx", sp(8) + "x"},
		{"a\rb\u009bc\x7f", "a b c "},
	} {
		if got := clean(render.Cells{}, tc.in); got != tc.want {
			t.Errorf("clean(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClampTop(t *testing.T) {
	for _, tc := range []struct{ top, rows, page, want int }{
		{-1, 10, 4, 0},
		{3, 10, 4, 3},
		{7, 10, 4, 6},
		{5, 3, 4, 0},
		{0, 0, 1, 0},
	} {
		if got := clampTop(tc.top, tc.rows, tc.page); got != tc.want {
			t.Errorf("clampTop(%d, %d, %d) = %d, want %d", tc.top, tc.rows, tc.page, got, tc.want)
		}
	}
}

// numbered returns n lines, "line 1" up, joined with newlines.
func numbered(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	return strings.Join(lines, "\n")
}
