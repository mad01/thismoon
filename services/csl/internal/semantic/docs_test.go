package semantic

import (
	"context"
	"errors"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// docsRepo writes files into a fresh git repo, stages them so git ls-files
// lists them, and returns the repo as discovery would name it.
func docsRepo(t *testing.T, name string, files map[string]string) finder.Repo {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		writeFile(t, root, rel, body)
	}
	gitStage(t, root)
	return finder.Repo{Name: name, Path: root}
}

// writeFile writes body to root/rel, creating its directories.
func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// gitStage makes root a git repo (when it is not one yet) and stages every
// file under it.
func gitStage(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A", "."}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// storedFiles returns the sorted file paths of source name's store in dir,
// or nil when it has no store file.
func storedFiles(t *testing.T, dir, name string) []string {
	t.Helper()
	path := docsStorePath(dir, name)
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	store, err := LoadStore(path)
	if err != nil {
		t.Fatalf("load store %s: %v", path, err)
	}
	var files []string
	for f := range store.Files() {
		files = append(files, f)
	}
	sort.Strings(files)
	return files
}

// buildDocs runs one BuildDocs pass with model over sources resolved against
// repos, counting the Prepare calls in *prepared when it is set.
func buildDocs(
	t *testing.T,
	dir, model string,
	emb Embedder,
	sources []config.DocsSource,
	repos []finder.Repo,
	prepared *int,
) DocsReport {
	t.Helper()
	ix := &DocsIndexer{Dir: dir, Model: model, Embedder: emb}
	if prepared != nil {
		ix.Prepare = func(context.Context) error {
			*prepared++
			return nil
		}
	}
	report, err := BuildDocs(context.Background(), DocsBuild{
		Indexer: ix,
		Sources: sources,
		Repos:   repos,
	})
	if err != nil {
		t.Fatalf("BuildDocs: %v", err)
	}
	return report
}

// twoSources is a standards repo taken whole, a platform repo narrowed to
// two folders, and a third repo with markdown that no source lists.
func twoSources(t *testing.T) ([]config.DocsSource, []finder.Repo) {
	t.Helper()
	standards := docsRepo(t, "acme/standards", map[string]string{
		"README.md":       "# Standards\n\nHow we work.\n",
		"guide/style.md":  "# Style\n\nWrite short lines.\n",
		"notes.markdown":  "# Notes\n\nLoose notes.\n",
		"tool/main.go":    "package main\n\nfunc main() {}\n",
		"vendor/dep/x.md": "# Vendored\n\nNot ours.\n",
	})
	platform := docsRepo(t, "acme/platform", map[string]string{
		"README.md":              "# Platform\n\nThe platform.\n",
		"docs/adr/0001-store.md": "# Use one store\n\nWe keep one store.\n",
		"docs/adr.md":            "# Not the folder\n\nA sibling file.\n",
		"docs/standards/x.md":    "# X\n\nA standard.\n",
		"docs/other/y.md":        "# Y\n\nOut of scope.\n",
		"cmd/tool.go":            "package main\n",
	})
	unlisted := docsRepo(t, "acme/unlisted", map[string]string{
		"README.md": "# Unlisted\n\nNever embedded.\n",
	})
	sources := []config.DocsSource{
		{Repo: "acme/standards", Paths: []string{"."}},
		{Repo: "acme/platform", Paths: []string{"docs/adr", "docs/standards"}},
	}
	return sources, []finder.Repo{standards, platform, unlisted}
}

// TestBuildDocsHoldsOnlyConfiguredMarkdown pins the opt-in contract: the
// index holds the markdown of the listed sources inside their paths, and
// nothing else (no code, no vendored tree, no file outside a path, no
// unlisted repo).
func TestBuildDocsHoldsOnlyConfiguredMarkdown(t *testing.T) {
	sources, repos := twoSources(t)
	dir := t.TempDir()
	report := buildDocs(t, dir, "m1", newFakeEmbedder(8), sources, repos, nil)
	if report.Failed() != 0 || len(report.Skipped) != 0 {
		t.Fatalf("report = %+v, want every source built", report)
	}

	got := storedFiles(t, dir, "acme/standards")
	want := []string{"README.md", "guide/style.md", "notes.markdown"}
	if !slices.Equal(got, want) {
		t.Errorf("acme/standards store = %v, want %v", got, want)
	}
	got = storedFiles(t, dir, "acme/platform")
	want = []string{"docs/adr/0001-store.md", "docs/standards/x.md"}
	if !slices.Equal(got, want) {
		t.Errorf("acme/platform store = %v, want %v", got, want)
	}
	if got := storedFiles(t, dir, "acme/unlisted"); got != nil {
		t.Errorf("acme/unlisted has a store holding %v, want none", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("docs index dir holds %d entries, want the two source stores", len(entries))
	}
}

// TestBuildDocsReembedsOnModelChange covers the same-width model swap the
// code index misses: a store records its model, so a run with another model
// re-embeds every file, and a run with the same model embeds nothing and
// never reaches the backend.
func TestBuildDocsReembedsOnModelChange(t *testing.T) {
	sources, repos := twoSources(t)
	dir := t.TempDir()
	emb := newFakeEmbedder(8)
	buildDocs(t, dir, "m1", emb, sources, repos, nil)

	prepared := 0
	again := buildDocs(t, dir, "m1", emb, sources, repos, &prepared)
	for _, s := range again.Sources {
		if s.Stats.FilesEmbedded != 0 {
			t.Errorf("%s: same model embedded %d files, want 0", s.Name, s.Stats.FilesEmbedded)
		}
	}
	if prepared != 0 || !again.Quiet() {
		t.Errorf("an unchanged run prepared the backend %d times (quiet %v), want 0 and quiet",
			prepared, again.Quiet())
	}

	swapped := buildDocs(t, dir, "m2", emb, sources, repos, &prepared)
	for _, s := range swapped.Sources {
		if s.Stats.FilesEmbedded != s.Stats.FilesScanned || s.Stats.FilesScanned == 0 {
			t.Errorf("%s: model swap embedded %d of %d files, want all",
				s.Name, s.Stats.FilesEmbedded, s.Stats.FilesScanned)
		}
	}
	if prepared != 1 {
		t.Errorf("Prepare ran %d times in the swap run, want once", prepared)
	}
	store, err := LoadStore(docsStorePath(dir, "acme/standards"))
	if err != nil {
		t.Fatal(err)
	}
	if store.Model() != "m2" {
		t.Errorf("store model = %q after the swap, want m2", store.Model())
	}
}

// TestBuildDocsPrunesRemovedSourceAndNarrowedPath covers both ways the
// config can shrink: a source dropped from the list loses its store, and a
// path narrowed drops the files outside it.
func TestBuildDocsPrunesRemovedSourceAndNarrowedPath(t *testing.T) {
	sources, repos := twoSources(t)
	dir := t.TempDir()
	buildDocs(t, dir, "m1", newFakeEmbedder(8), sources, repos, nil)

	narrowed := []config.DocsSource{{Repo: "acme/platform", Paths: []string{"docs/adr"}}}
	report := buildDocs(t, dir, "m1", newFakeEmbedder(8), narrowed, repos, nil)

	if !slices.Equal(report.Pruned, []string{"acme_standards"}) {
		t.Errorf("pruned = %v, want [acme_standards]", report.Pruned)
	}
	if got := storedFiles(t, dir, "acme/standards"); got != nil {
		t.Errorf("acme/standards still has a store holding %v", got)
	}
	got := storedFiles(t, dir, "acme/platform")
	if !slices.Equal(got, []string{"docs/adr/0001-store.md"}) {
		t.Errorf("acme/platform store = %v, want only docs/adr/0001-store.md", got)
	}
	if n := report.Sources[0].Stats.FilesRemoved; n != 1 {
		t.Errorf("FilesRemoved = %d, want 1", n)
	}
}

// zeroOnEmbedder returns an all-zero vector for any text holding marker,
// the way Ollama did for every text with a too-large context window.
type zeroOnEmbedder struct {
	inner  Embedder
	marker string
}

func (z zeroOnEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	vecs, err := z.inner.Embed(ctx, texts)
	for i, text := range texts {
		if strings.Contains(text, z.marker) {
			vecs[i] = make([]float32, z.inner.Dim())
		}
	}
	return vecs, err
}

func (z zeroOnEmbedder) EmbedQuery(ctx context.Context, q string) ([]float32, error) {
	return z.inner.EmbedQuery(ctx, q)
}

func (z zeroOnEmbedder) Dim() int { return z.inner.Dim() }

// TestBuildDocsRefusesZeroVector pins the guard: a file whose vector comes
// back all zeros is not stored and is reported with its path, while the
// other files of the source are saved.
func TestBuildDocsRefusesZeroVector(t *testing.T) {
	repo := docsRepo(t, "acme/standards", map[string]string{
		"good.md": "# Good\n\nFine text.\n",
		"bad.md":  "# Bad\n\nZEROME\n",
	})
	dir := t.TempDir()
	emb := zeroOnEmbedder{inner: newFakeEmbedder(8), marker: "ZEROME"}
	report := buildDocs(t, dir, "m1", emb,
		[]config.DocsSource{{Repo: "acme/standards", Paths: []string{"."}}},
		[]finder.Repo{repo}, nil)

	if report.Failed() != 1 {
		t.Fatalf("Failed() = %d, want 1 refused file; report %+v", report.Failed(), report)
	}
	msg := report.Sources[0].Stats.Refused[0]
	if !strings.Contains(msg, "bad.md") || !strings.Contains(msg, "zero") {
		t.Errorf("refusal = %q, want it to name bad.md and the zero vector", msg)
	}
	if got := storedFiles(t, dir, "acme/standards"); !slices.Equal(got, []string{"good.md"}) {
		t.Errorf("store = %v, want only good.md", got)
	}
}

// TestCheckVector pins what the shared embed path refuses: all zeros, a NaN
// and an infinity, and nothing else.
func TestCheckVector(t *testing.T) {
	nan := float32(math.NaN())
	inf := float32(math.Inf(1))
	tests := []struct {
		name string
		vec  []float32
		bad  bool
	}{
		{"ordinary", []float32{0, 0.5, -1}, false},
		{"all zero", []float32{0, 0, 0}, true},
		{"empty", nil, true},
		{"nan", []float32{1, nan}, true},
		{"inf", []float32{inf, 1}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkVector(tt.vec)
			if got := errors.Is(err, ErrBadVector); got != tt.bad {
				t.Errorf("checkVector(%v) = %v, want refused %v", tt.vec, err, tt.bad)
			}
		})
	}
}

// TestIndexRepoSemanticRefusesZeroVector pins the code index's side of the
// guard: a refused file fails alone. The repo's other files are stored, the
// refused one has no entry (not even one an earlier pass stored for its old
// content), the refusal names it, and the pass itself does not fail.
func TestIndexRepoSemanticRefusesZeroVector(t *testing.T) {
	root := fakeRepoTree(t)
	writeFile(t, root, "other.go", "package main\n\nfunc Gamma() int { return 3 }\n")
	repo := finder.Repo{Name: "x/y", Path: root}
	indexDir := t.TempDir()
	ctx := context.Background()
	if _, err := IndexRepoSemantic(ctx, indexDir, repo, newFakeEmbedder(8)); err != nil {
		t.Fatalf("first pass: %v", err)
	}

	// main.go changes, and its new content embeds to zeros.
	writeFile(
		t,
		root,
		"main.go",
		"package main\n\n// Alpha changed.\nfunc Alpha() int { return 9 }\n",
	)
	emb := zeroOnEmbedder{inner: newFakeEmbedder(8), marker: "Alpha"}
	stats, err := IndexRepoSemantic(ctx, indexDir, repo, emb)
	if err != nil {
		t.Fatalf("IndexRepoSemantic = %v, want the pass to go on past the refused file", err)
	}
	if len(stats.Refused) != 1 || !strings.Contains(stats.Refused[0], "main.go") {
		t.Errorf("Refused = %v, want one refusal naming main.go", stats.Refused)
	}
	store, err := LoadStore(StorePathForRepo(indexDir, repo))
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(store.Files())); !slices.Equal(got, []string{"other.go"}) {
		t.Errorf("store = %v, want only other.go", got)
	}
}

