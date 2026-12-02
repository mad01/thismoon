package search

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/cslignore"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// setupTestRepo creates a temp directory with a known file structure and
// returns the repo path and a cleanup function.
func setupTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	files := map[string]string{
		"main.go":        "package main\nfunc Hello() string { return \"hello\" }\n",
		"util/helper.go": "package util\nfunc Add(a, b int) int { return a + b }\n",
		"README.md":      "# Test Repo\nSome documentation\n",
	}
	for rel, content := range files {
		abs := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(abs), err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	return dir
}

// TestIndexRepoHonorsCslIgnore verifies .cslignore keeps matched files out of
// the lexical index.
func TestIndexRepoHonorsCslIgnore(t *testing.T) {
	repoPath := setupTestRepo(t)
	if err := os.WriteFile(filepath.Join(repoPath, ".cslignore"), []byte("util/\n"), 0o644); err != nil {
		t.Fatalf("write .cslignore: %v", err)
	}
	indexDir, _, repoNames := indexTestRepo(t, repoPath)
	ctx := context.Background()

	matches, err := Search(ctx, indexDir, SearchOptions{Pattern: "Hello", Limit: 50}, repoNames)
	if err != nil {
		t.Fatalf("Search kept file: %v", err)
	}
	if len(matches) == 0 {
		t.Fatal("main.go not indexed; expected a match for Hello")
	}

	matches, err = Search(ctx, indexDir, SearchOptions{Pattern: "Add", Limit: 50}, repoNames)
	if err != nil {
		t.Fatalf("Search ignored file: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("util/helper.go indexed despite .cslignore: %v matches", len(matches))
	}
}

// indexTestRepo indexes the test repo into a temp index directory and returns
// the index dir, the repo, and the repoNames map used by Search.
func indexTestRepo(
	t *testing.T,
	repoPath string,
) (indexDir string, repo finder.Repo, repoNames map[string]string) {
	t.Helper()
	indexDir = t.TempDir()
	repo = finder.Repo{Name: "test/repo", Path: repoPath}
	if err := IndexRepo(indexDir, repo, nil); err != nil {
		t.Fatalf("IndexRepo: %v", err)
	}
	repoNames = map[string]string{repo.Name: repo.Path}
	return indexDir, repo, repoNames
}

// ---------- IndexRepo ----------

func TestIndexRepo(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir := t.TempDir()
	repo := finder.Repo{Name: "test/repo", Path: repoPath}

	if err := IndexRepo(indexDir, repo, nil); err != nil {
		t.Fatalf("IndexRepo returned error: %v", err)
	}

	// Verify shard files exist.
	entries, err := os.ReadDir(indexDir)
	if err != nil {
		t.Fatalf("read index dir: %v", err)
	}

	var shards int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".zoekt") {
			shards++
		}
	}
	if shards == 0 {
		t.Fatalf("expected .zoekt shard files in %s, found none", indexDir)
	}
}

