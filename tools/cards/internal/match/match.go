// Package match is the filter matcher: does a card fit what the user typed.
// A query is split on white space into terms, and every term must match
// (AND). A term matches when its characters appear in the card's match text
// in order, not necessarily next to each other (a subsequence), so "lgn"
// finds "login". Case is smart: the match ignores case unless the query
// holds an uppercase letter.
//
// A card may carry a scope, the name of a set such as "ignored". The query's
// first word selects scopes when it holds a colon and the part before the
// first colon is a prefix of a scope that some card has: then only cards in
// the scopes it is a prefix of show, and the rest of the query, the rest of
// that word included, filters within them. Otherwise the word is plain
// filter text, so "docs:" matches titles while no scope starts with "docs".
// With no scope selected, the default set shows: the cards with no scope.
package match

import (
	"iter"
	"slices"
	"strings"
	"unicode"
)

// Query is a parsed filter query. The zero Query shows every card in the
// default set.
type Query struct {
	terms         [][]rune
	caseSensitive bool
	// scopes holds the scopes the query selects, sorted; nil selects the
	// default set.
	scopes []string
}

// Parse turns the typed query q into a Query. present yields the scopes the
// cards have, all of them and not only the shown ones, since only those can
// be selected; a scope may come more than once, and nil means none.
func Parse(q string, present iter.Seq[string]) Query {
	scopes, rest := selectScopes(q, present)
	sensitive := strings.ContainsFunc(rest, unicode.IsUpper)
	if !sensitive {
		rest = strings.ToLower(rest)
	}
	fields := strings.Fields(rest)
	terms := make([][]rune, len(fields))
	for i, f := range fields {
		terms[i] = []rune(f)
	}
	return Query{terms: terms, caseSensitive: sensitive, scopes: scopes}
}

