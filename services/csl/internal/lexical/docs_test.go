package lexical

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// docsConfig is a config listing sources, read from path.
func docsConfig(path string, sources []config.DocsSource) *config.Config {
	cfg := &config.Config{Path: path, Loaded: true}
	cfg.Semantic.Docs.Sources = sources
	return cfg
}

// TestNewDocsScope_NoSources: with no source listed the scope is one error
// that says where to list them, naming the config file.
func TestNewDocsScope_NoSources(t *testing.T) {
	_, err := NewDocsScope(docsConfig("/home/x/.config/csl/config.yaml", nil), nil, nil)
	want := "no docs sources to search: list them under semantic.docs.sources in /home/x/.config/csl/config.yaml"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestNewDocsScope_LeavesOutMissingSources: a source with no checkout, and
// one a config filter dropped, each get a note saying why; the others still
// resolve. With none resolved, the scope is an error carrying those notes.
func TestNewDocsScope_LeavesOutMissingSources(t *testing.T) {
	fx := lexicaltest.Docs(t)
	sources := append(slices.Clone(fx.Sources),
		config.DocsSource{Repo: "acme/missing", Paths: []string{"."}},
		config.DocsSource{Repo: "acme/filtered", Paths: []string{"docs"}},
	)
	dropped := []finder.Dropped{{
		Repo: finder.Repo{Name: "acme/filtered", Path: "/elsewhere"},
		Kind: finder.DropExcluded,
	}}
	scope, err := NewDocsScope(docsConfig("cfg.yaml", sources), fx.Repos, dropped)
	if err != nil {
		t.Fatalf("NewDocsScope: %v", err)
	}
	if got := len(scope.Repos); got != 2 {
		t.Errorf("Repos = %+v, want acme/a and acme/b", scope.Repos)
	}
	wantSources := []string{"acme/a", "acme/b (docs/adr, guide.md, team notes, Guides)"}
	if !slices.Equal(scope.Sources, wantSources) {
		t.Errorf("Sources = %q, want %q", scope.Sources, wantSources)
	}
	wantNotes := []string{
		"docs source acme/missing is left out: no main checkout under the configured dirs",
		"docs source acme/filtered is left out: a config filter drops it (excluded by hooks.post_merge.exclude;",
	}
	if len(scope.Notes) != len(wantNotes) {
		t.Fatalf("Notes = %q, want %d notes", scope.Notes, len(wantNotes))
	}
	for i, want := range wantNotes {
		if !strings.HasPrefix(scope.Notes[i], want) {
			t.Errorf("note %d = %q, want it to start %q", i, scope.Notes[i], want)
		}
	}

	_, err = NewDocsScope(docsConfig("cfg.yaml", sources[2:]), fx.Repos, dropped)
	if err == nil ||
		!strings.HasPrefix(
			err.Error(),
			"no docs source is in the search index; docs source acme/missing",
		) {
		t.Errorf("none resolved: err = %v, want the no-source error with the notes", err)
	}
}

// TestDocsScopeApply: a pattern that parses on its own gets the scope; one
// whose parenthesis would close the scoped group early is refused with the
// parse error it fails with unscoped.
func TestDocsScopeApply(t *testing.T) {
	scope := &DocsScope{Query: "repo:^acme/a$"}
	opts, err := scope.Apply(search.SearchOptions{Pattern: "retention"})
	if err != nil || opts.Scope != scope.Query {
		t.Errorf("Apply(retention) = %+v, %v; want the scope set", opts, err)
	}
	_, err = scope.Apply(search.SearchOptions{Pattern: "foo ) or ( bar"})
	if err == nil || !strings.Contains(err.Error(), "query parse error") {
		t.Errorf("Apply(unbalanced) err = %v, want a parse error", err)
	}
}

// TestDocsScopeApplyCount: a count gets the scope and the check a search
// gets, and the same error for a pattern that does not parse alone.
func TestDocsScopeApplyCount(t *testing.T) {
	scope := &DocsScope{Query: "repo:^acme/a$"}
	opts, err := scope.ApplyCount(search.CountOptions{Pattern: "retention", GroupBy: "repo"})
	if err != nil || opts.Scope != scope.Query || opts.GroupBy != "repo" {
		t.Errorf("ApplyCount(retention) = %+v, %v; want the scope set", opts, err)
	}
	const bad = "foo ) or ( bar"
	_, countErr := scope.ApplyCount(search.CountOptions{Pattern: bad})
	_, searchErr := scope.Apply(search.SearchOptions{Pattern: bad})
	if countErr == nil || searchErr == nil || countErr.Error() != searchErr.Error() {
		t.Errorf("ApplyCount(unbalanced) err = %v, want Apply's %v", countErr, searchErr)
	}
}

// docsFixtureRequest indexes the docs fixture and returns a request for
// pattern kept to its sources, with its backend.
func docsFixtureRequest(t *testing.T, pattern, repo string) (Local, Request) {
	t.Helper()
	fx := lexicaltest.Docs(t)
	indexDir := t.TempDir()
	if err := search.IndexRepos(indexDir, fx.Repos, nil, nil); err != nil {
		t.Fatalf("IndexRepos: %v", err)
	}
	scope, err := NewDocsScope(docsConfig("cfg.yaml", fx.Sources), fx.Repos, nil)
	if err != nil {
		t.Fatalf("NewDocsScope: %v", err)
	}
	opts, err := scope.Apply(search.SearchOptions{
		Pattern:    pattern,
		RepoFilter: RepoFilter(repo),
		Limit:      50,
		OutputMode: "files_with_matches",
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	req := Request{Options: opts, Repo: repo, Repos: fx.Repos, IndexDir: indexDir, Docs: scope}
	return Local{IndexDir: indexDir}, req
}

// TestExplainZero_DocsScopeKeepsRerunAndCounts: under the docs scope the
// per-term counts count scoped files only, and the relaxed rerun stays in
// scope, so a term that matches code and other repos outside it never
// widens the result.
func TestExplainZero_DocsScopeKeepsRerunAndCounts(t *testing.T) {
	b, req := docsFixtureRequest(t, "retention zzznowhere", "")
	res := ExplainZero(context.Background(), b, testSurface, req)
	if res.Hint != nil {
		t.Fatalf("hint = %+v, want the relaxed rerun", res.Hint)
	}
	var files []string
	for _, m := range res.Matches {
		files = append(files, m.Repo+"/"+m.File)
	}
	if !slices.Equal(files, []string{lexicaltest.DocsRetentionWant}) {
		t.Errorf("relaxed rerun files = %q, want only %s", files, lexicaltest.DocsRetentionWant)
	}
	if !slices.Equal(res.DroppedTerms, []string{"zzznowhere"}) {
		t.Errorf("dropped = %q, want zzznowhere", res.DroppedTerms)
	}

	// Past the first page nothing reruns, so the hint shows the counts:
	// retention is in 3 files, 1 of them in scope.
	b, req = docsFixtureRequest(t, "retention zzznowhere", "")
	req.Options.Offset = 1
	res = ExplainZero(context.Background(), b, testSurface, req)
	if res.Hint == nil {
		t.Fatal("offset 1: got a rerun, want the hint")
	}
	want := []TermCount{{Term: "retention", Files: 1}, {Term: "zzznowhere", Files: 0}}
	if !slices.Equal(res.Hint.TermCounts, want) {
		t.Errorf("term counts = %+v, want %+v", res.Hint.TermCounts, want)
	}
}

// TestBuildZeroHint_DocsScope: an empty docs search says it covered the
// docs sources only, and a repo filter that names a repo outside them is
// reported against the docs source repos.
func TestBuildZeroHint_DocsScope(t *testing.T) {
	b, req := docsFixtureRequest(t, "zzznowhere", "acme/c")
	res := ExplainZero(context.Background(), b, testSurface, req)
	if res.Hint == nil {
		t.Fatal("want a hint")
	}
	for _, want := range []string{
		"the search covered only the markdown of the docs sources: acme/a, acme/b (docs/adr, guide.md, team notes, Guides)",
		`repo filter "acme/c" matched none of the 2 docs source repos`,
	} {
		if !hasNote(res.Hint.Notes, want) {
			t.Errorf("notes lack %q:\n%s", want, strings.Join(res.Hint.Notes, "\n"))
		}
	}
	if res.Hint.ReposDiscovered != 4 {
		t.Errorf("ReposDiscovered = %d, want the 4 discovered repos", res.Hint.ReposDiscovered)
	}
}