// TestIndexRepoFilesTakesTheSharedSizeLimit pins the lexical index to
// kit/cslignore's SizeMax, the limit belt's large-read guard reads to pass
// a file csl leaves out: a file of exactly SizeMax bytes goes to the index,
// and one byte more does not.
func TestIndexRepoFilesTakesTheSharedSizeLimit(t *testing.T) {
	root := t.TempDir()
	at := strings.Repeat("x\n", cslignore.SizeMax/2)
	for name, content := range map[string]string{"at.txt": at, "over.txt": at + "x"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := IndexRepoFiles(t.TempDir(), finder.Repo{Name: "test/size", Path: root}, nil)
	if err != nil {
		t.Fatalf("IndexRepoFiles: %v", err)
	}
	indexed := make(map[string]bool, len(files))
	for _, f := range files {
		indexed[f.Rel] = true
	}
	if !indexed["at.txt"] || indexed["over.txt"] {
		t.Errorf(
			"indexed %v, want at.txt (SizeMax bytes) and not over.txt (one byte more)",
			indexed,
		)
	}
}

func TestIndexRepo_EmptyDir(t *testing.T) {
	repoPath := t.TempDir()
	indexDir := t.TempDir()
	repo := finder.Repo{Name: "test/empty", Path: repoPath}

	// Indexing an empty directory should not error.
	if err := IndexRepo(indexDir, repo, nil); err != nil {
		t.Fatalf("IndexRepo on empty dir returned error: %v", err)
	}
}

// ---------- IndexRepos ----------

func TestIndexRepos(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir := t.TempDir()

	repos := []finder.Repo{
		{Name: "test/repo", Path: repoPath},
	}

	var called int
	progress := func(i, total int, repo finder.Repo) {
		called++
	}

	if err := IndexRepos(indexDir, repos, nil, progress); err != nil {
		t.Fatalf("IndexRepos: %v", err)
	}
	if called != 1 {
		t.Fatalf("expected progress called 1 time, got %d", called)
	}
}

func TestIndexRepos_NilProgress(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir := t.TempDir()
	repos := []finder.Repo{{Name: "test/repo", Path: repoPath}}

	if err := IndexRepos(indexDir, repos, nil, nil); err != nil {
		t.Fatalf("IndexRepos with nil progress: %v", err)
	}
}

// ---------- Search ----------

func TestSearch(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir, _, repoNames := indexTestRepo(t, repoPath)
	ctx := context.Background()

	tests := []struct {
		name    string
		pattern string
		wantMin int // minimum expected match count
		checkFn func(t *testing.T, matches []Match)
	}{
		{
			name:    "simple function name",
			pattern: "Hello",
			wantMin: 1,
			checkFn: func(t *testing.T, matches []Match) {
				t.Helper()
				m := matches[0]
				if m.Repo != "test/repo" {
					t.Errorf("Repo = %q, want %q", m.Repo, "test/repo")
				}
				if m.File != "main.go" {
					t.Errorf("File = %q, want %q", m.File, "main.go")
				}
				if !strings.Contains(m.Text, "Hello") {
					t.Errorf("Text = %q, should contain %q", m.Text, "Hello")
				}
			},
		},
		{
			name:    "function signature in subdirectory",
			pattern: "func Add",
			wantMin: 1,
			checkFn: func(t *testing.T, matches []Match) {
				t.Helper()
				m := matches[0]
				if m.File != "util/helper.go" {
					t.Errorf("File = %q, want %q", m.File, "util/helper.go")
				}
				if m.Line < 1 {
					t.Errorf("Line = %d, want >= 1", m.Line)
				}
			},
		},
		{
			name:    "documentation content",
			pattern: "documentation",
			wantMin: 1,
			checkFn: func(t *testing.T, matches []Match) {
				t.Helper()
				m := matches[0]
				if m.File != "README.md" {
					t.Errorf("File = %q, want %q", m.File, "README.md")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := SearchOptions{Pattern: tc.pattern, Limit: 50}
			matches, err := Search(ctx, indexDir, opts, repoNames)
			if err != nil {
				t.Fatalf("Search(%q): %v", tc.pattern, err)
			}
			if len(matches) < tc.wantMin {
				t.Fatalf(
					"Search(%q) returned %d matches, want >= %d",
					tc.pattern,
					len(matches),
					tc.wantMin,
				)
			}
			if tc.checkFn != nil {
				tc.checkFn(t, matches)
			}
		})
	}
}

func TestSearch_WithFilters(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir, _, repoNames := indexTestRepo(t, repoPath)
	ctx := context.Background()

	tests := []struct {
		name      string
		opts      SearchOptions
		wantMin   int
		wantMax   int // -1 means no upper bound
		checkFile string
	}{
		{
			name: "lang:go filters to Go files only",
			opts: SearchOptions{
				Pattern: "func",
				Lang:    "go",
				Limit:   50,
			},
			wantMin: 1,
			wantMax: -1,
		},
		{
			name: "file filter to helper.go",
			opts: SearchOptions{
				Pattern:    "func",
				FileFilter: "helper",
				Limit:      50,
			},
			wantMin:   1,
			wantMax:   -1,
			checkFile: "util/helper.go",
		},
		{
			name: "repo filter matches test/repo",
			opts: SearchOptions{
				Pattern:    "Hello",
				RepoFilter: "test/repo",
				Limit:      50,
			},
			wantMin: 1,
			wantMax: -1,
		},
		{
			name: "repo filter excludes nonexistent repo",
			opts: SearchOptions{
				Pattern:    "Hello",
				RepoFilter: "other/nonexistent",
				Limit:      50,
			},
			wantMin: 0,
			wantMax: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			matches, err := Search(ctx, indexDir, tc.opts, repoNames)
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if len(matches) < tc.wantMin {
				t.Errorf("got %d matches, want >= %d", len(matches), tc.wantMin)
			}
			if tc.wantMax >= 0 && len(matches) > tc.wantMax {
				t.Errorf("got %d matches, want <= %d", len(matches), tc.wantMax)
			}
			if tc.checkFile != "" {
				for _, m := range matches {
					if m.File != tc.checkFile {
						t.Errorf("File = %q, want only %q", m.File, tc.checkFile)
					}
				}
			}
		})
	}
}

func TestSearch_NoResults(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir, _, repoNames := indexTestRepo(t, repoPath)

	matches, err := Search(context.Background(), indexDir, SearchOptions{
		Pattern: "xyznonexistent42",
		Limit:   50,
	}, repoNames)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(matches) != 0 {
		t.Errorf("expected 0 matches for nonsense pattern, got %d", len(matches))
	}
}

// TestSearch_OffsetPaginates verifies that Offset skips ranked files so
// successive pages partition the results without overlap or gaps.
func TestSearch_OffsetPaginates(t *testing.T) {
	dir := t.TempDir()
	// Three files that each match the same needle, one match line apiece so the
	// file count equals the match count.
	for _, name := range []string{"a.go", "b.go", "c.go"} {
		content := "package p\n// needle marker\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	indexDir := t.TempDir()
	repo := finder.Repo{Name: "test/repo", Path: dir}
	if err := IndexRepo(indexDir, repo, nil); err != nil {
		t.Fatalf("IndexRepo: %v", err)
	}
	repoNames := map[string]string{repo.Name: repo.Path}
	ctx := context.Background()

	fileOf := func(opts SearchOptions) []string {
		t.Helper()
		matches, err := Search(ctx, indexDir, opts, repoNames)
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		files := make([]string, len(matches))
		for i, m := range matches {
			files[i] = m.File
		}
		return files
	}

	page1 := fileOf(SearchOptions{Pattern: "needle", Limit: 2, Offset: 0})
	if len(page1) != 2 {
		t.Fatalf("page1 = %v, want 2 files", page1)
	}
	page2 := fileOf(SearchOptions{Pattern: "needle", Limit: 2, Offset: 2})
	if len(page2) != 1 {
		t.Fatalf("page2 = %v, want 1 file", page2)
	}

	seen := map[string]int{}
	for _, f := range append(append([]string{}, page1...), page2...) {
		seen[f]++
	}
	if len(seen) != 3 {
		t.Fatalf("pages covered %d distinct files, want 3: %v", len(seen), seen)
	}
	for f, n := range seen {
		if n != 1 {
			t.Errorf("file %q appeared %d times across pages, want once", f, n)
		}
	}

	// An offset past the end yields nothing.
	if beyond := fileOf(SearchOptions{Pattern: "needle", Limit: 2, Offset: 3}); len(beyond) != 0 {
		t.Errorf("offset past end = %v, want empty", beyond)
	}

	// Two pages must compose into the single-page result for the same span:
	// page(0,2) ++ page(2,2) == page(0,4). This is the property that broke when
	// the match caps scaled with offset+limit (each page ranked a different set).
	whole := fileOf(SearchOptions{Pattern: "needle", Limit: 4, Offset: 0})
	composed := append(append([]string{}, page1...), page2...)
	if len(whole) != len(composed) {
		t.Fatalf("composed pages = %v, single page = %v; lengths differ", composed, whole)
	}
	for i := range whole {
		if whole[i] != composed[i] {
			t.Errorf("position %d: single page %q, composed %q", i, whole[i], composed[i])
		}
	}
}

// ---------- Count ----------

func TestCount(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir, _, _ := indexTestRepo(t, repoPath)
	ctx := context.Background()

	tests := []struct {
		name        string
		opts        CountOptions
		wantTotalGe int // total >= this
		checkGroups func(t *testing.T, results []CountResult)
	}{
		{
			name: "basic count",
			opts: CountOptions{
				Pattern: "func",
			},
			wantTotalGe: 2, // Hello and Add
		},
		{
			name: "group by repo",
			opts: CountOptions{
				Pattern: "func",
				GroupBy: "repo",
			},
			wantTotalGe: 2,
			checkGroups: func(t *testing.T, results []CountResult) {
				t.Helper()
				if len(results) == 0 {
					t.Fatal("expected at least 1 group")
				}
				found := false
				for _, r := range results {
					if r.Group == "test/repo" {
						found = true
						if r.Count < 2 {
							t.Errorf("group %q count = %d, want >= 2", r.Group, r.Count)
						}
					}
				}
				if !found {
					t.Error("did not find group test/repo")
				}
			},
		},
		{
			name: "group by language",
			opts: CountOptions{
				Pattern: "func",
				GroupBy: "language",
			},
			wantTotalGe: 2,
			checkGroups: func(t *testing.T, results []CountResult) {
				t.Helper()
				found := false
				for _, r := range results {
					if strings.EqualFold(r.Group, "go") {
						found = true
					}
				}
				if !found {
					t.Errorf("expected a Go language group, got: %+v", results)
				}
			},
		},
		{
			name: "count with lang filter",
			opts: CountOptions{
				Pattern: "func",
				Lang:    "go",
			},
			wantTotalGe: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			results, total, err := Count(ctx, indexDir, tc.opts)
			if err != nil {
				t.Fatalf("Count: %v", err)
			}
			if total < tc.wantTotalGe {
				t.Errorf("total = %d, want >= %d", total, tc.wantTotalGe)
			}
			if tc.checkGroups != nil {
				tc.checkGroups(t, results)
			}
		})
	}
}

// ---------- ValidateQuery ----------

func TestValidateQuery(t *testing.T) {
	tests := []struct {
		name      string
		pattern   string
		wantValid bool
		wantHint  string // substring expected in Hint, empty means no check
		wantError string // substring expected in Error, empty means no check
	}{
		{
			name:      "simple valid query",
			pattern:   "Hello",
			wantValid: true,
		},
		{
			name:      "valid regex",
			pattern:   "func\\s+\\w+",
			wantValid: true,
		},
		{
			name:      "valid query with filters",
			pattern:   "func lang:go",
			wantValid: true,
		},
		{
			name:      "invalid regex unmatched paren",
			pattern:   "func (Walk",
			wantValid: false,
			wantHint:  "Escape special regex",
		},
		{
			name:      "valid boolean query",
			pattern:   "Hello OR Add",
			wantValid: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := ValidateQuery(tc.pattern)
			if info.Valid != tc.wantValid {
				t.Errorf(
					"Valid = %v, want %v (Error: %q, Hint: %q)",
					info.Valid,
					tc.wantValid,
					info.Error,
					info.Hint,
				)
			}
			if tc.wantValid && info.Parsed == "" {
				t.Error("expected non-empty Parsed for valid query")
			}
			if !tc.wantValid && info.Error == "" {
				t.Error("expected non-empty Error for invalid query")
			}
			if tc.wantHint != "" && !strings.Contains(info.Hint, tc.wantHint) {
				t.Errorf("Hint = %q, want substring %q", info.Hint, tc.wantHint)
			}
			if tc.wantError != "" && !strings.Contains(info.Error, tc.wantError) {
				t.Errorf("Error = %q, want substring %q", info.Error, tc.wantError)
			}
		})
	}
}

