package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sourcegraph/zoekt"
	zoektsearch "github.com/sourcegraph/zoekt/search"

	"github.com/mad01/thismoon/services/csl/internal/search"
)

// ErrInvalidQuery is the error Search and Count return for a query that
// cannot run: an empty one, or one zoekt cannot parse. The error text after
// it says what is wrong.
var ErrInvalidQuery = errors.New("engine: invalid query")

// defaultLimit is the number of files a search returns matches from when
// SearchRequest.Limit is 0.
const defaultLimit = 50

// SearchRequest is one search.
type SearchRequest struct {
	// Query is a zoekt query: a literal or regex, with a space for AND, |
	// for OR, - to exclude, and the repo:, f:, lang:, sym: and case: filters.
	// A query with no upper-case letter matches either case.
	Query string
	// Repo, when set, keeps repos whose name matches this regex.
	Repo string
	// File, when set, keeps files whose repo-relative path matches this
	// regex.
	File string
	// Lang, when set, keeps files of this language, such as go or python.
	Lang string
	// CaseSensitive matches the query's case exactly, upper-case or not.
	CaseSensitive bool
	// Limit caps the number of files the matches come from, best ranked
	// first; 0 means 50.
	Limit int
	// ContextLines is the number of lines before and after each match that
	// Match.Before and Match.After hold.
	ContextLines int
}

// Match is one match in a file.
type Match struct {
	// Repo is the Name of the repo the file is in.
	Repo string
	// File is the file's path relative to the repo root.
	File string
	// Line is the 1-based number of the matching line.
	Line int
	// Column is the 1-based column the match starts at.
	Column int
	// Text is the matching line, without its newline. A file that matches
	// with no line, such as on its name alone, gives one Match at line 1
	// with no Text.
	Text string
	// Before and After are the context lines around the match, joined with
	// newlines, when SearchRequest.ContextLines is set.
	Before, After string
	// Kind is the kind of definition a sym: query matched, such as function
	// or struct; empty for any other query.
	Kind string
	// Parent is the declaration a sym: match sits in, such as a method's
	// receiver type; empty when it has none.
	Parent string
}