// TestIndexRepoSemanticSkipsSymlinks shows the code index reads no tracked
// symlink, so a link to a file outside the repo never reaches its store.
func TestIndexRepoSemanticSkipsSymlinks(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.go")
	if err := os.WriteFile(outside, []byte("package secret\n\nfunc Key() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := docsRepo(t, "x/y", map[string]string{"main.go": "package main\n\nfunc Alpha() {}\n"})
	if err := os.Symlink(outside, filepath.Join(repo.Path, "link.go")); err != nil {
		t.Fatal(err)
	}
	gitStage(t, repo.Path)

	indexDir := t.TempDir()
	if _, err := IndexRepoSemantic(context.Background(), indexDir, repo, newFakeEmbedder(8)); err != nil {
		t.Fatalf("IndexRepoSemantic: %v", err)
	}
	store, err := LoadStore(StorePathForRepo(indexDir, repo))
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(store.Files())); !slices.Equal(got, []string{"main.go"}) {
		t.Errorf("store = %v, want only main.go", got)
	}
}

// TestBuildDocsSkipsSymlinks pins that the docs index embeds only files
// stored in the source repo itself: a relative link and an absolute link to
// markdown outside it, and a folder a link stands in for after git tracked
// its files, are each left out and reported, never stored.
func TestBuildDocsSkipsSymlinks(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, outside, "notes.md", "# Private\n\nNot in the source.\n")
	writeFile(t, outside, "linked/x.md", "# Linked\n\nNot in the source either.\n")
	repo := docsRepo(t, "acme/standards", map[string]string{
		"docs/real.md":     "# Real\n\nIn the source.\n",
		"docs/linked/x.md": "# Tracked\n\nReplaced by a link below.\n",
	})
	docs := filepath.Join(repo.Path, "docs")
	rel, err := filepath.Rel(docs, filepath.Join(outside, "notes.md"))
	if err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"policy.md": rel,
		"abs.md":    filepath.Join(outside, "notes.md"),
	} {
		if err := os.Symlink(target, filepath.Join(docs, name)); err != nil {
			t.Fatal(err)
		}
	}
	gitStage(t, repo.Path)
	// git still lists docs/linked/x.md once the folder is a link.
	if err := os.RemoveAll(filepath.Join(docs, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "linked"), filepath.Join(docs, "linked")); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	report := buildDocs(t, dir, "m1", newFakeEmbedder(8),
		[]config.DocsSource{{Repo: "acme/standards", Paths: []string{"docs"}}},
		[]finder.Repo{repo}, nil)

	if got := storedFiles(t, dir, "acme/standards"); !slices.Equal(got, []string{"docs/real.md"}) {
		t.Errorf("store = %v, want only docs/real.md", got)
	}
	stats := report.Sources[0].Stats
	var skipped []string
	for _, msg := range stats.Excluded {
		path, reason, _ := strings.Cut(msg, ": ")
		if !strings.Contains(reason, "symlink") {
			t.Errorf("%s left out for %q, want a reason naming the symlink", path, reason)
		}
		skipped = append(skipped, path)
	}
	slices.Sort(skipped)
	want := []string{"docs/abs.md", "docs/linked/x.md", "docs/policy.md"}
	if !slices.Equal(skipped, want) {
		t.Errorf("skipped = %v, want %v", skipped, want)
	}
	if report.Failed() != 0 || report.Quiet() {
		t.Errorf("Failed() = %d, Quiet() = %v; want no failure and a report that speaks",
			report.Failed(), report.Quiet())
	}
}

