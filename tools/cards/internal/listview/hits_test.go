package listview

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/render"
)

// underlined returns the text each drawn row shows underlined, joined per
// row and read from its Select Graphic Rendition (SGR) sequences, rows with
// none left out.
func underlined(m *Model) []string {
	var out []string
	for _, row := range strings.Split(m.View().Content, "\n") {
		var b strings.Builder
		on := false
		for len(row) > 0 {
			rest, ok := strings.CutPrefix(row, "\x1b[")
			if !ok {
				if on {
					b.WriteByte(row[0])
				}
				row = row[1:]
				continue
			}
			var params string
			params, row, _ = strings.Cut(rest, "m")
			for _, p := range strings.Split(params, ";") {
				switch p {
				case "4":
					on = true
				case "", "0", "24":
					on = false
				}
			}
		}
		if b.Len() > 0 {
			out = append(out, b.String())
		}
	}
	return out
}

func TestFilterUnderlinesTheMatchedLetters(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		query string
		want  []string
	}{
		{"no filter", []string{cardLine("a", "fix login")}, "", nil},
		{"a run", []string{cardLine("a", "fix login")}, "log", []string{"log"}},
		{"scattered letters", []string{cardLine("a", "login")}, "lgn", []string{"lgn"}},
		{
			"on every line of the card",
			[]string{cardLine("a", "fix login", "by alice")},
			"fixalice",
			[]string{"fix", "alice"},
		},
		{
			"on every card shown, the cursor card included",
			[]string{cardLine("a", "fix login"), cardLine("b", "docs"), cardLine("c", "new logo")},
			"log",
			[]string{"log", "log"},
		},
		{
			"in a colored span",
			[]string{
				`{"type":"card","id":"a","lines":[[{"text":"fix ","color":"red"},{"text":"login","color":"blue","bold":true}]]}`,
			},
			"xlog",
			[]string{"xlog"},
		},
		{
			"only where the drawn lines hold the match text's letters",
			[]string{`{"type":"card","id":"a","lines":["fix login"],"match":"fix login alice"}`},
			"alice",
			nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newModel(60, 12)
			feed(m, tc.lines...)
			typeText(m, tc.query)
			if got := underlined(m); !slices.Equal(got, tc.want) {
				t.Errorf("underlined = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFilterUnderlinesOnBothRowsOfAWrappedLine(t *testing.T) {
	m := New(Config{Starter: &fakeStarter{}, Style: render.CardSpace, WrapLast: true})
	m.Update(tea.WindowSizeMsg{Width: 20, Height: 12})
	feed(m, cardLine("a", "fix the login page redirect loop"))
	typeText(m, "fixredirect")
	if got, want := underlined(m), []string{"fix", "redirect"}; !slices.Equal(got, want) {
		t.Errorf("underlined = %q, want %q; screen:\n%s", got, want, strings.Join(screen(m), "\n"))
	}
}

func TestFilterMarksDoNotChangeTheText(t *testing.T) {
	m, _ := newModel(60, 12)
	feed(m, cardLine("a", "fix login", "by alice"), cardLine("b", "new logo"))
	before := screen(m)
	typeText(m, "lo")
	after := screen(m)
	// Only the footer differs: it shows the filter.
	if !slices.Equal(before[:len(before)-1], after[:len(after)-1]) {
		t.Errorf("rows changed with a filter:\n%s\nwant\n%s",
			strings.Join(after, "\n"), strings.Join(before, "\n"))
	}
}

func TestSpanLinkIsDrawnAsAHyperlink(t *testing.T) {
	m, _ := newModel(60, 12)
	// The cursor is on the first card, so the second draws with no bold.
	feed(
		m,
		cardLine("a", "first"),
		`{"type":"card","id":"b","lines":[[{"text":"see "},{"text":"the pull request","link":"https://example.com/pull/1"}]]}`,
	)
	content := m.View().Content
	want := "\x1b]8;;https://example.com/pull/1\x07the pull request\x1b]8;;\x07"
	if !strings.Contains(content, want) {
		t.Errorf("screen holds no hyperlink %q:\n%q", want, content)
	}
	if rows := strings.Join(screen(m), "\n"); !strings.Contains(rows, "see the pull request") {
		t.Errorf("screen = %q, want the text drawn as without a link", rows)
	}
}

func TestRankShowsTheBestMatchFirstAndMovesTheCursorThere(t *testing.T) {
	m := New(Config{Starter: &fakeStarter{}, Style: render.CardSpace, Rank: true})
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	feed(
		m,
		cardLine("far", "long gap"),
		cardLine("blog", "the blog"),
		cardLine("login", "fix login"),
	)
	press(m, keyDown)
	typeText(m, "log")
	if got := cursorCard(t, m); got != "fix" {
		t.Errorf("cursor card starts with %q, want fix: the best match, fix login", got)
	}
	var texts []string
	for _, row := range screen(m)[1:] {
		if text := strings.TrimSpace(strings.Trim(row, bar+" ")); text != "" {
			texts = append(texts, text)
		}
	}
	want := []string{"fix login", "the blog", "long gap"}
	if len(texts) < 3 || !slices.Equal(texts[:3], want) {
		t.Errorf("cards = %q, want %q first", texts, want)
	}
}
