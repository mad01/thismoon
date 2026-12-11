package liststore

import (
	"slices"
	"testing"

	"github.com/mad01/thismoon/tools/cards/internal/order"
)

// rankCards match "log" as scattered letters (far), as a run inside a word
// (blog) and as a run at a word start (login), and "other" not at all.
func rankCards() []step {
	return []step{
		addText("far", "long gap"),
		addText("other", "nothing"),
		addText("blog", "the blog"),
		addText("login", "fix login"),
		addText("blog2", "a blog too"),
	}
}

func ranked(t *testing.T, newest order.Newest, steps ...step) *Store {
	t.Helper()
	s := NewWith(Config{Newest: newest, Rank: true})
	for i, st := range steps {
		if err := st(s); err != nil {
			t.Fatalf("step %d: %v", i+1, err)
		}
	}
	return s
}

func TestRankShowsTheBestMatchFirst(t *testing.T) {
	cases := []struct {
		name   string
		newest order.Newest
		query  string
		want   []string
	}{
		{
			"no filter keeps the order",
			order.Bottom,
			"",
			[]string{"far", "other", "blog", "login", "blog2"},
		},
		{
			"best first, ties in order",
			order.Bottom,
			"log",
			[]string{"login", "blog", "blog2", "far"},
		},
		{
			"newest on top, no filter",
			order.Top,
			"",
			[]string{"blog2", "login", "blog", "other", "far"},
		},
		{
			"newest on top, ties in that order",
			order.Top,
			"log",
			[]string{"login", "blog2", "blog", "far"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := ranked(t, tc.newest, then(rankCards(), query(tc.query))...)
			if got := ids(s.Visible()); !slices.Equal(got, tc.want) {
				t.Errorf("Visible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithoutRankAFilterKeepsTheOrder(t *testing.T) {
	s := New()
	for _, st := range then(rankCards(), query("log")) {
		if err := st(s); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := ids(s.Visible()), []string{"far", "blog", "login", "blog2"}; !slices.Equal(
		got,
		want,
	) {
		t.Errorf("Visible = %v, want %v", got, want)
	}
}

func TestRankPutsTheCursorOnTheBestMatch(t *testing.T) {
	s := ranked(t, order.Bottom, then(rankCards(), move(4), query("log"))...)
	if got := cursorID(s); got != "login" {
		t.Errorf("cursor on %q, want login, the best match", got)
	}
	// Clearing the filter leaves the cursor on its card, in the usual order.
	if err := query("")(s); err != nil {
		t.Fatal(err)
	}
	if got := cursorID(s); got != "login" {
		t.Errorf("cursor on %q after the filter cleared, want login", got)
	}
	if s.Cursor() != 3 {
		t.Errorf("Cursor = %d, want 3", s.Cursor())
	}
}

func TestRankKeepsCursorAndMarksOnTheirCardsAsCardsCome(t *testing.T) {
	s := ranked(t, order.Bottom, then(rankCards(), query("log"), move(1), mark())...)
	if got := cursorID(s); got != "blog" {
		t.Fatalf("cursor on %q, want blog", got)
	}
	// A better match comes in above the cursor, and a card is replaced by
	// one that no longer matches.
	for _, st := range []step{addText("new", "log first"), addText("far", "gone"), remove("blog2")} {
		if err := st(s); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := ids(s.Visible()), []string{"login", "new", "blog"}; !slices.Equal(got, want) {
		t.Errorf("Visible = %v, want %v", got, want)
	}
	if got := cursorID(s); got != "blog" {
		t.Errorf("cursor on %q, want it kept on blog", got)
	}
	if got, want := ids(s.Marked()), []string{"blog"}; !slices.Equal(got, want) {
		t.Errorf("Marked = %v, want %v", got, want)
	}
	if got, want := ids(s.Targets()), []string{"blog"}; !slices.Equal(got, want) {
		t.Errorf("Targets = %v, want %v", got, want)
	}
}

func TestRankMarkedIsInVisibleOrder(t *testing.T) {
	s := ranked(t, order.Bottom, then(rankCards(), query("log"), mark(), move(3), mark())...)
	if got, want := ids(s.Marked()), []string{"login", "far"}; !slices.Equal(got, want) {
		t.Errorf("Marked = %v, want %v", got, want)
	}
}

func TestRankUsesTheMatchField(t *testing.T) {
	c := card("a", "shown text")
	c.Match = "login"
	s := ranked(t, order.Bottom,
		addText("b", "a blog"),
		func(s *Store) error { return s.Apply(c) },
		query("log"),
	)
	if got, want := ids(s.Visible()), []string{"a", "b"}; !slices.Equal(got, want) {
		t.Errorf("Visible = %v, want %v", got, want)
	}
}

func TestRankAScopePrefixAloneKeepsTheOrder(t *testing.T) {
	s := ranked(t, order.Bottom,
		addScoped("x", "the blog", "ignored"),
		addScoped("y", "login", "ignored"),
		query("i:"),
	)
	if got, want := ids(s.Visible()), []string{"x", "y"}; !slices.Equal(got, want) {
		t.Errorf("Visible = %v, want %v", got, want)
	}
	if err := query("i:log")(s); err != nil {
		t.Fatal(err)
	}
	if got, want := ids(s.Visible()), []string{"y", "x"}; !slices.Equal(got, want) {
		t.Errorf("Visible = %v, want %v", got, want)
	}
}