// ---------- Re-index ----------

func TestReindex_PicksUpChanges(t *testing.T) {
	repoPath := setupTestRepo(t)
	indexDir, repo, repoNames := indexTestRepo(t, repoPath)
	ctx := context.Background()

	// Verify the original content is searchable.
	matches, err := Search(ctx, indexDir, SearchOptions{Pattern: "Hello", Limit: 50}, repoNames)
	if err != nil {
		t.Fatalf("initial Search: %v", err)
	}
	if len(matches) == 0 {
		t.Fatal("expected matches for Hello before re-index")
	}

	// Modify main.go with new content.
	newContent := "package main\nfunc Goodbye() string { return \"goodbye\" }\n"
	if err := os.WriteFile(filepath.Join(repoPath, "main.go"), []byte(newContent), 0o644); err != nil {
		t.Fatalf("write updated main.go: %v", err)
	}

	// Re-index.
	if err := IndexRepo(indexDir, repo, nil); err != nil {
		t.Fatalf("re-IndexRepo: %v", err)
	}

	// New content should be found.
	matches, err = Search(ctx, indexDir, SearchOptions{Pattern: "Goodbye", Limit: 50}, repoNames)
	if err != nil {
		t.Fatalf("Search after re-index: %v", err)
	}
	if len(matches) == 0 {
		t.Fatal("expected matches for Goodbye after re-index, got 0")
	}
	if !strings.Contains(matches[0].Text, "Goodbye") {
		t.Errorf("match text = %q, want to contain Goodbye", matches[0].Text)
	}
}

