package lexicaltest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// DocsMarker is a word every file of the docs fixture holds, so a search for
// it lists every file a scope lets through.
const DocsMarker = "docsmarker"

// DocsWant is what a search for DocsMarker kept to the fixture's docs
// sources returns, as org/repo/path, sorted. Everything else in the fixture
// stays out: code inside a source, markdown outside its paths, a sibling
// folder that shares a listed folder's prefix (docs/adr-old), a folder whose
// name differs from a listed one in case only, a tracked symlink, and the
// repos no source lists (acme/ab, whose name has acme/a as a prefix, and
// acme/c).
var DocsWant = []string{
	"acme/a/NOTES.MARKDOWN",
	"acme/a/README.md",
	"acme/a/docs/guide/intro.md",
	"acme/b/docs/adr/0001-pick.md",
	"acme/b/docs/adr/sub/0002.md",
	"acme/b/guide.md",
	"acme/b/team notes/plan.md",
}

// DocsRetentionWant is the one file in scope that holds "retention"; acme/c
// and a code file in acme/a hold it too, outside the scope.
const DocsRetentionWant = "acme/b/docs/adr/0001-pick.md"

// DocsFixture is the docs scope tests' checkouts: four main checkouts
// under Dirs, named the way discovery names a repo with no remote
// (parent/dir), and the two docs sources that list two of them.
type DocsFixture struct {
	// Dirs is the directory the config's dirs list names.
	Dirs string
	// Repos are the four checkouts, as discovery finds them.
	Repos []finder.Repo
	// Sources list acme/a whole and acme/b narrowed to four paths.
	Sources []config.DocsSource
}

// DocsSources are the fixture's docs sources: acme/a whole, and acme/b
// narrowed to two folders, a file, and a folder named in a case its
// checkout does not use. Each call returns a fresh slice.
func DocsSources() []config.DocsSource {
	return []config.DocsSource{
		{Repo: "acme/a", Paths: []string{"."}},
		{Repo: "acme/b", Paths: []string{"docs/adr", "guide.md", "team notes", "Guides"}},
	}
}

// docsFiles is the fixture's content, by repo and path. A file whose
// content is empty is written as DocsMarker alone.
var docsFiles = map[string]map[string]string{
	"acme/a": {
		"README.md":           "",
		"NOTES.MARKDOWN":      "",
		"docs/guide/intro.md": "",
		"docs/notes.txt":      "",
		"main.go":             "package main\n\n// docsmarker retention\n",
	},
	"acme/b": {
		"docs/adr/0001-pick.md": "# Pick\n\ndocsmarker retention\n",
		"docs/adr/sub/0002.md":  "",
		"docs/adr/tool.go":      "package adr\n\n// docsmarker\n",
		"docs/adr-old/0001.md":  "",
		"docs/adr.md":           "",
		"guide.md":              "",
		"other/guide.md":        "",
		"team notes/plan.md":    "",
		"guides/x.md":           "",
		"README.md":             "",
	},
	"acme/ab": {"README.md": ""},
	"acme/c":  {"README.md": "docsmarker retention\n"},
}

// Docs lays the fixture out in a fresh directory: every file is written and
// staged, so git tracks what the lexical index walks, and acme/b gets a
// tracked symlink, docs/adr/link.md, pointing at its guide.md.
func Docs(t testing.TB) DocsFixture {
	t.Helper()
	dirs := t.TempDir()
	fx := DocsFixture{Dirs: dirs, Sources: DocsSources()}
	for _, name := range []string{"acme/a", "acme/ab", "acme/b", "acme/c"} {
		root := filepath.Join(dirs, filepath.FromSlash(name))
		for rel, body := range docsFiles[name] {
			if body == "" {
				body = DocsMarker + "\n"
			}
			writeFile(t, filepath.Join(root, filepath.FromSlash(rel)), body)
		}
		if name == "acme/b" {
			if err := os.Symlink("../../guide.md", filepath.Join(root, "docs", "adr", "link.md")); err != nil {
				t.Fatalf("symlink: %v", err)
			}
		}
		gitStage(t, root)
		fx.Repos = append(fx.Repos, finder.Repo{Name: name, Path: root})
	}
	return fx
}

// writeFile writes body to path, creating its directories.
func writeFile(t testing.TB, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// gitStage makes root a git repo and stages every file under it.
func gitStage(t testing.TB, root string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A", "."}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, root, err, out)
		}
	}
}
