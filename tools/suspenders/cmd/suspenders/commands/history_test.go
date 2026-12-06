package commands

import (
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
