package semantic

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/docscope"
	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// TestDocsScopeQueryMatchesDocsFiles pins that a lexical search kept to
// docscope.Query covers exactly the files the docs index builds from, on a
// fixture holding every edge of the rule: whole repo and narrowed paths, a
// sibling folder sharing a prefix, a case-only difference, code and other
// text inside a source, a tracked symlink, a path with a space, and a repo
// whose name has a source's name as its prefix. The pattern's own "or" and
// case-sensitive matching change nothing.
func TestDocsScopeQueryMatchesDocsFiles(t *testing.T) {
	fx := lexicaltest.Docs(t)
	indexDir := t.TempDir()
	if err := search.IndexRepos(indexDir, fx.Repos, nil, nil); err != nil {
		t.Fatalf("IndexRepos: %v", err)
	}
	resolved, skipped := docscope.Resolve(fx.Sources, fx.Repos)
	if len(skipped) != 0 {
		t.Fatalf("skipped = %+v, want every source resolved", skipped)
	}
	want := docsIndexFiles(t, resolved)
	if !slices.Equal(want, lexicaltest.DocsWant) {
		t.Fatalf("docs index files = %q, want the fixture's %q", want, lexicaltest.DocsWant)
	}

	for name, opts := range map[string]search.SearchOptions{
		"plain":             {Pattern: lexicaltest.DocsMarker},
		"case-sensitive":    {Pattern: lexicaltest.DocsMarker, CaseSensitive: true},
		"or in the pattern": {Pattern: lexicaltest.DocsMarker + " or zzznothing"},
	} {
		opts.Scope = docscope.Query(resolved)
		opts.Limit = 100
		if got := lexicalFiles(t, indexDir, opts); !slices.Equal(got, want) {
			t.Errorf("%s: lexical docs search = %q, want the docs index's %q", name, got, want)
		}
	}
}

// TestDocsScopeQueryUntrackedFile pins the one difference the two searches
// keep: the lexical index walks the working tree, so an untracked markdown
// file in scope is in a lexical docs search and not in the docs index,
// which lists tracked files only.
func TestDocsScopeQueryUntrackedFile(t *testing.T) {
	fx := lexicaltest.Docs(t)
	draft := filepath.Join(fx.Repos[2].Path, "docs", "adr", "draft.md")
	if err := os.WriteFile(draft, []byte(lexicaltest.DocsMarker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	indexDir := t.TempDir()
	if err := search.IndexRepos(indexDir, fx.Repos, nil, nil); err != nil {
		t.Fatalf("IndexRepos: %v", err)
	}
	resolved, _ := docscope.Resolve(fx.Sources, fx.Repos)
	opts := search.SearchOptions{
		Pattern: lexicaltest.DocsMarker,
		Scope:   docscope.Query(resolved),
		Limit:   100,
	}
	const untracked = "acme/b/docs/adr/draft.md"
	if got := lexicalFiles(t, indexDir, opts); !slices.Contains(got, untracked) {
		t.Errorf("lexical docs search = %q, want the untracked %s", got, untracked)
	}
	if got := docsIndexFiles(t, resolved); slices.Contains(got, untracked) {
		t.Errorf("docs index files = %q, want no untracked file", got)
	}
}

// docsIndexFiles returns the files the docs index builds from for sources,
// as org/repo/path, sorted.
func docsIndexFiles(t *testing.T, sources []docscope.Source) []string {
	t.Helper()
	var files []string
	for _, src := range sources {
		listing, err := docsFiles(src)
		if err != nil {
			t.Fatalf("docsFiles %s: %v", src.Name, err)
		}
		for _, rel := range listing.files {
			files = append(files, src.Repo.Name+"/"+filepath.ToSlash(rel))
		}
	}
	slices.Sort(files)
	return files
}

// lexicalFiles runs opts against the zoekt index in indexDir and returns
// the matching files as org/repo/path, sorted.
func lexicalFiles(t *testing.T, indexDir string, opts search.SearchOptions) []string {
	t.Helper()
	matches, err := search.Search(context.Background(), indexDir, opts, nil)
	if err != nil {
		t.Fatalf("search %q: %v", opts.Pattern, err)
	}
	var files []string
	for _, m := range matches {
		f := m.Repo + "/" + m.File
		if !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	slices.Sort(files)
	return files
}
