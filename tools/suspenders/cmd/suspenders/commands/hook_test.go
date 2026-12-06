package commands

import (
	"errors"
	"os"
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
