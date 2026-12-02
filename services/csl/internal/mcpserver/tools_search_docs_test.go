package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/lexical"
	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// docsSearchEnv builds csl_search's setup over the docs fixture from a
// config listing sources, with semantic search and the docs index off and
// Ollama refusing every call. Every discovered repo is indexed, so repos
// outside the scope are in the index too, and the backend searches
// in-process, so no daemon starts.
func docsSearchEnv(t *testing.T, sources []config.DocsSource) searchEnv {
	t.Helper()
	isolateConfigEnv(t, t.TempDir())
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a docs search needs no model, yet Ollama got %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected call", http.StatusTeapot)
	}))
	t.Cleanup(ollama.Close)

	fx := lexicaltest.Docs(t)
	cfg := &config.Config{Dirs: []string{fx.Dirs}, Path: "/cfg/config.yaml", Loaded: true}
	cfg.Semantic.OllamaURL = ollama.URL
	cfg.Semantic.Docs.Sources = sources
	env, err := newSearchEnvIn(cfg)
	if err != nil {
		t.Fatalf("newSearchEnvIn: %v", err)
	}
	if len(env.repos) != 4 {
		t.Fatalf("discovered %+v, want the four fixture repos", env.repos)
	}
	if err := search.IndexRepos(env.indexDir, env.repos, nil, nil); err != nil {
		t.Fatalf("IndexRepos: %v", err)
	}
	env.backend = lexical.Local{IndexDir: env.indexDir, RepoNames: env.repoPaths}
	return env
}

// searchFiles runs in through csl_search's path on env and returns the
// output and its files as org/repo/path, sorted.
func searchFiles(t *testing.T, env searchEnv, in searchInput) (searchOutput, []string) {
	t.Helper()
	req, err := newSearchRequest(in)
	if err != nil {
		t.Fatalf("newSearchRequest: %v", err)
	}
	out, err := env.search(context.Background(), req)
	if err != nil {
		t.Fatalf("search %+v: %v", in, err)
	}
	return out, outputFiles(out)
}

// outputFiles returns the files of a files_with_matches page, sorted.
func outputFiles(out searchOutput) []string {
	var files []string
	for _, f := range out.Files {
		files = append(files, f.Repo+"/"+f.Path)
	}
	slices.Sort(files)
	return files
}

// TestSearchDocs_KeepsToSources: docs keeps csl_search to the markdown of
// the docs sources, the same files the CLI's --docs returns; repo and file
// narrow it. Without docs the same query reaches the other repos.
func TestSearchDocs_KeepsToSources(t *testing.T) {
	env := docsSearchEnv(t, lexicaltest.DocsSources())

	out, got := searchFiles(
		t,
		env,
		searchInput{Query: lexicaltest.DocsMarker, Docs: true, Limit: 100},
	)
	if !slices.Equal(got, lexicaltest.DocsWant) {
		t.Errorf("docs files = %q, want %q", got, lexicaltest.DocsWant)
	}
	if out.Note != "" {
		t.Errorf("note = %q, want none with every source resolved", out.Note)
	}

	_, got = searchFiles(t, env, searchInput{
		Query: lexicaltest.DocsMarker, Docs: true, Repo: "acme/b", File: "^docs/",
	})
	want := []string{"acme/b/docs/adr/0001-pick.md", "acme/b/docs/adr/sub/0002.md"}
	if !slices.Equal(got, want) {
		t.Errorf("docs with repo and file = %q, want %q", got, want)
	}

	_, got = searchFiles(t, env, searchInput{Query: lexicaltest.DocsMarker, Limit: 100})
	if !slices.Contains(got, "acme/c/README.md") {
		t.Errorf("without docs = %q, want acme/c too", got)
	}
}

// TestSearchMultiDocs: a csl_search_multi query takes docs the way
// csl_search does.
func TestSearchMultiDocs(t *testing.T) {
	env := docsSearchEnv(t, lexicaltest.DocsSources())
	res := answerQuery(context.Background(), env, searchMultiQuery{
		Query: lexicaltest.DocsMarker, Docs: true, Limit: 100,
	})
	if res.Error != "" || res.searchOutput == nil {
		t.Fatalf("answerQuery: %+v", res)
	}
	if got := outputFiles(*res.searchOutput); !slices.Equal(got, lexicaltest.DocsWant) {
		t.Errorf("files = %q, want %q", got, lexicaltest.DocsWant)
	}
}

