package commands

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
)

// TestRunHookRun_malformedConfigFails covers finding 8: a present-but-broken
// config.yaml must fail the hook run (fail-closed) rather than being swallowed,
// which would silently disable the guard and external hooks on every commit.
// config.Load errors before any git work, so no repo is needed.
func TestRunHookRun_malformedConfigFails(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	cfgDir := filepath.Join(dir, "suspenders")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// scan.enabled is a *bool; a string value makes config parsing fail.
	bad := []byte("scan:\n  enabled: not-a-bool\n")
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), bad, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runHookRun(nil, []string{"pre-commit"}); err == nil {
		t.Fatal("expected hook run to fail on malformed config, got nil")
	}
}

// TestRunPreCommit_guardErrorBlocks: a guard check that errors must block the
// commit like an unreadable staged file does (tools/suspenders/docs/adr/0001),
// not warn and let it through. A directory outside any git repo makes the
// guard's `git diff --cached` fail; the scan is off so only the guard can block.
func TestRunPreCommit_guardErrorBlocks(t *testing.T) {
	root := t.TempDir()
	// Stop git's repo discovery at root, wherever the temp dir lives.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	cfg := &config.Config{
		Scan:  config.ScanConfig{Enabled: new(false)},
		Guard: config.GuardConfig{Enabled: true, BlockedWords: []string{"acmecorp"}},
	}

	err := runPreCommit(root, cfg)
	if err == nil {
		t.Fatal("runPreCommit with a failing guard check returned nil, want an error")
	}
	if errors.Is(err, secretscan.ErrFindingsFound) {
		t.Errorf("err = %v, want a check failure (exit 2), not a findings block", err)
	}
	for _, want := range []string{"guard check failed", "git diff", "--no-verify"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// TestRunPreCommit_brokenRepoConfigBlocks: a .suspenders.yaml that does not
// parse must block the commit, not fall back to the global guard lists and
// drop the names the repo guards. The scan is off so only the guard can block.
func TestRunPreCommit_brokenRepoConfigBlocks(t *testing.T) {
	xdgConfig(t, "")
	root := t.TempDir()
	initTestRepo(t, root)
	p := writeBrokenRepoConfig(t, root)
	cfg := &config.Config{
		Scan:  config.ScanConfig{Enabled: new(false)},
		Guard: config.GuardConfig{Enabled: true, BlockedWords: []string{"acmecorp"}},
	}

	err := runPreCommit(root, cfg)
	if err == nil {
		t.Fatal("runPreCommit with a broken per-repo config returned nil, want an error")
	}
	if errors.Is(err, secretscan.ErrFindingsFound) {
		t.Errorf("err = %v, want a check failure (exit 2), not a findings block", err)
	}
	for _, want := range []string{"guard check failed", p, "--no-verify"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

// TestRunPreCommit_filePatternsNonASCIIName: a pre-commit hook on *.go runs
// when the only staged Go file has a non-ASCII name. git quotes such a name
// in a line-based list, which hid it from the pattern and skipped the hook.
func TestRunPreCommit_filePatternsNonASCIIName(t *testing.T) {
	root := t.TempDir()
	initTestRepo(t, root)
	gitIn(t, root, "config", "core.quotePath", "true")
	writeRepoFile(t, root, "café.go", "package x\n")
	gitIn(t, root, "add", "café.go")
	cfg := &config.Config{
		Scan: config.ScanConfig{Enabled: new(false)},
		Hooks: config.HooksConfig{PreCommit: []config.ExternalHook{
			{Name: "go", Command: "touch ran-go", FilePatterns: []string{"*.go"}},
		}},
	}

	if err := runPreCommit(root, cfg); err != nil {
		t.Fatalf("runPreCommit() = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "ran-go")); err != nil {
		t.Errorf("hook on *.go did not run for café.go: %v", err)
	}
}

// TestRunPostMerge_filePatterns: a post-merge hook with file_patterns runs
// only when the merge changed a matching file. ORIG_HEAD is set the way git
// merge leaves it; a squash merge stages its result with ORIG_HEAD at HEAD.
// When git cannot list the files, the hook runs instead of being skipped.
func TestRunPostMerge_filePatterns(t *testing.T) {
	tests := []struct {
		name   string
		merge  func(t *testing.T, root, before string)
		wantGo bool
		wantMD bool
	}{
		{
			name: "merge changed a doc",
			merge: func(t *testing.T, root, before string) {
				writeRepoFile(t, root, "notes.md", "two\n")
				gitCommitAll(t, root, "docs")
				gitIn(t, root, "update-ref", "ORIG_HEAD", before)
			},
			wantMD: true,
		},
		{
			name: "squash merge staged a go file",
			merge: func(t *testing.T, root, before string) {
				writeRepoFile(t, root, "new.go", "package x\n")
				gitIn(t, root, "add", "new.go")
				gitIn(t, root, "update-ref", "ORIG_HEAD", before)
			},
			wantGo: true,
		},
		{
			name:   "no ORIG_HEAD",
			merge:  func(*testing.T, string, string) {},
			wantGo: true,
			wantMD: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			initTestRepo(t, root)
			writeRepoFile(t, root, "main.go", "package x\n")
			writeRepoFile(t, root, "notes.md", "one\n")
			gitCommitAll(t, root, "init")
			tt.merge(t, root, gitIn(t, root, "rev-parse", "HEAD"))
			cfg := &config.Config{Hooks: config.HooksConfig{PostMerge: []config.ExternalHook{
				{Name: "go", Command: "touch ran-go", FilePatterns: []string{"*.go"}},
				{Name: "md", Command: "touch ran-md", FilePatterns: []string{"*.md"}},
			}}}

			if err := runPostMerge(root, cfg); err != nil {
				t.Fatalf("runPostMerge() = %v", err)
			}
			for marker, want := range map[string]bool{"ran-go": tt.wantGo, "ran-md": tt.wantMD} {
				_, err := os.Stat(filepath.Join(root, marker))
				if ran := err == nil; ran != want {
					t.Errorf("hook ran (%s) = %v, want %v", marker, ran, want)
				}
			}
		})
	}
}

// writeRepoFile writes content to name under dir.
func writeRepoFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gitIn runs git in dir and returns its trimmed output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestDiscoverReposNoDirs: an explicit `dirs: []` used to end in "no
// repositories found in configured directories", which reads as "your
// directories are empty" rather than "there are no directories".
func TestDiscoverReposNoDirs(t *testing.T) {
	xdgConfig(t, "dirs: []\n")

	_, err := discoverRepos()
	if err == nil {
		t.Fatal("discoverRepos() with no dirs must error")
	}
	if !strings.Contains(err.Error(), "config sets no dirs") {
		t.Errorf("error %v does not say the config sets no dirs", err)
	}
}