// Search runs req over the index and returns its matches, best ranked file
// first. It matches only in the engine's own repos, whatever else the index
// directory holds.
func (e *Engine) Search(ctx context.Context, req SearchRequest) ([]Match, error) {
	if req.Limit < 0 || req.ContextLines < 0 {
		return nil, errors.New("engine: Limit and ContextLines must be >= 0")
	}
	opts := search.SearchOptions{
		Pattern:       req.Query,
		RepoFilter:    req.Repo,
		FileFilter:    req.File,
		Lang:          req.Lang,
		CaseSensitive: req.CaseSensitive,
		Limit:         cmp.Or(req.Limit, defaultLimit),
		ContextLines:  req.ContextLines,
	}
	// The query is checked before the scope joins it: a stray ")" that
	// parsed only inside the scope's wrapping could close its group early
	// and reach repos outside the scope.
	if err := checkQuery(req.Query, search.BuildQueryString(opts)); err != nil {
		return nil, err
	}
	opts.Scope = e.scope
	var hits []search.Match
	err := e.withSearcher(func(s zoekt.Searcher) error {
		var err error
		hits, err = search.SearchWith(ctx, s, opts, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	return toMatches(hits), nil
}

// toMatches converts the search package's matches to the engine's own.
func toMatches(hits []search.Match) []Match {
	matches := make([]Match, len(hits))
	for i, h := range hits {
		matches[i] = Match{
			Repo:   h.Repo,
			File:   h.File,
			Line:   h.Line,
			Column: h.Column,
			Text:   h.Text,
			Before: h.Before,
			After:  h.After,
			Kind:   h.Kind,
			Parent: h.Parent,
		}
	}
	return matches
}

// GroupBy names what Count splits its total by.
type GroupBy string

// The groupings Count takes; the zero value counts without groups.
const (
	GroupByRepo     GroupBy = "repo"
	GroupByLanguage GroupBy = "language"
)

// CountRequest is one count of matches.
type CountRequest struct {
	// Query is a zoekt query, as in SearchRequest.
	Query string
	// Repo, when set, keeps repos whose name matches this regex.
	Repo string
	// Lang, when set, keeps files of this language.
	Lang string
	// GroupBy splits the total by repo or by language; empty gives the
	// total alone.
	GroupBy GroupBy
}

// CountGroup is the number of matches in one repo or language.
type CountGroup struct {
	// Name is the repo's Name or the language, as CountRequest.GroupBy says.
	Name string
	// Count is the number of matches in the group.
	Count int
}

// CountResult is the outcome of a count.
type CountResult struct {
	// Total is the number of matches across the engine's repos.
	Total int
	// Groups splits Total by CountRequest.GroupBy, largest first and then
	// by name; nil when GroupBy is empty.
	Groups []CountGroup
}

// Count counts the matches of req in the engine's own repos, whatever else
// the index directory holds. A file that matches with no line counts once.
func (e *Engine) Count(ctx context.Context, req CountRequest) (CountResult, error) {
	if req.GroupBy != "" && req.GroupBy != GroupByRepo && req.GroupBy != GroupByLanguage {
		return CountResult{}, fmt.Errorf("engine: unknown GroupBy %q", req.GroupBy)
	}
	opts := search.CountOptions{
		Pattern:    req.Query,
		RepoFilter: req.Repo,
		Lang:       req.Lang,
		GroupBy:    string(req.GroupBy),
	}
	// A count runs the query a search with the same repo and lang filters
	// would run, checked before the scope joins it as in Search.
	effective := search.BuildQueryString(search.SearchOptions{
		Pattern:    req.Query,
		RepoFilter: req.Repo,
		Lang:       req.Lang,
	})
	if err := checkQuery(req.Query, effective); err != nil {
		return CountResult{}, err
	}
	opts.Scope = e.scope
	var groups []search.CountResult
	var total int
	err := e.withSearcher(func(s zoekt.Searcher) error {
		var err error
		groups, total, err = search.CountWith(ctx, s, opts)
		return err
	})
	if err != nil {
		return CountResult{}, err
	}
	result := CountResult{Total: total}
	if req.GroupBy != "" {
		result.Groups = toGroups(groups)
	}
	return result, nil
}

// toGroups converts the search package's counts to the engine's own, in a
// fixed order: largest first, then by name.
func toGroups(counts []search.CountResult) []CountGroup {
	groups := make([]CountGroup, len(counts))
	for i, c := range counts {
		groups[i] = CountGroup{Name: c.Group, Count: c.Count}
	}
	slices.SortFunc(groups, func(a, b CountGroup) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	return groups
}

// checkQuery refuses a query before it reaches the index, so an importer
// gets the engine's error text and not the csl CLI's hints. effective is
// the query with its filters folded in, the string the search parses.
func checkQuery(query, effective string) error {
	if strings.TrimSpace(query) == "" {
		return fmt.Errorf("%w: the query is empty", ErrInvalidQuery)
	}
	if info := search.ValidateQuery(effective); !info.Valid {
		return fmt.Errorf("%w: %s", ErrInvalidQuery, info.Error)
	}
	return nil
}

// withSearcher opens the index, runs fn over it and closes it. An index
// directory with no shard in it is ErrNotIndexed: zoekt opens an empty
// directory without complaint and finds nothing in it. An engine with no
// repos has nothing in scope, so fn does not run and the caller returns no
// matches.
func (e *Engine) withSearcher(fn func(zoekt.Searcher) error) error {
	shards, err := filepath.Glob(filepath.Join(e.indexDir, "*.zoekt"))
	if err != nil {
		return fmt.Errorf("engine: list index shards: %w", err)
	}
	if len(shards) == 0 {
		return fmt.Errorf("%w (index dir %s)", ErrNotIndexed, e.indexDir)
	}
	if e.scope == "" {
		return nil
	}
	searcher, err := zoektsearch.NewDirectorySearcher(e.indexDir)
	if err != nil {
		return fmt.Errorf("engine: open index %s: %w", e.indexDir, err)
	}
	defer searcher.Close()
	if err := fn(searcher); err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	return nil
}
