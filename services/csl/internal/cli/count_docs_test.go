package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/config/configtest"
)

// keepCountFlags restores the package-level count flags after the test, so
// each test sets only the flags it is about.
func keepCountFlags(t *testing.T) {
	t.Helper()
	asJSON, repo, lang := countJSONFlag, countRepoFlag, countLangFlag
	group, names, docs := countGroupByFlag, countNamesFlag, countDocsFlag
	t.Cleanup(func() {
		countJSONFlag, countRepoFlag, countLangFlag = asJSON, repo, lang
		countGroupByFlag, countNamesFlag, countDocsFlag = group, names, docs
	})
	countJSONFlag, countRepoFlag, countLangFlag = false, "", ""
	countGroupByFlag, countNamesFlag, countDocsFlag = "", false, false
}

// keepCountInProcess keeps the search daemon out of csl count for the test,
// so no daemon starts from the test binary and the count runs in-process.
func keepCountInProcess(t *testing.T) {
	t.Helper()
	prev := ensureCountDaemon
	ensureCountDaemon = func(string, string) error { return daemon.ErrDaemonNotRunning }
	t.Cleanup(func() { ensureCountDaemon = prev })
}

// docsCountConfig is docsSearchConfig for csl count: the same fixture,
// config and index, with --docs set and the daemon kept out, so the count
// runs in-process the way the search's --reindex keeps it. It returns the
// config file's path.
func docsCountConfig(t *testing.T, sources []config.DocsSource) string {
	t.Helper()
	keepCountFlags(t)
	path := docsSearchConfig(t, sources)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	keepCountInProcess(t)
	countDocsFlag = true
	return path
}

// runCountJSON runs csl count --json for pattern and returns its result.
func runCountJSON(t *testing.T, pattern string) countJSON {
	t.Helper()
	countJSONFlag = true
	var stdout bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	if err := runCount(cmd, []string{pattern}); err != nil {
		t.Fatalf("csl count %q: %v", pattern, err)
	}
	var got countJSON
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("--json output: %v\n%s", err, stdout.String())
	}
	return got
}

// filesPerRepo counts org/repo/path entries by their org/repo.
func filesPerRepo(files []string) map[string]int {
	per := map[string]int{}
	for _, f := range files {
		parts := strings.SplitN(f, "/", 3)
		per[parts[0]+"/"+parts[1]]++
	}
	return per
}

// TestRunCountDocs_MatchesScopedSearch: with two sources listed, --docs
// counts the files 'csl search --docs' returns, in total and per repo. Every
// fixture file holds the marker on one line, so a match count is a file
// count. Without --docs the count reaches the repos outside the sources.
func TestRunCountDocs_MatchesScopedSearch(t *testing.T) {
	docsCountConfig(t, lexicaltest.DocsSources())

	stdout, _ := runDocsSearch(t, lexicaltest.DocsMarker)
	files := sortedLines(stdout)
	if len(files) != len(lexicaltest.DocsWant) {
		t.Fatalf("scoped search files = %q, want %q", files, lexicaltest.DocsWant)
	}

	if got := runCountJSON(t, lexicaltest.DocsMarker); got.Total != len(files) {
		t.Errorf(
			"count --docs total = %d, want %d, the scoped search's files",
			got.Total,
			len(files),
		)
	}

	countGroupByFlag = "repo"
	got := runCountJSON(t, lexicaltest.DocsMarker)
	want := filesPerRepo(files)
	if got.Total != len(files) || len(got.Results) != len(want) {
		t.Fatalf("count --docs --group-by repo = %+v, want %v", got, want)
	}
	for _, r := range got.Results {
		if r.Count != want[r.Group] {
			t.Errorf("group %s = %d, want %d", r.Group, r.Count, want[r.Group])
		}
	}

	countDocsFlag = false
	if got := runCountJSON(t, lexicaltest.DocsMarker); got.Total <= len(files) {
		t.Errorf("count without --docs total = %d, want more than %d", got.Total, len(files))
	}
}

// TestRunCountDocs_NoSources: --docs with no source listed fails with the
// line 'csl search --docs' gives.
func TestRunCountDocs_NoSources(t *testing.T) {
	path := docsCountConfig(t, nil)
	err := runCount(&cobra.Command{}, []string{lexicaltest.DocsMarker})
	want := "no docs sources to search: list them under semantic.docs.sources in " + path
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestRunCount_RepoCaseInsensitive: --repo matches repo names whatever the
// case, as 'csl search --repo' does, with and without --docs.
func TestRunCount_RepoCaseInsensitive(t *testing.T) {
	docsCountConfig(t, lexicaltest.DocsSources())
	for _, docs := range []bool{true, false} {
		countDocsFlag = docs
		countRepoFlag = "acme/b"
		want := runCountJSON(t, lexicaltest.DocsMarker).Total
		countRepoFlag = "ACME/B"
		got := runCountJSON(t, lexicaltest.DocsMarker).Total
		if want == 0 || got != want {
			t.Errorf("--docs=%t --repo ACME/B: total = %d, want %d (the count for acme/b, above 0)",
				docs, got, want)
		}
	}
}

// TestRunCount_RefusesMalformedQuery: a malformed query fails before the
// config loads, with the refusal and fix 'csl search' gives, with and
// without --docs. The env is isolated and the daemon kept out, so a query
// the check let through fails on something else and reads nothing real.
func TestRunCount_RefusesMalformedQuery(t *testing.T) {
	keepCountFlags(t)
	configtest.Isolate(t, t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	keepCountInProcess(t)
	tests := []struct{ query, want string }{
		{query: "  ", want: "query is empty; put the text to search for in the <pattern> argument"},
		{
			query: `"`,
			want:  "only quote characters; put the search term itself in the <pattern> argument;",
		},
		{query: `foo "bar`, want: "unbalanced double quote; close the phrase"},
		{query: `foo\`, want: "lone backslash; double it"},
	}
	for _, docs := range []bool{false, true} {
		countDocsFlag = docs
		for _, tt := range tests {
			err := runCount(&cobra.Command{}, []string{tt.query})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("csl count %q (--docs=%t): err = %v, want it to contain %q",
					tt.query, docs, err, tt.want)
			}
		}
	}
}

// TestRunDocs_RefusesWorktree: --docs with --worktree is refused before the
// command runs, in the same words for count and search.
func TestRunDocs_RefusesWorktree(t *testing.T) {
	setupTestConfig(t, "dirs: []\n")
	keepCountFlags(t)
	keepSearchFlags(t)
	want := "if any flags in the group [docs worktree] are set none of the others can be; " +
		"[docs worktree] were all set"
	for _, c := range []struct {
		cmd *cobra.Command
		wt  *worktreeFlags
	}{
		{countCmd, &countWorktree},
		{searchCmd, &searchWorktreeFlags},
	} {
		t.Cleanup(func() {
			c.wt.arg = ""
			for _, name := range []string{"docs", "worktree"} {
				c.cmd.Flags().Lookup(name).Changed = false
			}
		})
		_, err := runCLI(t, c.cmd.Name(), lexicaltest.DocsMarker, "--docs", "--worktree", ".")
		if err == nil || err.Error() != want {
			t.Errorf("csl %s --docs --worktree: err = %v, want %q", c.cmd.Name(), err, want)
		}
	}
}