// TestBuildDocsDropsRefusedFile pins that a stored file whose new content
// is refused loses its entry, so search never serves vectors of the old
// text against line ranges into the new one.
func TestBuildDocsDropsRefusedFile(t *testing.T) {
	repo := docsRepo(t, "acme/standards", map[string]string{
		"good.md": "# Good\n\nFine text.\n",
		"bad.md":  "# Bad\n\nFine for now.\n",
	})
	sources := []config.DocsSource{{Repo: "acme/standards", Paths: []string{"."}}}
	dir := t.TempDir()
	buildDocs(t, dir, "m1", newFakeEmbedder(8), sources, []finder.Repo{repo}, nil)
	if got := storedFiles(t, dir, "acme/standards"); len(got) != 2 {
		t.Fatalf("first build stored %v, want both files", got)
	}

	writeFile(t, repo.Path, "bad.md", "# Bad\n\nZEROME now.\n")
	emb := zeroOnEmbedder{inner: newFakeEmbedder(8), marker: "ZEROME"}
	report := buildDocs(t, dir, "m1", emb, sources, []finder.Repo{repo}, nil)

	if report.Failed() != 1 {
		t.Fatalf("Failed() = %d, want 1 refused file", report.Failed())
	}
	if got := storedFiles(t, dir, "acme/standards"); !slices.Equal(got, []string{"good.md"}) {
		t.Errorf("store = %v, want only good.md, the refused file's old entry gone", got)
	}
}