// ---------- buildQueryString (internal) ----------

func TestBuildQueryString(t *testing.T) {
	tests := []struct {
		name string
		opts SearchOptions
		want string
	}{
		{
			name: "pattern only",
			opts: SearchOptions{Pattern: "Hello"},
			want: "Hello",
		},
		{
			name: "all filters",
			opts: SearchOptions{
				Pattern:       "func",
				RepoFilter:    "test/repo",
				FileFilter:    "main",
				Lang:          "go",
				CaseSensitive: true,
			},
			want: "func repo:test/repo file:main lang:go case:yes",
		},
		{
			name: "partial filters",
			opts: SearchOptions{
				Pattern: "foo",
				Lang:    "python",
			},
			want: "foo lang:python",
		},
		{
			name: "scope",
			opts: SearchOptions{
				Pattern:    "a or b",
				Scope:      "repo:^x/y$",
				FileFilter: "main",
			},
			want: "( a or b ) ( repo:^x/y$ ) file:main",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildQueryString(tc.opts)
			if got != tc.want {
				t.Errorf("BuildQueryString() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestScopedPatternKeepsThePattern pins that wrapping a pattern for a scope
// leaves its meaning alone: for a pattern with no top-level or, the scoped
// query parses to the same tree as the scope written after the pattern, so
// a sym: prefix, a phrase, a negation, a group and an inline case: work as
// they do unscoped. A top-level or stays inside its group, where written
// after the pattern the scope would bind to its last branch only.
func TestScopedPatternKeepsThePattern(t *testing.T) {
	const scope = "repo:^x/y$"
	for _, pattern := range []string{
		"sym:Walk",
		`"exact phrase"`,
		"foo -test",
		"(a or b) c",
		"Foo case:yes",
		`func\(`,
	} {
		scoped := ValidateQuery(BuildQueryString(SearchOptions{Pattern: pattern, Scope: scope}))
		after := ValidateQuery(pattern + " " + scope)
		if !scoped.Valid || scoped.Parsed != after.Parsed {
			t.Errorf("%q: scoped parse %+v, want %s", pattern, scoped, after.Parsed)
		}
	}
	scoped := ValidateQuery(BuildQueryString(SearchOptions{Pattern: "a or b", Scope: scope}))
	want := `(and (or file_substr:"a" content_substr:"a" file_substr:"b" content_substr:"b") repo:^x/y$)`
	if scoped.Parsed != want {
		t.Errorf("a or b: scoped parse %s, want %s", scoped.Parsed, want)
	}
}

// TestCountKeepsToScope: a count with a scope counts only the matches the
// scope lets through, and sends the same scoped pattern a search does, so
// the daemon receives the scope inside the pattern.
func TestCountKeepsToScope(t *testing.T) {
	indexDir, _, _ := indexTestRepo(t, setupTestRepo(t))
	ctx := context.Background()

	_, all, err := Count(ctx, indexDir, CountOptions{Pattern: "func"})
	if err != nil || all < 2 {
		t.Fatalf("Count func = %d, %v; want Hello and Add", all, err)
	}
	opts := CountOptions{Pattern: "func", Scope: `file:^main\.go$`}
	if _, n, err := Count(ctx, indexDir, opts); err != nil || n != 1 {
		t.Errorf("Count func in main.go = %d, %v; want 1", n, err)
	}

	find := SearchOptions{Pattern: "a or b", Scope: "repo:^x/y$"}
	count := CountOptions{Pattern: find.Pattern, Scope: find.Scope}
	if got, want := count.ScopedPattern(), find.ScopedPattern(); got != want {
		t.Errorf("count ScopedPattern = %q, want the search's %q", got, want)
	}
}

// ---------- Benchmarks ----------

func BenchmarkIndexRepo(b *testing.B) {
	dir := b.TempDir()
	// Create N files to index.
	for i := range 50 {
		name := filepath.Join(dir, "pkg", stringFromInt(i)+".go")
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			b.Fatal(err)
		}
		content := "package pkg\n\nfunc Func" + stringFromInt(
			i,
		) + "() int { return " + stringFromInt(
			i,
		) + " }\n"
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
	}

	repo := finder.Repo{Name: "bench/repo", Path: dir}

	b.ResetTimer()
	for range b.N {
		indexDir := b.TempDir()
		if err := IndexRepo(indexDir, repo, nil); err != nil {
			b.Fatalf("IndexRepo: %v", err)
		}
	}
}

func BenchmarkSearch(b *testing.B) {
	dir := b.TempDir()
	for i := range 50 {
		name := filepath.Join(dir, "pkg", stringFromInt(i)+".go")
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			b.Fatal(err)
		}
		content := "package pkg\n\nfunc Compute" + stringFromInt(
			i,
		) + "(x int) int { return x * " + stringFromInt(
			i,
		) + " }\n"
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
	}

	indexDir := b.TempDir()
	repo := finder.Repo{Name: "bench/repo", Path: dir}
	if err := IndexRepo(indexDir, repo, nil); err != nil {
		b.Fatalf("IndexRepo: %v", err)
	}
	repoNames := map[string]string{repo.Name: repo.Path}
	ctx := context.Background()

	b.ResetTimer()
	for range b.N {
		_, err := Search(ctx, indexDir, SearchOptions{Pattern: "Compute", Limit: 50}, repoNames)
		if err != nil {
			b.Fatalf("Search: %v", err)
		}
	}
}

// stringFromInt is a small helper to avoid importing strconv for benchmarks.
func stringFromInt(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

// ---------- Symbols ----------

// TestSearch_SymbolQuery pins the symbol index: a sym: query returns the
// definition line of a function carrying its kind, a plain query for the same
// name still works, and the file defining the name ranks above a file that
// only calls it.
func TestSearch_SymbolQuery(t *testing.T) {
	indexDir, repoNames := indexSymbolFixture(t)
	ctx := context.Background()

	matches, err := Search(ctx, indexDir, SearchOptions{
		Pattern:    "sym:Hello",
		OutputMode: "content",
		Limit:      50,
	}, repoNames)
	if err != nil {
		t.Fatalf("Search sym:Hello: %v", err)
	}
	byFile := map[string]Match{}
	for _, m := range matches {
		byFile[m.File] = m
	}
	if _, ok := byFile["caller.go"]; ok {
		t.Errorf("sym:Hello matched the call site in caller.go: %+v", matches)
	}
	fn, ok := byFile["main.go"]
	if !ok {
		t.Fatalf("sym:Hello did not match main.go: %+v", matches)
	}
	if fn.Line != 4 || fn.Kind != "function" || fn.Parent != "" {
		t.Errorf(
			"main.go hit = line %d kind %q parent %q, want line 4 function",
			fn.Line,
			fn.Kind,
			fn.Parent,
		)
	}
	method, ok := byFile["point.go"]
	if !ok {
		t.Fatalf("sym:Hello did not match the method in point.go: %+v", matches)
	}
	if method.Line != 5 || method.Kind != "method" || method.Parent != "Point" {
		t.Errorf(
			"point.go hit = line %d kind %q parent %q, want line 5 method Point",
			method.Line,
			method.Kind,
			method.Parent,
		)
	}

	// A plain query still matches every occurrence, with no kind attached,
	// and ranks the defining file first.
	plain, err := Search(ctx, indexDir, SearchOptions{Pattern: "Hello", Limit: 50}, repoNames)
	if err != nil {
		t.Fatalf("Search Hello: %v", err)
	}
	seen := map[string]bool{}
	for _, m := range plain {
		seen[m.File] = true
		if m.Kind != "" {
			t.Errorf("plain query carried kind %q on %s:%d", m.Kind, m.File, m.Line)
		}
	}
	if !seen["caller.go"] || !seen["main.go"] {
		t.Errorf("plain query files = %v, want main.go and caller.go", seen)
	}
	if plain[0].File == "caller.go" {
		t.Errorf("plain query ranked the call site first: %+v", plain)
	}
}

// indexSymbolFixture indexes a repo with a function Hello, a struct Point
// with a method Hello, and a caller that only uses Hello, and returns the
// index dir and repo names Search takes.
func indexSymbolFixture(t *testing.T) (indexDir string, repoNames map[string]string) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"main.go":   "package main\n\n// Hello greets.\nfunc Hello() string { return \"hello\" }\n",
		"caller.go": "package main\n\nfunc use() { _ = Hello(); _ = Hello() }\n",
		"point.go":  "package main\n\ntype Point struct{ X int }\n\nfunc (p *Point) Hello() string { return \"\" }\n",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	indexDir, _, repoNames = indexTestRepo(t, dir)
	return indexDir, repoNames
}

// symbolHit is the part of a match the alternation test compares.
type symbolHit struct {
	File   string
	Line   int
	Kind   string
	Parent string
}

// symbolHits projects matches onto symbolHit, ordered by file then line so
// the comparison does not depend on ranking.
func symbolHits(matches []Match) []symbolHit {
	hits := make([]symbolHit, 0, len(matches))
	for _, m := range matches {
		hits = append(hits, symbolHit{File: m.File, Line: m.Line, Kind: m.Kind, Parent: m.Parent})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].File != hits[j].File {
			return hits[i].File < hits[j].File
		}
		return hits[i].Line < hits[j].Line
	})
	return hits
}

// TestSearch_SymbolAlternation: sym:Hello|Point returns every definition of
// either name with its kind and parent, exactly as sym:Hello or sym:Point
// does, instead of failing with zoekt's "found *index.orMatchTree inside
// query.Symbol". The shape csl cannot split is refused before zoekt sees it.
func TestSearch_SymbolAlternation(t *testing.T) {
	indexDir, repoNames := indexSymbolFixture(t)
	ctx := context.Background()
	hello := symbolHit{File: "main.go", Line: 4, Kind: "function"}
	point := symbolHit{File: "point.go", Line: 3, Kind: "struct"}
	method := symbolHit{File: "point.go", Line: 5, Kind: "method", Parent: "Point"}
	greets := symbolHit{File: "main.go", Line: 3} // the content hit of the AND term

	tests := []struct {
		query string
		want  []symbolHit
	}{
		{"sym:Hello|Point", []symbolHit{hello, point, method}},
		{"sym:(Hello|Point)", []symbolHit{hello, point, method}},
		{"sym:Hello or sym:Point", []symbolHit{hello, point, method}},
		{"sym:Hello|Point greets", []symbolHit{greets, hello}},
		{"sym:Hel(lo|p)", []symbolHit{hello, method}},
	}
	for _, tc := range tests {
		t.Run(tc.query, func(t *testing.T) {
			matches, err := Search(ctx, indexDir, SearchOptions{
				Pattern:    tc.query,
				OutputMode: "content",
				Limit:      50,
			}, repoNames)
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if got := symbolHits(matches); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("hits = %+v, want %+v", got, tc.want)
			}
		})
	}

	_, total, err := Count(ctx, indexDir, CountOptions{Pattern: "sym:Hello|Point"})
	if err != nil || total != 3 {
		t.Errorf("Count sym:Hello|Point = %d, %v; want 3 matching lines", total, err)
	}

	_, err = Search(ctx, indexDir, SearchOptions{
		Pattern:    "sym:(Hello|Point)+",
		OutputMode: "content",
		Limit:      50,
	}, repoNames)
	var shape *SymbolShapeError
	if !errors.As(err, &shape) {
		t.Fatalf("Search sym:(Hello|Point)+ error = %v, want a *SymbolShapeError", err)
	}
	if strings.Contains(err.Error(), "orMatchTree") ||
		!strings.Contains(err.Error(), "sym:Foo or sym:Bar") {
		t.Errorf("refusal = %q, want the fix and no zoekt internals", err)
	}
}