// selectScopes returns the present scopes that the prefix before the first
// colon in q's first word starts, sorted and each once, and q with that
// prefix and its colon cut off. When the prefix is empty or starts no
// present scope, it returns nil and q as it is.
func selectScopes(q string, present iter.Seq[string]) (scopes []string, rest string) {
	if present == nil {
		return nil, q
	}
	words := strings.TrimLeftFunc(q, unicode.IsSpace)
	first := words
	if end := strings.IndexFunc(words, unicode.IsSpace); end >= 0 {
		first = words[:end]
	}
	prefix, _, found := strings.Cut(first, ":")
	if !found || prefix == "" {
		return nil, q
	}
	for s := range present {
		if strings.HasPrefix(s, prefix) && !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	if scopes == nil {
		return nil, q
	}
	slices.Sort(scopes)
	return scopes, words[len(prefix)+1:]
}

// Scopes returns the scopes q selects, sorted, or nil when it selects the
// default set.
func (q Query) Scopes() []string { return slices.Clone(q.scopes) }

// Selects reports whether q shows cards in scope at all: scope is one q
// selects, or q selects none and scope is "", the default set.
func (q Query) Selects(scope string) bool {
	if q.scopes == nil {
		return scope == ""
	}
	_, ok := slices.BinarySearch(q.scopes, scope)
	return ok
}

// Match reports whether a card in scope with match text text shows: q
// selects scope, and every term of q is a subsequence of text.
func (q Query) Match(scope, text string) bool {
	if !q.Selects(scope) {
		return false
	}
	if len(q.terms) == 0 {
		return true
	}
	if !q.caseSensitive {
		text = strings.ToLower(text)
	}
	return q.matchTerms(text)
}

// Text is a card's scope and match text prepared once, so a store that runs
// many queries against the same card does not lowercase its text for each
// one. Construct with Prepare.
type Text struct {
	scope, text, lower string
}

// Prepare returns the match text of a card in scope, "" for the default
// set, ready for Query.MatchText.
func Prepare(scope, text string) Text {
	return Text{scope: scope, text: text, lower: strings.ToLower(text)}
}

// MatchText reports whether the card t was prepared from shows, the same as
// Match on its scope and text.
func (q Query) MatchText(t Text) bool {
	switch {
	case !q.Selects(t.scope):
		return false
	case q.caseSensitive:
		return q.matchTerms(t.text)
	}
	return q.matchTerms(t.lower)
}

// matchTerms reports whether every term is a subsequence of text, which is
// already lowercased when q ignores case.
func (q Query) matchTerms(text string) bool {
	for _, term := range q.terms {
		if !subsequence(term, text) {
			return false
		}
	}
	return true
}

// subsequence reports whether term's runes appear in text in order.
func subsequence(term []rune, text string) bool {
	next := 0
	for _, r := range text {
		if next == len(term) {
			break
		}
		if r == term[next] {
			next++
		}
	}
	return next == len(term)
}

// Filters reports whether q holds filter text, so it hides the cards in the
// set it shows that do not match. A query of a scope prefix alone does not.
func (q Query) Filters() bool { return len(q.terms) > 0 }

// Positions returns the byte offsets in text of the runes q's terms match,
// rising and each once, for a view that marks them. A term matches the way
// Score reads it: where it stands as one run, at the start of a word when it
// can, else its runes one by one from the left. A term that is not a
// subsequence of text adds nothing, so text may be other than the card's
// match text, and the scopes q selects play no part.
func (q Query) Positions(text string) []int {
	if len(q.terms) == 0 {
		return nil
	}
	runes, offsets := q.fold(text)
	var hits []int
	for _, term := range q.terms {
		for _, i := range locate(term, runes) {
			hits = append(hits, offsets[i])
		}
	}
	slices.Sort(hits)
	return slices.Compact(hits)
}

// fold returns text's runes, lowercased when q ignores case, and the byte
// offset of each in text. Lowercasing rune by rune keeps the offsets true
// where a rune's lowercase form has another length in bytes.
func (q Query) fold(text string) (runes []rune, offsets []int) {
	runes = make([]rune, 0, len(text))
	offsets = make([]int, 0, len(text))
	for i, r := range text {
		if !q.caseSensitive {
			r = unicode.ToLower(r)
		}
		runes = append(runes, r)
		offsets = append(offsets, i)
	}
	return runes, offsets
}

// The score of one term, by how it matches. A card's score is the sum over
// the terms.
const (
	scoreScattered = 1 // its runes appear in order, apart
	scoreRun       = 2 // it stands as one run
	scoreWord      = 3 // it stands as one run at the start of a word
)

// Score returns how well the card t was prepared from fits q's filter text:
// higher is better, and 0 when q holds none. Each term adds 3 when it stands
// in the match text as one run at the start of a word, 2 as one run
// elsewhere, and 1 when its runes only appear in order. It is meant for a
// card MatchText reports; a term that does not match adds 0.
func (q Query) Score(t Text) int {
	text := t.lower
	if q.caseSensitive {
		text = t.text
	}
	runes := []rune(text)
	score := 0
	for _, term := range q.terms {
		switch at, word := run(term, runes); {
		case word:
			score += scoreWord
		case at >= 0:
			score += scoreRun
		case subsequence(term, text):
			score += scoreScattered
		}
	}
	return score
}

// locate returns the indexes in text of the runes term matches, in order, or
// nil when term is not a subsequence of text: the run that run finds, else
// each rune of term at its first place after the one before.
func locate(term, text []rune) []int {
	at, _ := run(term, text)
	out := make([]int, 0, len(term))
	if at >= 0 {
		for i := range term {
			out = append(out, at+i)
		}
		return out
	}
	for i, r := range text {
		if len(out) == len(term) {
			break
		}
		if r == term[len(out)] {
			out = append(out, i)
		}
	}
	if len(out) < len(term) {
		return nil
	}
	return out
}

// run returns the index in text where term stands as one run, or -1 when it
// does not. It takes the first run that starts a word, and word is then
// true; with none, the first run. A word starts at the start of text and
// after any rune that is not a letter or a digit.
func run(term, text []rune) (at int, word bool) {
	at = -1
	for i := 0; i+len(term) <= len(text); i++ {
		if !slices.Equal(text[i:i+len(term)], term) {
			continue
		}
		if i == 0 || !wordRune(text[i-1]) {
			return i, true
		}
		if at < 0 {
			at = i
		}
	}
	return at, false
}

// wordRune reports whether r is part of a word: a letter or a digit.
func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