// TestBuildDocsWarnsEmptyPath pins that a configured path matching no
// markdown file, here one in the wrong letter case, is named in the build
// report and in the status, while matching stays case-sensitive.
func TestBuildDocsWarnsEmptyPath(t *testing.T) {
	repo := docsRepo(t, "acme/platform", map[string]string{
		"docs/adr/0001-store.md": "# Use one store\n\nWe keep one store.\n",
	})
	sources := []config.DocsSource{
		{Repo: "acme/platform", Paths: []string{"Docs/ADR", "docs/adr"}},
	}
	dir := t.TempDir()
	report := buildDocs(t, dir, "m1", newFakeEmbedder(8), sources, []finder.Repo{repo}, nil)

	if got := report.Sources[0].Stats.EmptyPaths; !slices.Equal(got, []string{"Docs/ADR"}) {
		t.Errorf("EmptyPaths = %v, want [Docs/ADR]", got)
	}
	if got := storedFiles(t, dir, "acme/platform"); !slices.Equal(got,
		[]string{"docs/adr/0001-store.md"}) {
		t.Errorf("store = %v, want the one file under docs/adr", got)
	}
	var out strings.Builder
	report.Write(&out)
	if !strings.Contains(out.String(), "warning: acme/platform: path Docs/ADR holds no markdown") {
		t.Errorf("report = %q, want a warning line for Docs/ADR", out.String())
	}
	if report.Failed() != 0 || report.Quiet() {
		t.Errorf("Failed() = %d, Quiet() = %v; want no failure and a report that speaks",
			report.Failed(), report.Quiet())
	}

	status := DocsStatus(dir, "m1", 8, sources)
	if got := status[0].EmptyPaths; !slices.Equal(got, []string{"Docs/ADR"}) {
		t.Errorf("status EmptyPaths = %v, want [Docs/ADR]", got)
	}
}