// TestIndexRepo_SymbolExtractionNeverFailsRepo: a file whose declarations
// do not parse cleanly still indexes, with whatever symbols were recovered.
func TestIndexRepo_SymbolExtractionNeverFailsRepo(t *testing.T) {
	dir := t.TempDir()
	broken := "package p\n\nfunc Good() {}\n\nfunc broken( {\n\ntype T struct {\n"
	if err := os.WriteFile(filepath.Join(dir, "broken.go"), []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	indexDir, _, repoNames := indexTestRepo(t, dir)
	matches, err := Search(context.Background(), indexDir, SearchOptions{
		Pattern:    "sym:Good",
		OutputMode: "content",
		Limit:      50,
	}, repoNames)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(matches) != 1 || matches[0].Kind != "function" {
		t.Fatalf("sym:Good = %+v, want one function hit", matches)
	}
}

// TestIndexRepo_AllowedHiddenDirs: a tracked workflow file under .github is
// searchable through a file filter on the hidden directory, the lookup the
// allowlist exists for.
func TestIndexRepo_AllowedHiddenDirs(t *testing.T) {
	gitAvailable(t)
	dir := initGitRepo(t, t.TempDir())
	rel := filepath.Join(".github", "workflows", "release.yml")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rel), []byte("name: release\non: push\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", rel)

	indexDir := t.TempDir()
	repo := finder.Repo{Name: "test/repo", Path: dir}
	if err := IndexRepo(indexDir, repo, nil); err != nil {
		t.Fatalf("IndexRepo: %v", err)
	}
	repoNames := map[string]string{repo.Name: repo.Path}
	opts := SearchOptions{Pattern: "release", FileFilter: `^\.github/`, Limit: 10}
	matches, err := Search(context.Background(), indexDir, opts, repoNames)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(matches) != 1 || matches[0].File != ".github/workflows/release.yml" {
		t.Fatalf("matches = %+v, want one hit on .github/workflows/release.yml", matches)
	}
}
