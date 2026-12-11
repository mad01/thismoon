package match

import (
	"slices"
	"testing"
)

// marked returns the runes of text at the byte offsets in hits, as one
// string, so a case reads as the letters a view would mark.
func marked(text string, hits []int) string {
	var out []rune
	for i, r := range text {
		if slices.Contains(hits, i) {
			out = append(out, r)
		}
	}
	return string(out)
}

func TestPositions(t *testing.T) {
	cases := []struct {
		name  string
		query string
		text  string
		want  []int
	}{
		{"empty query marks nothing", "", "login", nil},
		{"a run", "log", "a login", []int{2, 3, 4}},
		{"a run at a word start wins over an earlier one", "in", "login in", []int{6, 7}},
		{"the first run when none starts a word", "og", "blog logs", []int{2, 3}},
		{"scattered letters, each at its first place", "lgn", "login", []int{0, 2, 4}},
		{"a term that misses marks nothing", "xyz", "login", nil},
		{"one term misses, the other still marks", "log xyz", "login", []int{0, 1, 2}},
		{"two terms", "fix api", "api fix", []int{0, 1, 2, 4, 5, 6}},
		{"terms that share letters mark each once", "lo log", "login", []int{0, 1, 2}},
		{"lowercase query ignores case", "fix", "Fix it", []int{0, 1, 2}},
		{"uppercase query is case-sensitive", "Fix", "fix Fix", []int{4, 5, 6}},
		{"offsets are bytes", "sa", "Åsa", []int{2, 3}},
		{"offsets hold where lowercase is shorter", "k", "İk", []int{2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.query, nil).Positions(tc.text)
			if !slices.Equal(got, tc.want) {
				t.Errorf("Positions(%q) on %q = %v (%q), want %v (%q)", tc.query, tc.text,
					got, marked(tc.text, got), tc.want, marked(tc.text, tc.want))
			}
		})
	}
}

func TestPositionsSkipTheScopePrefix(t *testing.T) {
	q := Parse("i:log", slices.Values([]string{"ignored"}))
	if got, want := q.Positions("i: login"), []int{3, 4, 5}; !slices.Equal(got, want) {
		t.Errorf("Positions = %v, want %v: only the text after the prefix", got, want)
	}
}

func TestFilters(t *testing.T) {
	present := slices.Values([]string{"ignored"})
	cases := []struct {
		query string
		want  bool
	}{
		{"", false},
		{"  ", false},
		{"fix", true},
		{"i:", false},
		{"i:fix", true},
	}
	for _, tc := range cases {
		if got := Parse(tc.query, present).Filters(); got != tc.want {
			t.Errorf("Parse(%q).Filters() = %v, want %v", tc.query, got, tc.want)
		}
	}
}

func TestScoreOrdersBetterMatchesFirst(t *testing.T) {
	// Each case lists texts from the best match to the worst; every text
	// matches the query.
	cases := []struct {
		name  string
		query string
		texts []string
	}{
		{"word start, run, scattered", "log", []string{"fix login", "fix blog", "long gap"}},
		{"case-sensitive", "Log", []string{"fix Login", "fix BLog", "Long gap"}},
		{"more terms as runs", "fix log", []string{"fix login", "fix long gap", "foxix long gap"}},
		{"after punctuation is a word start", "api", []string{"acme/api", "rapid"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := Parse(tc.query, nil)
			prev := 0
			for i, text := range tc.texts {
				p := Prepare("", text)
				if !q.MatchText(p) {
					t.Fatalf("%q does not match %q", tc.query, text)
				}
				score := q.Score(p)
				if i > 0 && score >= prev {
					t.Errorf("Score(%q) = %d, want less than %d of %q",
						text, score, prev, tc.texts[i-1])
				}
				prev = score
			}
		})
	}
}

func TestScoreIsZeroWithoutFilterText(t *testing.T) {
	if got := Parse("", nil).Score(Prepare("", "login")); got != 0 {
		t.Errorf("Score = %d, want 0", got)
	}
}