// TestUnderDocsPath pins the one path rule build scope and the search
// filter share: a folder holds itself and what is under it, never a
// sibling that shares its prefix; a file matches itself; "." holds all.
func TestUnderDocsPath(t *testing.T) {
	tests := []struct {
		rel, p string
		want   bool
	}{
		{"docs/adr/x.md", "docs/adr", true},
		{"docs/adr", "docs/adr", true},
		{"docs/adr-old/x.md", "docs/adr", false},
		{"docs/adr.md", "docs/adr", false},
		{"docs/guide.md", "docs/guide.md", true},
		{"README.md", ".", true},
		{"Docs/adr/x.md", "docs/adr", false},
	}
	for _, tt := range tests {
		if got := underDocsPath(tt.rel, tt.p); got != tt.want {
			t.Errorf("underDocsPath(%q, %q) = %v, want %v", tt.rel, tt.p, got, tt.want)
		}
	}
}

// TestResolveDocsSources covers the matches a source can have: one main
// checkout (matched whatever the case), none, a linked worktree only, or two
// checkouts.
func TestResolveDocsSources(t *testing.T) {
	main := docsRepo(t, "acme/standards", map[string]string{"a.md": "# A\n"})
	worktree := t.TempDir()
	writeFile(t, worktree, ".git", "gitdir: /elsewhere\n")
	clone1 := docsRepo(t, "acme/twice", map[string]string{"a.md": "# A\n"})
	clone2 := docsRepo(t, "acme/twice", map[string]string{"a.md": "# A\n"})
	repos := []finder.Repo{
		main,
		{Name: "acme/branchy", Path: worktree},
		clone1,
		clone2,
	}
	sources := []config.DocsSource{
		{Repo: "ACME/Standards", Paths: []string{"docs"}},
		{Repo: "acme/missing"},
		{Repo: "acme/branchy"},
		{Repo: "acme/twice"},
	}
	resolved, skipped := ResolveDocsSources(sources, repos)

	if len(resolved) != 1 || resolved[0].Repo.Path != main.Path ||
		resolved[0].Name != "ACME/Standards" || resolved[0].Paths[0] != "docs" {
		t.Errorf("resolved = %+v, want only acme/standards at %s", resolved, main.Path)
	}
	var names []string
	for _, s := range skipped {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"acme/missing", "acme/branchy", "acme/twice"}) {
		t.Errorf("skipped = %v, want missing, the worktree and the duplicate", names)
	}
	if !strings.Contains(skipped[2].Reason, "more than one checkout") {
		t.Errorf("duplicate reason = %q, want it to say more than one checkout", skipped[2].Reason)
	}
}

