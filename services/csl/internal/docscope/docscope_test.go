package docscope

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// TestUnderPath pins the one path rule build scope and the search filters
// share: a folder holds itself and what is under it, never a sibling that
// shares its prefix; a file matches itself; "." holds all; case counts.
func TestUnderPath(t *testing.T) {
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
		if got := UnderPath(tt.rel, tt.p); got != tt.want {
			t.Errorf("UnderPath(%q, %q) = %v, want %v", tt.rel, tt.p, got, tt.want)
		}
	}
}

// TestContains pins the markdown half of the rule: the extensions grammar
// tags markdown, in any case, under one of the paths.
func TestContains(t *testing.T) {
	paths := []string{"docs"}
	tests := []struct {
		rel  string
		want bool
	}{
		{"docs/a.md", true},
		{"docs/b.markdown", true},
		{"docs/C.MD", true},
		{"docs/main.go", false},
		{"docs/notes.txt", false},
		{"README.md", false},
	}
	for _, tt := range tests {
		if got := Contains(tt.rel, paths); got != tt.want {
			t.Errorf("Contains(%q, %v) = %v, want %v", tt.rel, paths, got, tt.want)
		}
	}
}

// TestResolve covers the matches a source can have: one main checkout
// (matched whatever the case), none, a linked worktree only, or two
// checkouts.
func TestResolve(t *testing.T) {
	main := mainCheckout(t, "acme/standards")
	worktree := t.TempDir()
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repos := []finder.Repo{
		main,
		{Name: "acme/branchy", Path: worktree},
		mainCheckout(t, "acme/twice"),
		mainCheckout(t, "acme/twice"),
	}
	sources := []config.DocsSource{
		{Repo: "ACME/Standards", Paths: []string{"docs"}},
		{Repo: "acme/missing"},
		{Repo: "acme/branchy"},
		{Repo: "acme/twice"},
	}
	resolved, skipped := Resolve(sources, repos)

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

// mainCheckout returns a fresh git repo named name.
func mainCheckout(t *testing.T, name string) finder.Repo {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return finder.Repo{Name: name, Path: root}
}

// TestQuery pins the query for a small source list: one group per source,
// OR-ed; the repo anchored at both ends; a narrowed source's paths anchored
// at the start, ended by a slash or the end, and case-sensitive inside its
// group; the markdown extensions in any case after the groups.
func TestQuery(t *testing.T) {
	sources := []Source{
		{Name: "acme/a", Repo: finder.Repo{Name: "acme/a"}, Paths: []string{"."}},
		{
			Name:  "acme/b",
			Repo:  finder.Repo{Name: "acme/b.x"},
			Paths: []string{"docs/adr", "guide.md"},
		},
	}
	want := `( ( repo:^acme/a$ ) or ( repo:^acme/b\.x$ file:^(?:docs/adr|guide\.md)(?:/|$) case:yes ) )` +
		` file:(?i)\.(?:markdown|md)$`
	if got := Query(sources); got != want {
		t.Errorf("Query =\n  %s\nwant\n  %s", got, want)
	}
	if got := Query(nil); got != "" {
		t.Errorf("Query(nil) = %q, want empty", got)
	}
}

// TestLiteral pins the quoting a path needs to stay one zoekt atom: regexp
// metacharacters escaped, and the bytes zoekt's parser splits or quotes on
// written as \x escapes.
func TestLiteral(t *testing.T) {
	tests := []struct{ in, want string }{
		{"docs/adr", "docs/adr"},
		{"a.b(c)", `a\.b\(c\)`},
		{"team notes", `team\x20notes`},
		{`say "hi"`, `say\x20\x22hi\x22`},
		{"tab\there", `tab\x09here`},
	}
	for _, tt := range tests {
		if got := literal(tt.in); got != tt.want {
			t.Errorf("literal(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
