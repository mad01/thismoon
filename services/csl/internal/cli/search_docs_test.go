package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// docsSearchConfig points csl at the docs fixture with semantic search and
// the docs index both off and Ollama refusing every call, lists sources,
// and indexes every discovered repo, so repos outside the scope are in the
// index too. It returns the config file's path. The search runs with
// --docs and --reindex, which keeps it off the daemon.
func docsSearchConfig(t *testing.T, sources []config.DocsSource) string {
	t.Helper()
	keepSearchFlags(t)
	fx := lexicaltest.Docs(t)
	body := "dirs:\n  - " + fx.Dirs + "\nsemantic:\n  enabled: false\n  ollama_url: " +
		refusingOllama(t) + "\n  docs:\n    enabled: false\n"
	if len(sources) > 0 {
		body += "    sources:\n"
		for _, src := range sources {
			quoted := make([]string, len(src.Paths))
			for i, p := range src.Paths {
				quoted[i] = strconv.Quote(p)
			}
			body += "      - repo: " + src.Repo + "\n        paths: [" +
				strings.Join(quoted, ", ") + "]\n"
		}
	}
	home := setupTestConfig(t, body)
	indexAllDiscovered(t)
	searchReindexFlag, searchDocsFlag = true, true
	return filepath.Join(home, ".config", "csl", "config.yaml")
}

// indexAllDiscovered indexes every repo the test config discovers into the
// isolated default index dir.
func indexAllDiscovered(t *testing.T) {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	repos, err := cfg.DiscoverRepos()
	if err != nil || len(repos) != 4 {
		t.Fatalf("discover: repos=%+v err=%v, want the four fixture repos", repos, err)
	}
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := search.IndexRepos(indexDir, repos, nil, nil); err != nil {
		t.Fatalf("IndexRepos: %v", err)
	}
}

// runDocsSearch runs csl search --docs for pattern and returns stdout and
// stderr.
func runDocsSearch(t *testing.T, pattern string) (string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if err := runSearch(cmd, []string{pattern}); err != nil {
		t.Fatalf("csl search --docs %q: %v", pattern, err)
	}
	return stdout.String(), stderr.String()
}

// sortedLines returns the non-empty lines of s, sorted.
func sortedLines(s string) []string {
	lines := slices.DeleteFunc(strings.Split(s, "\n"), func(l string) bool { return l == "" })
	slices.Sort(lines)
	return lines
}

// TestRunSearchDocs_KeepsToSources: with one source the whole repo and one
// narrowed to folders and a file, --docs returns their markdown only, with
// semantic search and the docs index off and no call to Ollama. The text
// and --json forms list the same files.
func TestRunSearchDocs_KeepsToSources(t *testing.T) {
	docsSearchConfig(t, lexicaltest.DocsSources())

	stdout, stderr := runDocsSearch(t, lexicaltest.DocsMarker)
	if got := sortedLines(stdout); !slices.Equal(got, lexicaltest.DocsWant) {
		t.Errorf("files = %q, want %q", got, lexicaltest.DocsWant)
	}
	if strings.Contains(stderr, "docs:") {
		t.Errorf("stderr has a docs note with every source resolved:\n%s", stderr)
	}

	searchJSONFlag = true
	stdout, _ = runDocsSearch(t, lexicaltest.DocsMarker)
	var doc searchJSON
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("--json output: %v\n%s", err, stdout)
	}
	var files []string
	for _, m := range doc.Matches {
		if f := m.Repo + "/" + m.File; !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	slices.Sort(files)
	if !slices.Equal(files, lexicaltest.DocsWant) {
		t.Errorf("--json files = %q, want %q", files, lexicaltest.DocsWant)
	}
}

// TestRunSearchDocs_NoSources: --docs with no source listed fails with one
// line that says where to list them.
func TestRunSearchDocs_NoSources(t *testing.T) {
	path := docsSearchConfig(t, nil)
	err := runSearch(&cobra.Command{}, []string{lexicaltest.DocsMarker})
	want := "no docs sources to search: list them under semantic.docs.sources in " + path
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestRunSearchDocs_RepoAndFileNarrow: --repo and --file narrow a docs
// search and never widen it: a --repo naming a repo outside the sources
// finds nothing and the hint says so.
func TestRunSearchDocs_RepoAndFileNarrow(t *testing.T) {
	docsSearchConfig(t, lexicaltest.DocsSources())

	searchRepoFlag, searchFileFlag = "acme/b", "^docs/"
	stdout, _ := runDocsSearch(t, lexicaltest.DocsMarker)
	want := []string{"acme/b/docs/adr/0001-pick.md", "acme/b/docs/adr/sub/0002.md"}
	if got := sortedLines(stdout); !slices.Equal(got, want) {
		t.Errorf("--repo acme/b --file ^docs/: files = %q, want %q", got, want)
	}

	searchRepoFlag, searchFileFlag = "acme/c", ""
	stdout, stderr := runDocsSearch(t, "retention")
	if stdout != "no matches\n" {
		t.Errorf("--repo acme/c: stdout = %q, want no matches", stdout)
	}
	for _, note := range []string{
		"the search covered only the markdown of the docs sources",
		`repo filter "acme/c" matched none of the 2 docs source repos`,
	} {
		if !strings.Contains(stderr, note) {
			t.Errorf("--repo acme/c: stderr lacks %q:\n%s", note, stderr)
		}
	}
}

// TestRunSearchDocs_NamesLeftOutSource: a listed source with no checkout is
// named on stderr and the others still answer.
func TestRunSearchDocs_NamesLeftOutSource(t *testing.T) {
	sources := append(lexicaltest.DocsSources(),
		config.DocsSource{Repo: "acme/gone", Paths: []string{"."}})
	docsSearchConfig(t, sources)

	stdout, stderr := runDocsSearch(t, lexicaltest.DocsMarker)
	if got := sortedLines(stdout); !slices.Equal(got, lexicaltest.DocsWant) {
		t.Errorf("files = %q, want %q", got, lexicaltest.DocsWant)
	}
	want := "docs: docs source acme/gone is left out: no main checkout under the configured dirs"
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
}