// keywordEmbedder counts a few words in each text, so a query ranks the
// chunks that use its words above the rest. The last dimension is a small
// constant so no vector is all zeros.
type keywordEmbedder struct {
	words []string
}

func (k keywordEmbedder) vec(text string) []float32 {
	v := make([]float32, len(k.words)+1)
	lower := strings.ToLower(text)
	for i, w := range k.words {
		v[i] = float32(strings.Count(lower, w))
	}
	v[len(k.words)] = 0.1
	return v
}

func (k keywordEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		out[i] = k.vec(text)
	}
	return out, nil
}

func (k keywordEmbedder) EmbedQuery(_ context.Context, q string) ([]float32, error) {
	return k.vec(q), nil
}

func (k keywordEmbedder) Dim() int { return len(k.words) + 1 }

// searchFixture builds a two-source docs index for the search tests.
func searchFixture(t *testing.T) (string, []config.DocsSource, keywordEmbedder) {
	t.Helper()
	standards := docsRepo(t, "acme/standards", map[string]string{
		// The two retry sections are about retries alone, so they point the
		// same way as a "retry" query; the platform's retry section also
		// names the database, which turns it away.
		"retries.md": "# Reliability\n\nIntro.\n\n## Retries\n\nRetry with backoff, retry " +
			"at most three times, retry idempotent calls only.\n\n## Retry budgets\n\n" +
			"A retry budget caps the retry load, retry by retry.\n\n## Logging\n\nLog once.\n",
		"database.md": "# Storage\n\n## Database\n\nOne database per service.\n",
	})
	platform := docsRepo(t, "acme/platform", map[string]string{
		"docs/adr/0002-policy.md":  "# Decision\n\n## Retry policy\n\nOnly idempotent database calls.\n",
		"docs/guide.md":            "# Guide\n\n## Database access\n\nUse the database pool.\n",
		"docs/adr-old/0001-old.md": "# Old\n\n## Logging\n\nLog the old way.\n",
	})
	sources := []config.DocsSource{
		{Repo: "acme/standards", Paths: []string{"."}},
		{Repo: "acme/platform", Paths: []string{"."}},
	}
	emb := keywordEmbedder{words: []string{"retry", "database", "log"}}
	dir := t.TempDir()
	buildDocs(t, dir, "m1", emb, sources, []finder.Repo{standards, platform}, nil)
	return dir, sources, emb
}

