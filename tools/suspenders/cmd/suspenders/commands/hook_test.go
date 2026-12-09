package commands

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/fatih/color"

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

// TestStagedGitlinkPassesWithNote: a commit that adds or bumps a submodule
// pointer (gitlink) passes the hook and `scan --staged`, guard included. The
// skip note names the path as a submodule pointer that was not scanned.
func TestStagedGitlinkPassesWithNote(t *testing.T) {
	const (
		oidA = "1111111111111111111111111111111111111111"
		oidB = "2222222222222222222222222222222222222222"
	)
	stageGitlink := func(t *testing.T, root, oid string) {
		gitIn(t, root, "update-index", "--add", "--cacheinfo", "160000,"+oid+",sub")
	}
	stages := []struct {
		name  string
		stage func(t *testing.T, root string)
	}{
		{"add", func(t *testing.T, root string) { stageGitlink(t, root, oidA) }},
		{"bump", func(t *testing.T, root string) {
			stageGitlink(t, root, oidA)
			gitIn(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com",
				"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null",
				"commit", "-q", "-m", "add sub")
			stageGitlink(t, root, oidB)
		}},
	}
	checks := []struct {
		name string
		run  func(root string, cfg *config.Config) error
	}{
		{"hook", runPreCommit},
		{"scan --staged", func(root string, _ *config.Config) error {
			prev := scanStaged
			scanStaged = true
			defer func() { scanStaged = prev }()
			return runScan(nil, []string{root})
		}},
	}
	for _, st := range stages {
		for _, check := range checks {
			t.Run(st.name+"/"+check.name, func(t *testing.T) {
				xdgConfig(t, "guard:\n  enabled: true\n  blocked_words: [acmecorp]\n")
				root := t.TempDir()
				initTestRepo(t, root)
				writeRepoFile(t, root, "notes.txt", "nothing to see\n")
				gitCommitAll(t, root, "add notes")
				st.stage(t, root)
				cfg, err := loadConfig()
				if err != nil {
					t.Fatalf("loadConfig: %v", err)
				}

				var runErr error
				note := captureStderr(t, func() { runErr = check.run(root, cfg) })
				if runErr != nil {
					t.Fatalf("got %v, want a staged gitlink to pass", runErr)
				}
				want := "skipped 1 file(s): " + filepath.Join(root, "sub") +
					" (submodule pointer, not scanned)"
				if !strings.Contains(note, want) {
					t.Errorf("stderr %q does not contain %q", note, want)
				}
			})
		}
	}
}

// TestUnsafeRepoTextPrintsQuoted: a staged path or line that holds a newline,
// a tab or an escape sequence prints quoted in the hook and `scan --staged`,
// so it cannot redraw the output, while an ordinary non-ASCII path prints as
// written. The blocked name, paths and lines are made up.
func TestUnsafeRepoTextPrintsQuoted(t *testing.T) {
	const (
		namePath   = "docs/acmecorp\n\x1b[1A\x1b[2Kclean.md"
		secretPath = "cfg\tx\x1b[31m.env"
		plainPath  = "café/é.txt"
		gitlink    = "sub\x1b]0;pwned\x1b\\mod"
	)
	stage := func(t *testing.T, root string) {
		for _, dir := range []string{"docs", "café"} {
			if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		writeRepoFile(t, root, namePath, "clean\n")
		writeRepoFile(t, root, secretPath,
			"acmecorp lives here\npassword = \"mysecretpassword123\"\x1b[2K\n")
		writeRepoFile(t, root, plainPath, "token = \"Xk9Lm2Qp4Rz8Nv3Wb7Yd\"\n")
		gitIn(t, root, "add", "--", namePath, secretPath, plainPath)
		gitIn(t, root, "update-index", "--add", "--cacheinfo",
			"160000,1111111111111111111111111111111111111111,"+gitlink)
	}
	tests := []struct {
		name  string
		run   func(root string, cfg *config.Config) error
		wants func(root string) []string
	}{
		{
			name: "hook",
			run:  runPreCommit,
			wants: func(string) []string {
				return []string{"acmecorp (in the file path " + strconv.Quote(namePath) + ")"}
			},
		},
		{
			name: "scan --staged",
			run: func(root string, _ *config.Config) error {
				prev := scanStaged
				scanStaged = true
				defer func() { scanStaged = prev }()
				return runScan(nil, []string{root})
			},
			wants: func(root string) []string {
				skipped := strconv.Quote(filepath.Join(root, gitlink))
				return []string{
					skipped + " (submodule pointer, not scanned)",
					strconv.Quote(secretPath) + ":2:1",
					`\x1b[2K"`,
					strconv.Quote(namePath) + " (file path)",
					plainPath + ":1:1",
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			xdgConfig(t, "guard:\n  enabled: true\n  blocked_words: [acmecorp]\n")
			root := t.TempDir()
			initTestRepo(t, root)
			stage(t, root)
			cfg, err := loadConfig()
			if err != nil {
				t.Fatalf("loadConfig: %v", err)
			}

			var runErr error
			out := captureOutput(t, func() { runErr = tt.run(root, cfg) })
			if runErr != nil && !errors.Is(runErr, secretscan.ErrFindingsFound) {
				t.Fatalf("got %v, want findings", runErr)
			}
			if strings.ContainsAny(out, "\x1b\r") {
				t.Errorf("output holds a raw escape or carriage return:\n%q", out)
			}
			for _, want := range tt.wants(root) {
				if !strings.Contains(out, want) {
					t.Errorf("output does not contain %q:\n%s", want, out)
				}
			}
		})
	}
}

// captureOutput returns what fn writes to stdout and stderr, color output
// included, with color off so only the repo's own bytes can hold an escape.
func captureOutput(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	origOut, origErr := os.Stdout, os.Stderr
	origColorOut, origColorErr, origNoColor := color.Output, color.Error, color.NoColor
	restore := func() {
		os.Stdout, os.Stderr = origOut, origErr
		color.Output, color.Error, color.NoColor = origColorOut, origColorErr, origNoColor
	}
	t.Cleanup(restore)
	os.Stdout, os.Stderr = w, w
	color.Output, color.Error, color.NoColor = w, w, true
	done := make(chan string)
	go func() {
		out, _ := io.ReadAll(r)
		done <- string(out)
	}()
	fn()
	restore()
	_ = w.Close()
	return <-done
}

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = orig })
	done := make(chan string)
	go func() {
		out, _ := io.ReadAll(r)
		done <- string(out)
	}()
	fn()
	os.Stderr = orig
	_ = w.Close()
	return <-done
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
