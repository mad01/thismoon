package lexical

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mad01/thismoon/services/csl/internal/docscope"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// DocsScope keeps a lexical search to the docs sources: the markdown the
// docs index would hold, found by word instead of by meaning. It needs the
// source list only, so it works with the docs index and the model off.
type DocsScope struct {
	// Query is the zoekt query Apply ANDs with the caller's.
	Query string
	// Repos are the main checkouts the sources resolved to.
	Repos []finder.Repo
	// Sources name each resolved source with its paths, for the hint.
	Sources []string
	// Notes name each listed source the search leaves out, with why.
	Notes []string
}

// NewDocsScope resolves cfg's docs sources against repos, the repos
// discovery kept, the way the docs index does (docscope.Resolve). dropped,
// the repos a config filter removed, words the note of a source discovery
// dropped. A source left out gets a note and the search answers from the
// others; no source listed, or none resolved, is an error.
func NewDocsScope(
	cfg *config.Config,
	repos []finder.Repo,
	dropped []finder.Dropped,
) (*DocsScope, error) {
	sources := cfg.DocsSources()
	if len(sources) == 0 {
		return nil, errors.New(cfg.NoDocsSourcesHint())
	}
	resolved, skipped := docscope.Resolve(sources, repos)
	scope := &DocsScope{Query: docscope.Query(resolved)}
	for _, s := range skipped {
		scope.Notes = append(scope.Notes, fmt.Sprintf(
			"docs source %s is left out: %s", s.Name, skipReason(s, repos, dropped),
		))
	}
	if len(resolved) == 0 {
		return nil, errors.New("no docs source is in the search index; " +
			strings.Join(scope.Notes, "; "))
	}
	for _, src := range resolved {
		scope.Repos = append(scope.Repos, src.Repo)
		scope.Sources = append(scope.Sources, describeSource(src))
	}
	return scope, nil
}

// skipReason is why a source was left out: the config filter that dropped
// its repo when discovery found it and a filter removed it, else the reason
// docscope.Resolve gave.
func skipReason(s docscope.Skip, repos []finder.Repo, dropped []finder.Dropped) string {
	named := func(r finder.Repo) bool { return strings.EqualFold(r.Name, s.Name) }
	if slices.ContainsFunc(repos, named) {
		return s.Reason
	}
	for _, d := range dropped {
		if named(d.Repo) {
			return "a config filter drops it (" + d.Reason() + "; 'csl repo --list --skipped' names it)"
		}
	}
	return s.Reason
}

// describeSource names a source for the hint: the repo, then its paths
// unless it is the whole repo.
func describeSource(src docscope.Source) string {
	if slices.Contains(src.Paths, ".") {
		return src.Name
	}
	return src.Name + " (" + strings.Join(src.Paths, ", ") + ")"
}

// Apply returns opts kept to the scope. The pattern must parse on its own:
// the scoped search wraps it in parentheses, and a stray one inside it could
// otherwise close that group and reach files outside the scope. Such a
// pattern fails unscoped too, with the same error.
func (d *DocsScope) Apply(opts search.SearchOptions) (search.SearchOptions, error) {
	if err := parsesAlone(opts.Pattern); err != nil {
		return opts, err
	}
	opts.Scope = d.Query
	return opts, nil
}

// ApplyCount is Apply for a count: it returns opts kept to the scope, under
// the same check of the pattern.
func (d *DocsScope) ApplyCount(opts search.CountOptions) (search.CountOptions, error) {
	if err := parsesAlone(opts.Pattern); err != nil {
		return opts, err
	}
	opts.Scope = d.Query
	return opts, nil
}

// parsesAlone refuses a pattern that does not parse on its own, with the
// error an unscoped search gives it.
func parsesAlone(pattern string) error {
	info := search.ValidateQuery(pattern)
	switch {
	case info.Valid:
		return nil
	case info.Hint != "":
		return fmt.Errorf("query parse error: %s; %s", info.Error, info.Hint)
	default:
		return fmt.Errorf("query parse error: %s", info.Error)
	}
}

// note is the hint line that says the search covered the docs sources only.
func (d *DocsScope) note() string {
	return "the search covered only the markdown of the docs sources: " +
		strings.Join(d.Sources, ", ")
}