// TestSearchDocsCollapsesPerFile pins the output shape: each file once,
// files best first by their best section, each with its best sections in
// order under a heading trail read from the checkout.
func TestSearchDocsCollapsesPerFile(t *testing.T) {
	dir, sources, emb := searchFixture(t)
	res, err := SearchDocs(context.Background(), DocsQuery{
		Dir: dir, Model: "m1", Embedder: emb, Sources: sources, Query: "retry",
	})
	if err != nil {
		t.Fatalf("SearchDocs: %v", err)
	}
	if res.Built != 2 || len(res.Missing) != 0 || len(res.Stale) != 0 {
		t.Fatalf(
			"result built %d missing %v stale %v, want 2 built",
			res.Built,
			res.Missing,
			res.Stale,
		)
	}
	seen := map[string]bool{}
	for i, f := range res.Files {
		key := f.Repo + "/" + f.Path
		if seen[key] {
			t.Errorf("%s appears twice", key)
		}
		seen[key] = true
		if i > 0 && f.Score > res.Files[i-1].Score {
			t.Errorf("files out of order at %d: %v after %v", i, f.Score, res.Files[i-1].Score)
		}
		if len(f.Sections) == 0 || len(f.Sections) > docsSectionsPerFile {
			t.Errorf("%s has %d sections, want 1 to %d", key, len(f.Sections), docsSectionsPerFile)
			continue
		}
		if f.Score != f.Sections[0].Score {
			t.Errorf("%s score %v, want its best section's %v", key, f.Score, f.Sections[0].Score)
		}
		for j := 1; j < len(f.Sections); j++ {
			if f.Sections[j].Score > f.Sections[j-1].Score {
				t.Errorf("%s sections out of order", key)
			}
		}
	}
	top := res.Files[0]
	if top.Repo != "acme/standards" || top.Path != "retries.md" {
		t.Fatalf("top file = %s/%s, want acme/standards/retries.md", top.Repo, top.Path)
	}
	if len(top.Sections) < 2 {
		t.Fatalf("retries.md has %d sections, want both retry sections under it", len(top.Sections))
	}
	if h := top.Sections[0].Heading; !strings.HasPrefix(h, "Reliability > Retr") {
		t.Errorf("top section heading = %q, want the Reliability > Retr... trail", h)
	}
	if top.Sections[0].Snippet == "" {
		t.Error("top section has no snippet")
	}
}

