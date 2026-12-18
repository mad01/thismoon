package engine_test

// These tests run without sealtest on purpose. csl.GuardTestPath panics when
// a test resolves csl's state directory or config file outside the temp
// folder, so an engine path that ever reached either would fail here: that
// is the contract that the engine reads neither.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/engine"
)

// gitEnv keeps the fixtures' git off the user's own git config, which can
// sign commits or run hooks, and gives the commits an author.
var gitEnv = []string{
	"GIT_CONFIG_GLOBAL=" + os.DevNull,
	"GIT_CONFIG_NOSYSTEM=1",
	"GIT_AUTHOR_NAME=test",
	"GIT_AUTHOR_EMAIL=test@example.com",
	"GIT_COMMITTER_NAME=test",
	"GIT_COMMITTER_EMAIL=test@example.com",
}

// git runs git in dir, failing the test on error.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitEnv...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

// writeFile writes content to name under dir, creating its directories.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a git repo holding files, committed.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		writeFile(t, dir, name, content)
	}
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// fleet is two small repos and an engine over them.
type fleet struct {
	alpha, beta string
	indexDir    string
	eng         *engine.Engine
}

// newFleet makes the two repos and opens an engine over them, indexed when
// index is true. The word "needle" sits on three lines: two in acme/alpha,
// one in acme/beta.
func newFleet(t *testing.T, index bool) fleet {
	t.Helper()
	f := fleet{
		alpha: newRepo(t, map[string]string{
			"main.go":       "package main\n\nfunc needle() {}\n",
			"docs/notes.md": "a needle in the notes\n",
		}),
		beta: newRepo(t, map[string]string{
			"lib.go":    "package lib\n\n// needle here\nvar x = 1\n",
			"README.md": "haystack\n",
		}),
		indexDir: filepath.Join(t.TempDir(), "index"),
	}
	eng, err := engine.Open(engine.Options{
		IndexDir: f.indexDir,
		Repos: []engine.Repo{
			{Name: "acme/alpha", Path: f.alpha},
			{Name: "acme/beta", Path: f.beta},
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	f.eng = eng
	if index {
		if err := eng.Index(context.Background()); err != nil {
			t.Fatalf("Index: %v", err)
		}
	}
	return f
}

// hitFiles returns the matches as sorted "repo:file" strings.
func hitFiles(matches []engine.Match) []string {
	var got []string
	for _, m := range matches {
		got = append(got, m.Repo+":"+m.File)
	}
	slices.Sort(got)
	return got
}

func TestSearchFindsLine(t *testing.T) {
	f := newFleet(t, true)

	got, err := f.eng.Search(context.Background(), engine.SearchRequest{
		Query: "needle",
		Repo:  "alpha",
		File:  `main\.go`,
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	want := []engine.Match{{
		Repo:   "acme/alpha",
		File:   "main.go",
		Line:   3,
		Column: 6,
		Text:   "func needle() {}",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Search = %+v, want %+v", got, want)
	}
}

func TestSearchFilters(t *testing.T) {
	f := newFleet(t, true)

	tests := []struct {
		name string
		req  engine.SearchRequest
		want []string
	}{
		{
			name: "no filter",
			req:  engine.SearchRequest{Query: "needle"},
			want: []string{"acme/alpha:docs/notes.md", "acme/alpha:main.go", "acme/beta:lib.go"},
		},
		{
			name: "file filter",
			req:  engine.SearchRequest{Query: "needle", File: `\.go$`},
			want: []string{"acme/alpha:main.go", "acme/beta:lib.go"},
		},
		{
			name: "repo filter",
			req:  engine.SearchRequest{Query: "needle", Repo: "^acme/beta$"},
			want: []string{"acme/beta:lib.go"},
		},
		{
			name: "filter inside the query",
			req:  engine.SearchRequest{Query: `needle f:\.md$`},
			want: []string{"acme/alpha:docs/notes.md"},
		},
		{
			name: "case sensitive",
			req:  engine.SearchRequest{Query: "NEEDLE", CaseSensitive: true},
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.eng.Search(context.Background(), tt.req)
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if files := hitFiles(got); !slices.Equal(files, tt.want) {
				t.Errorf("Search(%+v) files = %v, want %v", tt.req, files, tt.want)
			}
		})
	}
}

func TestSearchSymbol(t *testing.T) {
	f := newFleet(t, true)

	got, err := f.eng.Search(context.Background(), engine.SearchRequest{Query: "sym:needle"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != 1 || got[0].File != "main.go" || got[0].Kind != "function" {
		t.Errorf("Search(sym:needle) = %+v, want one function match in main.go", got)
	}
}

func TestIndexRebuildsFromDisk(t *testing.T) {
	f := newFleet(t, true)
	// An uncommitted edit: the index reads the working tree.
	writeFile(t, f.alpha, "main.go", "package main\n\nfunc thread() {}\n")
	if err := f.eng.Index(context.Background()); err != nil {
		t.Fatalf("Index: %v", err)
	}

	for query, want := range map[string][]string{
		"needle": {"acme/alpha:docs/notes.md"},
		"thread": {"acme/alpha:main.go"},
	} {
		got, err := f.eng.Search(context.Background(), engine.SearchRequest{
			Query: query,
			Repo:  "alpha",
		})
		if err != nil {
			t.Fatalf("Search(%s): %v", query, err)
		}
		if files := hitFiles(got); !slices.Equal(files, want) {
			t.Errorf("Search(%s) after rebuild = %v, want %v", query, files, want)
		}
	}
}

func TestCount(t *testing.T) {
	f := newFleet(t, true)

	tests := []struct {
		name string
		req  engine.CountRequest
		want engine.CountResult
	}{
		{
			name: "total alone",
			req:  engine.CountRequest{Query: "needle"},
			want: engine.CountResult{Total: 3},
		},
		{
			name: "by repo",
			req:  engine.CountRequest{Query: "needle", GroupBy: engine.GroupByRepo},
			want: engine.CountResult{Total: 3, Groups: []engine.CountGroup{
				{Name: "acme/alpha", Count: 2},
				{Name: "acme/beta", Count: 1},
			}},
		},
		{
			name: "by language",
			req:  engine.CountRequest{Query: "needle", GroupBy: engine.GroupByLanguage},
			want: engine.CountResult{Total: 3, Groups: []engine.CountGroup{
				{Name: "Go", Count: 2},
				{Name: "Markdown", Count: 1},
			}},
		},
		{
			name: "repo filter",
			req: engine.CountRequest{
				Query:   "needle",
				Repo:    "beta",
				GroupBy: engine.GroupByRepo,
			},
			want: engine.CountResult{
				Total:  1,
				Groups: []engine.CountGroup{{Name: "acme/beta", Count: 1}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.eng.Count(context.Background(), tt.req)
			if err != nil {
				t.Fatalf("Count: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Count(%+v) = %+v, want %+v", tt.req, got, tt.want)
			}
		})
	}
}

func TestCountRefusesUnknownGroupBy(t *testing.T) {
	f := newFleet(t, true)

	_, err := f.eng.Count(context.Background(), engine.CountRequest{
		Query:   "needle",
		GroupBy: "owner",
	})
	if err == nil {
		t.Fatal("Count with GroupBy owner succeeded, want an error")
	}
}

// openEngine opens an engine over repos on indexDir, failing the test on
// error.
func openEngine(t *testing.T, indexDir string, repos ...engine.Repo) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(engine.Options{IndexDir: indexDir, Repos: repos})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return eng
}

// assertScoped fails unless query finds and counts matches in want alone,
// its matching files sorted as "repo:file", and total matches in all.
func assertScoped(t *testing.T, eng *engine.Engine, query string, want []string, total int) {
	t.Helper()
	ctx := context.Background()
	got, err := eng.Search(ctx, engine.SearchRequest{Query: query})
	if err != nil {
		t.Fatalf("Search(%s): %v", query, err)
	}
	if files := hitFiles(got); !slices.Equal(files, want) {
		t.Errorf("Search(%s) files = %v, want %v", query, files, want)
	}
	count, err := eng.Count(ctx, engine.CountRequest{Query: query})
	if err != nil {
		t.Fatalf("Count(%s): %v", query, err)
	}
	if count.Total != total {
		t.Errorf("Count(%s) total = %d, want %d", query, count.Total, total)
	}
}

// TestKeepsToOwnRepos: an index dir that holds a repo the engine does not
// name, as after the repo left Options.Repos, gives no match and no count
// for it. The shards stay; the engine only looks past them.
func TestKeepsToOwnRepos(t *testing.T) {
	f := newFleet(t, true)
	alphaOnly := openEngine(t, f.indexDir, engine.Repo{Name: "acme/alpha", Path: f.alpha})

	assertScoped(t, alphaOnly, "needle",
		[]string{"acme/alpha:docs/notes.md", "acme/alpha:main.go"}, 2)
	// Asking for the dropped repo by name finds nothing either.
	assertScoped(t, alphaOnly, "needle repo:beta", nil, 0)

	count, err := alphaOnly.Count(context.Background(), engine.CountRequest{
		Query:   "needle",
		GroupBy: engine.GroupByRepo,
	})
	if err != nil {
		t.Fatalf("Count by repo: %v", err)
	}
	want := engine.CountResult{
		Total:  2,
		Groups: []engine.CountGroup{{Name: "acme/alpha", Count: 2}},
	}
	if !reflect.DeepEqual(count, want) {
		t.Errorf("Count by repo = %+v, want %+v", count, want)
	}

	// An engine that names no repo has nothing in scope.
	assertScoped(t, openEngine(t, f.indexDir), "needle", nil, 0)
}

// TestRepoScopeIsExact: a repo name matches itself alone. Its dot is no
// wildcard, and the name is anchored at both ends.
func TestRepoScopeIsExact(t *testing.T) {
	indexDir := filepath.Join(t.TempDir(), "index")
	own := engine.Repo{Name: "acme/a.b", Path: newRepo(t, map[string]string{"a.go": "// needle\n"})}
	all := openEngine(t, indexDir,
		own,
		engine.Repo{Name: "acme/axb", Path: newRepo(t, map[string]string{"x.go": "// needle\n"})},
		engine.Repo{Name: "acme/a.bc", Path: newRepo(t, map[string]string{"c.go": "// needle\n"})},
		engine.Repo{Name: "x/acme/a.b", Path: newRepo(t, map[string]string{"p.go": "// needle\n"})},
	)
	if err := all.Index(context.Background()); err != nil {
		t.Fatalf("Index: %v", err)
	}

	assertScoped(t, openEngine(t, indexDir, own), "needle", []string{"acme/a.b:a.go"}, 1)
}

// TestQueryCannotLeaveScope: a query that closes a group early, or ORs in
// another repo, still matches only in the engine's repos, or is refused.
func TestQueryCannotLeaveScope(t *testing.T) {
	f := newFleet(t, true)
	alphaOnly := openEngine(t, f.indexDir, engine.Repo{Name: "acme/alpha", Path: f.alpha})
	ctx := context.Background()

	for _, query := range []string{"needle ) or ( needle", "needle or repo:beta", "repo:beta"} {
		got, err := alphaOnly.Search(ctx, engine.SearchRequest{Query: query})
		if errors.Is(err, engine.ErrInvalidQuery) {
			continue
		}
		if err != nil {
			t.Errorf("Search(%s): %v", query, err)
			continue
		}
		for _, m := range got {
			if m.Repo != "acme/alpha" {
				t.Errorf(
					"Search(%s) matched %s:%s outside the engine's repos",
					query,
					m.Repo,
					m.File,
				)
			}
		}
		count, err := alphaOnly.Count(ctx, engine.CountRequest{
			Query:   query,
			GroupBy: engine.GroupByRepo,
		})
		if err != nil {
			t.Errorf("Count(%s): %v", query, err)
			continue
		}
		for _, g := range count.Groups {
			if g.Name != "acme/alpha" {
				t.Errorf(
					"Count(%s) counted %d in %s outside the engine's repos",
					query,
					g.Count,
					g.Name,
				)
			}
		}
	}
}

func TestRead(t *testing.T) {
	f := newFleet(t, false)

	got, err := f.eng.Read(engine.ReadRequest{
		Repo:      "acme/beta",
		File:      "lib.go",
		StartLine: 2,
		EndLine:   3,
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := engine.ReadResult{
		Repo:       "acme/beta",
		File:       "lib.go",
		Lines:      []engine.Line{{Number: 2, Text: ""}, {Number: 3, Text: "// needle here"}},
		TotalLines: 4,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Read = %+v, want %+v", got, want)
	}

	got, err = f.eng.Read(engine.ReadRequest{Repo: "acme/beta", File: "lib.go", StartLine: 4})
	if err != nil {
		t.Fatalf("Read open end: %v", err)
	}
	if !reflect.DeepEqual(got.Lines, []engine.Line{{Number: 4, Text: "var x = 1"}}) {
		t.Errorf("Read from line 4 = %+v, want line 4 alone", got.Lines)
	}
}

func TestReadRefuses(t *testing.T) {
	f := newFleet(t, false)
	// A real file outside acme/alpha's root: beta's lib.go, one level up.
	escape := filepath.Join("..", filepath.Base(f.beta), "lib.go")

	tests := []struct {
		name string
		req  engine.ReadRequest
	}{
		{"escape with ..", engine.ReadRequest{Repo: "acme/alpha", File: escape}},
		{"absolute path", engine.ReadRequest{Repo: "acme/alpha", File: f.beta + "/lib.go"}},
		{"unknown repo", engine.ReadRequest{Repo: "acme/nope", File: "main.go"}},
		{"missing file", engine.ReadRequest{Repo: "acme/alpha", File: "nope.go"}},
		{"no file", engine.ReadRequest{Repo: "acme/alpha"}},
		{
			"start after end",
			engine.ReadRequest{Repo: "acme/alpha", File: "main.go", StartLine: 3, EndLine: 2},
		},
		{"negative line", engine.ReadRequest{Repo: "acme/alpha", File: "main.go", StartLine: -1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := f.eng.Read(tt.req); err == nil {
				t.Errorf("Read(%+v) = %+v, want an error", tt.req, got)
			}
		})
	}
}

func TestSearchBeforeIndex(t *testing.T) {
	// An index dir that does not exist yet, and one an Index over no repos
	// left empty.
	unbuilt := newFleet(t, false).eng
	empty, err := engine.Open(engine.Options{IndexDir: filepath.Join(t.TempDir(), "index")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := empty.Index(context.Background()); err != nil {
		t.Fatalf("Index over no repos: %v", err)
	}

	for name, eng := range map[string]*engine.Engine{"no dir": unbuilt, "empty dir": empty} {
		t.Run(name, func(t *testing.T) {
			_, err := eng.Search(context.Background(), engine.SearchRequest{Query: "needle"})
			assertNotIndexed(t, "Search", err)
			_, err = eng.Count(context.Background(), engine.CountRequest{Query: "needle"})
			assertNotIndexed(t, "Count", err)
		})
	}
}

// assertNotIndexed fails unless err is ErrNotIndexed with no csl CLI hint in
// its text: an importer has no csl command to run.
func assertNotIndexed(t *testing.T, call string, err error) {
	t.Helper()
	if !errors.Is(err, engine.ErrNotIndexed) {
		t.Fatalf("%s error = %v, want ErrNotIndexed", call, err)
	}
	if strings.Contains(err.Error(), "csl ") {
		t.Errorf("%s error %q names a csl command", call, err)
	}
}

func TestInvalidQuery(t *testing.T) {
	f := newFleet(t, true)

	for _, query := range []string{"", "  ", "needle("} {
		_, err := f.eng.Search(context.Background(), engine.SearchRequest{Query: query})
		if !errors.Is(err, engine.ErrInvalidQuery) {
			t.Errorf("Search(%q) error = %v, want ErrInvalidQuery", query, err)
		} else if strings.Contains(err.Error(), "csl ") {
			t.Errorf("Search(%q) error %q names a csl command", query, err)
		}
		_, err = f.eng.Count(context.Background(), engine.CountRequest{Query: query})
		if !errors.Is(err, engine.ErrInvalidQuery) {
			t.Errorf("Count(%q) error = %v, want ErrInvalidQuery", query, err)
		}
	}
}

func TestOpenValidates(t *testing.T) {
	dir := t.TempDir()
	repo := engine.Repo{Name: "acme/alpha", Path: dir}

	tests := []struct {
		name    string
		opts    engine.Options
		wantErr bool
	}{
		{"valid", engine.Options{IndexDir: dir, Repos: []engine.Repo{repo}}, false},
		{"no repos", engine.Options{IndexDir: dir}, false},
		{"no index dir", engine.Options{Repos: []engine.Repo{repo}}, true},
		{"relative index dir", engine.Options{IndexDir: "index"}, true},
		{
			"repo with no name",
			engine.Options{IndexDir: dir, Repos: []engine.Repo{{Path: dir}}},
			true,
		},
		{
			"relative repo path",
			engine.Options{
				IndexDir: dir,
				Repos:    []engine.Repo{{Name: "acme/alpha", Path: "alpha"}},
			},
			true,
		},
		{
			"duplicate name",
			engine.Options{IndexDir: dir, Repos: []engine.Repo{repo, repo}},
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := engine.Open(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Errorf("Open(%+v) error = %v, want error %v", tt.opts, err, tt.wantErr)
			}
		})
	}
}

func TestIndexRefusesMissingRepo(t *testing.T) {
	eng, err := engine.Open(engine.Options{
		IndexDir: filepath.Join(t.TempDir(), "index"),
		Repos:    []engine.Repo{{Name: "acme/gone", Path: filepath.Join(t.TempDir(), "gone")}},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := eng.Index(context.Background()); err == nil {
		t.Error("Index over a missing repo path succeeded, want an error")
	}
}

func TestIndexStopsOnDoneContext(t *testing.T) {
	f := newFleet(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := f.eng.Index(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Index with a done context = %v, want context.Canceled", err)
	}
}
