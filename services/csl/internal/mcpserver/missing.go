package mcpserver

import (
	"slices"
	"strings"

	"github.com/mad01/thismoon/services/csl/internal/indexbuild"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// missingNote is the note an answer from the main index carries for the
// repos of scope it leaves out because the index never held them: their
// count, a few names and the command that indexes them, or "" when none is
// missing. It reads state.json and runs no git, takes no lock and builds
// nothing: csl mcp answers many calls and dies with its session, so a build
// here would hold the sync lock across calls and lose its work on exit. A
// worktree's own index is brought up to date before the call, so it has no
// note.
func (e searchEnv) missingNote(scope []finder.Repo) string {
	if e.worktree || len(scope) == 0 {
		return ""
	}
	state, err := search.LoadState(e.indexDir)
	if err != nil {
		return "could not check the search index for repos it never held: " + err.Error()
	}
	return indexbuild.MissingNote(indexbuild.Missing(state, scope))
}

// queriesMissingNote is missingNote over the scopes of a call's queries, in
// input order. A query whose zero-result hint already names the repos of its
// scope the index does not hold (hinted reports it) leaves those repos out,
// so one answer never says the same thing twice.
func (e searchEnv) queriesMissingNote(inputs []searchInput, hinted func(i int) bool) string {
	named := make(map[string]bool)
	var rest []searchInput
	for i, in := range inputs {
		if !hinted(i) {
			rest = append(rest, in)
			continue
		}
		for _, r := range e.scope(in) {
			named[r.Path] = true
		}
	}
	scope := slices.DeleteFunc(e.unionScope(rest), func(r finder.Repo) bool { return named[r.Path] })
	return e.missingNote(scope)
}

// scope is the repos in the main index a search with in covers: the repos
// discovery found, or the docs sources' repos with docs set, narrowed by the
// repo filter. A docs scope or a filter that does not resolve covers none,
// and the search itself reports the error.
func (e searchEnv) scope(in searchInput) []finder.Repo {
	repos := e.repos
	if in.Docs {
		docs, err := e.docsScope(true)
		if err != nil {
			return nil
		}
		repos = docs.Repos
	}
	scope, err := indexbuild.Scope(repos, in.Repo)
	if err != nil {
		return nil
	}
	return scope
}

// unionScope is the repos any of the inputs covers, each once, in the order
// the inputs first name them.
func (e searchEnv) unionScope(inputs []searchInput) []finder.Repo {
	seen := make(map[string]bool)
	var union []finder.Repo
	for _, in := range inputs {
		for _, r := range e.scope(in) {
			if !seen[r.Path] {
				seen[r.Path] = true
				union = append(union, r)
			}
		}
	}
	return union
}

// joinNotes joins the non-empty notes of one answer with "; ".
func joinNotes(notes ...string) string {
	var kept []string
	for _, n := range notes {
		if n != "" {
			kept = append(kept, n)
		}
	}
	return strings.Join(kept, "; ")
}