// TestSearchDocs_Refusals: with no source listed, and over a worktree's own
// index, docs is a tool error that says what to do.
func TestSearchDocs_Refusals(t *testing.T) {
	in := searchInput{Query: lexicaltest.DocsMarker, Docs: true}
	req, err := newSearchRequest(in)
	if err != nil {
		t.Fatal(err)
	}

	env := docsSearchEnv(t, nil)
	_, err = env.search(context.Background(), req)
	want := "no docs sources to search: list them under semantic.docs.sources in /cfg/config.yaml"
	if err == nil || err.Error() != want {
		t.Errorf("no sources: err = %v, want %q", err, want)
	}

	env = docsSearchEnv(t, lexicaltest.DocsSources())
	env.worktree = true
	if _, err := env.search(context.Background(), req); !errors.Is(err, errDocsWorktree) {
		t.Errorf("worktree: err = %v, want %q", err, errDocsWorktree)
	}
}

// TestCountDocs_MatchesScopedSearch: docs keeps csl_count to the files
// csl_search with docs returns, in total and per repo. Every fixture file
// holds the marker on one line, so a match count is a file count.
func TestCountDocs_MatchesScopedSearch(t *testing.T) {
	env := docsSearchEnv(t, lexicaltest.DocsSources())
	ctx := context.Background()
	_, files := searchFiles(
		t,
		env,
		searchInput{Query: lexicaltest.DocsMarker, Docs: true, Limit: 100},
	)
	if !slices.Equal(files, lexicaltest.DocsWant) {
		t.Fatalf("scoped search files = %q, want %q", files, lexicaltest.DocsWant)
	}

	out, err := env.countDocs(ctx, search.CountOptions{Pattern: lexicaltest.DocsMarker})
	if err != nil || out.Total != len(files) || out.Note != "" {
		t.Errorf("count = %+v, %v; want total %d and no note", out, err, len(files))
	}

	out, err = env.countDocs(ctx, search.CountOptions{
		Pattern: lexicaltest.DocsMarker, GroupBy: "repo",
	})
	want := map[string]int{}
	for _, f := range files {
		parts := strings.SplitN(f, "/", 3)
		want[parts[0]+"/"+parts[1]]++
	}
	if err != nil || out.Total != len(files) || len(out.Groups) != len(want) {
		t.Fatalf("count by repo = %+v, %v; want %v", out, err, want)
	}
	for _, g := range out.Groups {
		if g.Count != want[g.Group] {
			t.Errorf("group %s = %d, want %d", g.Group, g.Count, want[g.Group])
		}
	}
}

// TestCountDocs_Refusals: with no source listed, and with worktree set,
// docs on csl_count is the tool error csl_search gives.
func TestCountDocs_Refusals(t *testing.T) {
	ctx := context.Background()
	env := docsSearchEnv(t, nil)
	_, err := env.countDocs(ctx, search.CountOptions{Pattern: lexicaltest.DocsMarker})
	want := "no docs sources to search: list them under semantic.docs.sources in /cfg/config.yaml"
	if err == nil || err.Error() != want {
		t.Errorf("no sources: err = %v, want %q", err, want)
	}

	in := countInput{Query: lexicaltest.DocsMarker, Docs: true}
	in.Worktree = t.TempDir()
	_, _, err = handleCount(ctx, nil, in)
	if !errors.Is(err, errDocsWorktree) {
		t.Errorf("worktree: err = %v, want %q", err, errDocsWorktree)
	}
}

// TestSearchDocs_NotesLeftOutSource: a listed source with no checkout is
// named in the note, and the search answers from the others.
func TestSearchDocs_NotesLeftOutSource(t *testing.T) {
	sources := append(lexicaltest.DocsSources(),
		config.DocsSource{Repo: "acme/gone", Paths: []string{"."}})
	env := docsSearchEnv(t, sources)

	out, got := searchFiles(
		t,
		env,
		searchInput{Query: lexicaltest.DocsMarker, Docs: true, Limit: 100},
	)
	if !slices.Equal(got, lexicaltest.DocsWant) {
		t.Errorf("files = %q, want %q", got, lexicaltest.DocsWant)
	}
	if !strings.HasPrefix(out.Note, "docs source acme/gone is left out: ") {
		t.Errorf("note = %q, want it to name acme/gone", out.Note)
	}
	if text := renderSearchText(out); !strings.HasPrefix(text, "note: docs source acme/gone") {
		t.Errorf("text form does not lead with the note:\n%s", text)
	}
}