// TestSearchDocsFilters covers the repo regex, the path filter and the
// limit. The path filter matches the way a source's paths do: a folder
// holds what is under it and not a sibling that shares its prefix, and a
// file matches itself.
func TestSearchDocsFilters(t *testing.T) {
	dir, sources, emb := searchFixture(t)
	query := func(q DocsQuery) []string {
		t.Helper()
		q.Dir, q.Model, q.Embedder, q.Sources, q.Query = dir, "m1", emb, sources, "retry"
		res, err := SearchDocs(context.Background(), q)
		if err != nil {
			t.Fatalf("SearchDocs: %v", err)
		}
		var got []string
		for _, f := range res.Files {
			got = append(got, f.Repo+"/"+f.Path)
		}
		sort.Strings(got)
		return got
	}

	platform := []string{
		"acme/platform/docs/adr-old/0001-old.md",
		"acme/platform/docs/adr/0002-policy.md",
		"acme/platform/docs/guide.md",
	}
	if got := query(DocsQuery{Repo: "PLATFORM"}); !slices.Equal(got, platform) {
		t.Errorf("repo filter = %v, want acme/platform files only", got)
	}
	for _, tt := range []struct {
		path string
		want []string
	}{
		{"docs/adr/", []string{"acme/platform/docs/adr/0002-policy.md"}},
		{"docs/adr", []string{"acme/platform/docs/adr/0002-policy.md"}},
		{"./docs/guide.md", []string{"acme/platform/docs/guide.md"}},
		{"docs", platform},
		{"doc", nil},
	} {
		if got := query(DocsQuery{Path: tt.path}); !slices.Equal(got, tt.want) {
			t.Errorf("path filter %q = %v, want %v", tt.path, got, tt.want)
		}
	}
	if got := query(DocsQuery{Limit: 1}); len(got) != 1 {
		t.Errorf("limit 1 returned %v", got)
	}
	_, err := SearchDocs(context.Background(), DocsQuery{
		Dir: dir, Model: "m1", Embedder: emb, Sources: sources, Query: "x", Repo: "(",
	})
	if err == nil {
		t.Error("a malformed repo regex was accepted")
	}
}

// TestSearchDocsLeavesOutStaleAndMissing covers stores search must not
// use: one built with another model, and a source never built.
func TestSearchDocsLeavesOutStaleAndMissing(t *testing.T) {
	dir, sources, emb := searchFixture(t)
	withMissing := append(slices.Clone(sources), config.DocsSource{Repo: "acme/new"})
	res, err := SearchDocs(context.Background(), DocsQuery{
		Dir: dir, Model: "m2", Embedder: emb, Sources: withMissing, Query: "retry",
	})
	if err != nil {
		t.Fatalf("SearchDocs: %v", err)
	}
	if res.Built != 0 || len(res.Files) != 0 {
		t.Errorf(
			"built %d, %d files with a model no store has, want none",
			res.Built,
			len(res.Files),
		)
	}
	if !slices.Equal(res.Stale, []string{"acme/standards", "acme/platform"}) ||
		!slices.Equal(res.Missing, []string{"acme/new"}) {
		t.Errorf("stale %v missing %v, want both sources stale and acme/new missing",
			res.Stale, res.Missing)
	}
}

func TestHeadingTrail(t *testing.T) {
	doc := strings.Split(`---
# not: a heading
---
Preamble.
# Guide
## Setup
`+"```"+`
# a comment in code
`+"```"+`
### Install #
## Use C#
`, "\n")
	tests := []struct {
		line int
		want string
	}{
		{4, ""},
		{5, "Guide"},
		{6, "Guide > Setup"},
		{8, "Guide > Setup"},
		{10, "Guide > Setup > Install"},
		{11, "Guide > Use C#"},
	}
	for _, tt := range tests {
		if got := headingTrail(doc, tt.line); got != tt.want {
			t.Errorf("headingTrail(line %d) = %q, want %q", tt.line, got, tt.want)
		}
	}
}

func TestSectionSnippet(t *testing.T) {
	lines := strings.Split("## Title\n\nFirst line.\nSecond line.\n### Sub\nThird.\n", "\n")
	if got := sectionSnippet(lines, 1, 6); got != "First line. Second line. Third." {
		t.Errorf("sectionSnippet = %q", got)
	}
	long := []string{strings.Repeat("word ", 200)}
	got := sectionSnippet(long, 1, 1)
	if !strings.HasSuffix(got, "...") || len([]rune(got)) != docsSnippetRunes+3 {
		t.Errorf("long snippet has %d runes, want %d plus ...", len([]rune(got)), docsSnippetRunes)
	}
}
