package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
	"github.com/mad01/thismoon/tools/suspenders/internal/history"
)

// TestAddBlocked_keepsDistinctCasings pins the collection rule for the
// cleanup path: the rewriter replaces case-sensitively, so every casing of
// a blocked name must be collected as its own replacement string.
func TestAddBlocked_keepsDistinctCasings(t *testing.T) {
	h := &historyFindings{
		secrets: make(map[string][]secretscan.Finding),
		blocked: make(map[string][]string),
	}
	c := history.Commit{Hash: "abc123"}

	h.addBlocked(c, []string{"AcmeCorp", "acmecorp"})
	h.addBlocked(c, []string{"AcmeCorp"}) // duplicate across calls is dropped

	got := h.blocked[c.Hash]
	if len(got) != 2 || got[0] != "AcmeCorp" || got[1] != "acmecorp" {
		t.Errorf("expected [AcmeCorp acmecorp], got %v", got)
	}
}

// gitCommitAll stages everything in dir and commits it, with a fixed
// identity, no signing and no hooks, so the test never depends on the user's
// git config.
func gitCommitAll(t *testing.T, dir, message string) {
	t.Helper()
	base := []string{
		"-C", dir,
		"-c", "user.name=Test",
		"-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false",
		"-c", "gc.auto=0",
		"-c", "core.hooksPath=/dev/null",
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", message}} {
		out, err := exec.Command("git", append(base, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// TestHistory_honorsPerRepoGuardConfig: history scan and clean must use the
// same guard config as the commit hook and scan, so a blocked word listed
// only in the repo's .suspenders.yaml is found in history and collected as a
// replacement. The per-repo file stays untracked so the name appears in
// history only in the committed file.
func TestHistory_honorsPerRepoGuardConfig(t *testing.T) {
	root := t.TempDir()
	initTestRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, "notes.txt"),
		[]byte("see repo-secret-name for details\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommitAll(t, root, "add notes")
	repoCfg := "guard:\n  blocked_words:\n    - repo-secret-name\n"
	if err := os.WriteFile(filepath.Join(root, ".suspenders.yaml"),
		[]byte(repoCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Guard: config.GuardConfig{Enabled: true}}

	t.Run("scan finds the per-repo blocked word", func(t *testing.T) {
		results, err := scanHistory(root, cfg, "HEAD")
		if err != nil {
			t.Fatalf("scanHistory: %v", err)
		}
		var blocked []string
		for _, c := range results.commits {
			blocked = append(blocked, results.blocked[c.Hash]...)
		}
		if !slices.Equal(blocked, []string{"repo-secret-name"}) {
			t.Errorf("blocked = %v, want [repo-secret-name]", blocked)
		}
	})

	t.Run("clean collects it as a replacement", func(t *testing.T) {
		rw, err := buildRewriter(root, cfg)
		if err != nil {
			t.Fatalf("buildRewriter: %v", err)
		}
		if !slices.Contains(rw.Replacements, "repo-secret-name") {
			t.Errorf("replacements = %v, want repo-secret-name among them", rw.Replacements)
		}
	})
}

// TestHistory_brokenRepoConfigFails: history scan and clean must stop at the
// guard on a .suspenders.yaml that does not parse, with an error naming the
// file, instead of building the guard from the global lists only.
func TestHistory_brokenRepoConfigFails(t *testing.T) {
	xdgConfig(t, "")
	root := t.TempDir()
	initTestRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, "notes.txt"),
		[]byte("nothing to see\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommitAll(t, root, "add notes")
	p := writeBrokenRepoConfig(t, root)
	cfg := &config.Config{Guard: config.GuardConfig{Enabled: true}}

	wantErr := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("got nil, want an error for the broken per-repo config")
		}
		for _, want := range []string{"guard check failed", p, "run again"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	}

	t.Run("scan", func(t *testing.T) {
		_, err := scanHistory(root, cfg, "HEAD")
		wantErr(t, err)
	})
	t.Run("clean", func(t *testing.T) {
		_, err := buildRewriter(root, cfg)
		wantErr(t, err)
	})
}

// writeNestedFile writes content to name under root, creating its directory.
func writeNestedFile(t *testing.T, root, name, content string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestHistory_reportsBlockedNamesInPaths: history scan checks the path of
// each file a commit adds, renames, or changes the type of, as the staged
// guard does, and marks the finding as a path. A modified file keeps its
// path, and an allow phrase still applies. clean does not collect a path
// match as a replacement and says it is left for the user.
func TestHistory_reportsBlockedNamesInPaths(t *testing.T) {
	root := t.TempDir()
	initTestRepo(t, root)
	writeNestedFile(t, root, "docs/zorbl-plan.md", "plain\n")
	writeNestedFile(t, root, "notes/dotfiles-zorbl.md", "sanctioned\n")
	gitCommitAll(t, root, "c1 add")
	writeNestedFile(t, root, "other.txt", "other\n")
	gitCommitAll(t, root, "c2 add other")
	if err := os.Rename(filepath.Join(root, "other.txt"),
		filepath.Join(root, "zorbl-other.txt")); err != nil {
		t.Fatal(err)
	}
	gitCommitAll(t, root, "c3 rename")
	if err := os.Symlink("target", filepath.Join(root, "zorbl-link")); err != nil {
		t.Fatal(err)
	}
	gitCommitAll(t, root, "c4 symlink")
	if err := os.Remove(filepath.Join(root, "zorbl-link")); err != nil {
		t.Fatal(err)
	}
	writeNestedFile(t, root, "zorbl-link", "plain file\n")
	writeNestedFile(t, root, "docs/zorbl-plan.md", "plain\nmore\n")
	gitCommitAll(t, root, "c5 typechange and modify")
	cfg := &config.Config{Guard: config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"zorbl"},
		AllowPhrases: []string{"dotfiles-zorbl"},
	}}

	results, err := scanHistory(root, cfg, "HEAD")
	if err != nil {
		t.Fatalf("scanHistory: %v", err)
	}
	var got []string
	for _, c := range results.commits {
		if len(results.blocked[c.Hash]) > 0 {
			t.Errorf("%s: content matches %v, want none", c.Subject, results.blocked[c.Hash])
		}
		for _, f := range results.blockedPaths[c.Hash] {
			got = append(got, c.Subject+" "+f.Path+" "+f.Match)
		}
	}
	want := []string{
		"c1 add docs/zorbl-plan.md zorbl",
		"c3 rename zorbl-other.txt zorbl",
		"c4 symlink zorbl-link zorbl",
		"c5 typechange and modify zorbl-link zorbl",
	}
	if !slices.Equal(got, want) {
		t.Errorf("path findings:\n got %q\nwant %q", got, want)
	}

	note := pathsLeftNote(results)
	for _, w := range []string{
		"does not rewrite file paths", "docs/zorbl-plan.md", "zorbl-other.txt",
	} {
		if !strings.Contains(note, w) {
			t.Errorf("clean note %q does not contain %q", note, w)
		}
	}
	rw, err := buildRewriter(root, cfg)
	if err != nil {
		t.Fatalf("buildRewriter: %v", err)
	}
	if len(rw.Replacements) > 0 {
		t.Errorf("replacements = %v, want none for a match only in a path", rw.Replacements)
	}
}

// TestHistory_scansTextGitShowsAsBinary: a text file with a -diff attribute
// shows as "Binary files differ" in git log, yet history scan finds a secret
// and a blocked name in it, located by path and line. The inline ignore
// marker and an allow phrase still apply, and a large such file is listed
// as skipped.
func TestHistory_scansTextGitShowsAsBinary(t *testing.T) {
	root := t.TempDir()
	initTestRepo(t, root)
	writeNestedFile(t, root, ".gitattributes", "*.txt -diff\n")
	writeNestedFile(t, root, "notes.txt", "hello\nthe zorbl plan\n"+
		"token=ghp_aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5\n")
	writeNestedFile(t, root, "quiet.txt", "dotfiles-ZORBL\n"+
		"token=ghp_aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5 # suspenders:ignore\n")
	writeNestedFile(t, root, "big.txt", strings.Repeat("a", 1<<20)+"\n")
	gitCommitAll(t, root, "add notes")
	cfg := &config.Config{Guard: config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"zorbl"},
		AllowPhrases: []string{"dotfiles-zorbl"},
	}}

	results, err := scanHistory(root, cfg, "HEAD")
	if err != nil {
		t.Fatalf("scanHistory: %v", err)
	}
	if len(results.commits) != 1 {
		t.Fatalf("commits with findings = %d, want 1", len(results.commits))
	}
	c := results.commits[0]
	var located []string
	for _, f := range results.secrets[c.Hash] {
		located = append(located, fmt.Sprintf("%s:%d %s", f.File, f.Line, f.Rule.ID))
	}
	if !slices.Contains(located, "notes.txt:3 github-pat-classic") {
		t.Errorf("secrets = %v, want notes.txt:3 github-pat-classic", located)
	}
	for _, l := range located {
		if strings.HasPrefix(l, "quiet.txt") {
			t.Errorf("finding %s on a line with an ignore marker", l)
		}
	}
	if !slices.Equal(results.blocked[c.Hash], []string{"zorbl"}) {
		t.Errorf("blocked = %v, want [zorbl] once, from notes.txt", results.blocked[c.Hash])
	}
	if len(results.skipped) != 1 || !strings.Contains(results.skipped[0], ":big.txt (") {
		t.Errorf("skipped = %v, want big.txt", results.skipped)
	}
}

// TestHistory_honorsGuardFilePatterns: history scan checks blocked names only
// in the files guard.file_patterns select, in their content and their paths,
// as the staged guard does. A secret is found in any file, a commit message
// is always checked, and clean does not collect a name found only in a file
// the patterns leave out.
func TestHistory_honorsGuardFilePatterns(t *testing.T) {
	root := t.TempDir()
	initTestRepo(t, root)
	writeNestedFile(t, root, "a.go", "package a\n// the zorbl plan\n")
	writeNestedFile(t, root, "notes.md", "quuxly notes\n"+
		"token=ghp_aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5\n")
	writeNestedFile(t, root, "zorbl-notes.md", "plain\n")
	gitCommitAll(t, root, "c1 add")
	writeNestedFile(t, root, "notes.md", "zorbl again\n")
	gitCommitAll(t, root, "c2 notes only")
	writeNestedFile(t, root, "plain.txt", "plain\n")
	gitCommitAll(t, root, "c3 zorbl in the message")
	writeNestedFile(t, root, "lib/zorbl-x.go", "package lib\n")
	gitCommitAll(t, root, "c4 go path")
	cfg := &config.Config{Guard: config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"zorbl", "quuxly"},
		FilePatterns: []string{"*.go"},
	}}

	results, err := scanHistory(root, cfg, "HEAD")
	if err != nil {
		t.Fatalf("scanHistory: %v", err)
	}
	want := []string{
		"c1 add secret notes.md:2",
		"c1 add zorbl",
		"c3 zorbl in the message zorbl",
		"c4 go path path lib/zorbl-x.go",
	}
	if got := findingLines(results); !slices.Equal(got, want) {
		t.Errorf("findings:\n got %q\nwant %q", got, want)
	}

	rw, err := buildRewriter(root, cfg)
	if err != nil {
		t.Fatalf("buildRewriter: %v", err)
	}
	if slices.Contains(rw.Replacements, "quuxly") {
		t.Errorf("replacements = %v, want no quuxly, found only in notes.md", rw.Replacements)
	}
}

// findingLines returns one sorted line per finding: the commit subject, then
// the blocked name, the path with a blocked name, or the secret's location.
func findingLines(results *historyFindings) []string {
	var lines []string
	for _, c := range results.commits {
		for _, m := range results.blocked[c.Hash] {
			lines = append(lines, c.Subject+" "+m)
		}
		for _, f := range results.blockedPaths[c.Hash] {
			lines = append(lines, c.Subject+" path "+f.Path)
		}
		for _, f := range results.secrets[c.Hash] {
			lines = append(lines, fmt.Sprintf("%s secret %s:%d", c.Subject, f.File, f.Line))
		}
	}
	slices.Sort(lines)
	return slices.Compact(lines) // one line can match several secret rules
}
