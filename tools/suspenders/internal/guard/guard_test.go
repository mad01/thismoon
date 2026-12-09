package guard

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mad01/thismoon/tools/suspenders/internal/config"
)

func initGitRepo(t *testing.T, path string) {
	t.Helper()
	cmd := exec.Command("git", "init", path)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	cmd = exec.Command("git", "-C", path, "config", "user.email", "test@test.com")
	if err := cmd.Run(); err != nil {
		t.Fatalf("git config email: %v", err)
	}
	cmd = exec.Command("git", "-C", path, "config", "user.name", "Test")
	if err := cmd.Run(); err != nil {
		t.Fatalf("git config name: %v", err)
	}
}

func TestCollectNames_blockedWords(t *testing.T) {
	workspace := t.TempDir()
	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{workspace},
		BlockedWords:  []string{"acmecorp", "internal-corp"},
		Allowlist:     nil,
		FilePatterns:  []string{"*.go"},
	})

	names, err := g.CollectNames()
	if err != nil {
		t.Fatalf("CollectNames: %v", err)
	}
	if len(names) < 2 {
		t.Fatalf("expected at least 2 names, got %d: %v", len(names), names)
	}
	found := map[string]bool{}
	for _, n := range names {
		found[n] = true
	}
	if !found["acmecorp"] {
		t.Error("missing blocked word 'acmecorp'")
	}
	if !found["internal-corp"] {
		t.Error("missing blocked word 'internal-corp'")
	}
}

func TestCollectNames_allowlist(t *testing.T) {
	workspace := t.TempDir()
	// Create a repo that matches the allowlist.
	repoPath := filepath.Join(workspace, "grpc", "grpc-go")
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repoPath)

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{workspace},
		BlockedWords:  []string{"corp"},
		Allowlist:     []string{"grpc/grpc-go"},
	})

	names, err := g.CollectNames()
	if err != nil {
		t.Fatalf("CollectNames: %v", err)
	}
	for _, n := range names {
		if n == "grpc/grpc-go" {
			t.Error("allowlisted name should be excluded")
		}
	}
}

func TestCollectNames_allowlistCaseInsensitive(t *testing.T) {
	workspace := t.TempDir()
	repoPath := filepath.Join(workspace, "myorg", "monitoring")
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repoPath)

	// Matching is case-insensitive, so an allowlist entry must suppress a
	// collected name regardless of casing.
	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{workspace},
		BlockedWords:  []string{"AcmeCorp"},
		Allowlist:     []string{"Monitoring", "acmecorp"},
	})

	names, err := g.CollectNames()
	if err != nil {
		t.Fatalf("CollectNames: %v", err)
	}
	for _, n := range names {
		if strings.EqualFold(n, "monitoring") || strings.EqualFold(n, "acmecorp") {
			t.Errorf("allowlisted name %q should be excluded, got %v", n, names)
		}
	}
}

func TestCollectNames_dedupsCasings(t *testing.T) {
	g := New(config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"acmecorp", "AcmeCorp", "ACMECORP"},
	})

	names, err := g.CollectNames()
	if err != nil {
		t.Fatalf("CollectNames: %v", err)
	}
	// The matcher is case-insensitive, so one casing covers all of them.
	if len(names) != 1 {
		t.Errorf("expected 1 deduplicated name, got %v", names)
	}
}

func TestCollectNames_discoversRepos(t *testing.T) {
	workspace := t.TempDir()
	repoPath := filepath.Join(workspace, "myorg", "secret-repo")
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repoPath)

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{workspace},
		BlockedWords:  nil,
	})

	names, err := g.CollectNames()
	if err != nil {
		t.Fatalf("CollectNames: %v", err)
	}
	found := map[string]bool{}
	for _, n := range names {
		found[n] = true
	}
	if !found["myorg"] || !found["secret-repo"] {
		t.Errorf("expected 'myorg' and 'secret-repo' in names, got %v", names)
	}
	if found["myorg/secret-repo"] {
		t.Errorf("combined 'myorg/secret-repo' should not be a name, got %v", names)
	}
}

func TestCollectNames_allowlistFiltersSegments(t *testing.T) {
	workspace := t.TempDir()
	repoPath := filepath.Join(workspace, "myorg", "secret-repo")
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repoPath)

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{workspace},
		Allowlist:     []string{"myorg"},
	})

	names, err := g.CollectNames()
	if err != nil {
		t.Fatalf("CollectNames: %v", err)
	}
	for _, n := range names {
		if n == "myorg" {
			t.Errorf("allowlisted org 'myorg' should be filtered, got %v", names)
		}
	}
}

func TestCheck_detectsMatch(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)

	// Create and commit an initial file so HEAD exists.
	initial := filepath.Join(repoPath, "init.txt")
	if err := os.WriteFile(initial, []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repoPath, "add", "init.txt")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("git", "-C", repoPath, "commit", "-m", "init")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	// Stage a file that mentions a blocked word.
	testFile := filepath.Join(repoPath, "main.go")
	if err := os.WriteFile(testFile, []byte("package main\n// connect to acmecorp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("git", "-C", repoPath, "add", "main.go")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
		FilePatterns:  []string{"*.go"},
	})

	findings, err := g.Check(repoPath)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(findings) == 0 {
		t.Error("expected findings for 'acmecorp' reference")
	}
}

func TestCheck_cleanCommit(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)

	initial := filepath.Join(repoPath, "init.txt")
	if err := os.WriteFile(initial, []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repoPath, "add", "init.txt")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("git", "-C", repoPath, "commit", "-m", "init")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	testFile := filepath.Join(repoPath, "main.go")
	if err := os.WriteFile(testFile, []byte("package main\n// hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("git", "-C", repoPath, "add", "main.go")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
		FilePatterns:  []string{"*.go"},
	})

	findings, err := g.Check(repoPath)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("expected no findings, got %v", findings)
	}
}

// addFile writes content to rel under repoPath and stages it so ls-files
// sees it.
func addFile(t *testing.T, repoPath, rel string, content []byte) {
	t.Helper()
	abs := filepath.Join(repoPath, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, content, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repoPath, "add", rel)
	if err := cmd.Run(); err != nil {
		t.Fatalf("git add %s: %v", rel, err)
	}
}

func TestCheckDir_detectsMatch(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)

	addFile(t, repoPath, "notes.md", []byte("intro\ntalk to AcmeCorp and acmecorp today\n"))
	addFile(t, repoPath, "clean.md", []byte("nothing to see\n"))

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
	})

	findings, err := g.CheckDir(repoPath)
	if err != nil {
		t.Fatalf("CheckDir: %v", err)
	}
	// Each casing is a distinct finding; the history rewrite replaces
	// case-sensitively, so both must surface.
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings (one per casing), got %d: %v", len(findings), findings)
	}
	for i, want := range []string{"AcmeCorp", "acmecorp"} {
		f := findings[i]
		if f.File != "notes.md" || f.Line != 2 {
			t.Errorf("finding %d: expected notes.md:2, got %s:%d", i, f.File, f.Line)
		}
		if f.Match != want {
			t.Errorf("finding %d: expected match %q, got %q", i, want, f.Match)
		}
	}
}

func TestNewMatcher_domainsAndLinks(t *testing.T) {
	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: nil,
		BlockedWords:  []string{"internal.acmecorp.net", "docs.acmecorp.net/runbooks"},
	})

	matcher, err := g.NewMatcher()
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	matches := matcher.Find("see https://internal.acmecorp.net/service for details")
	if len(matches) != 1 || matches[0] != "internal.acmecorp.net" {
		t.Errorf("expected domain match, got %v", matches)
	}

	matches = matcher.Find("runbook: https://docs.acmecorp.net/runbooks/oncall")
	if len(matches) != 1 || matches[0] != "docs.acmecorp.net/runbooks" {
		t.Errorf("expected docs link match, got %v", matches)
	}

	// The dot is matched literally, not as a regex wildcard.
	matches = matcher.Find("internalXacmecorpYnet")
	if len(matches) != 0 {
		t.Errorf("expected no match for non-literal dot, got %v", matches)
	}
}

func TestNewMatcher_wildcard(t *testing.T) {
	g := New(config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"*.acmecorp.net"},
	})

	matcher, err := g.NewMatcher()
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	// The wildcard covers any subdomain and swallows the URL scheme, so
	// cleanup replaces the whole reference up to the entry's literal tail.
	matches := matcher.Find("curl https://internal.acmecorp.net/api now")
	if len(matches) != 1 || matches[0] != "https://internal.acmecorp.net" {
		t.Errorf("expected scheme+host match, got %v", matches)
	}

	matches = matcher.Find("host foo.bar.acmecorp.net down")
	if len(matches) != 1 || matches[0] != "foo.bar.acmecorp.net" {
		t.Errorf("expected subdomain match, got %v", matches)
	}

	// The bare apex has no leading dot, so the wildcard entry does not
	// cover it; block it with its own entry.
	matches = matcher.Find("apex acmecorp.net here")
	if len(matches) != 0 {
		t.Errorf("expected no match for bare apex, got %v", matches)
	}
}

func TestNewMatcher_wordBoundaries(t *testing.T) {
	g := New(config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"her", "corp/tools"},
	})

	matcher, err := g.NewMatcher()
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	// A short blocked word must not match inside ordinary words.
	for _, line := range []string{
		"lower waves complete before higher waves start",
		"the otherDir variable",
		"do it together",
	} {
		if matches := matcher.Find(line); len(matches) != 0 {
			t.Errorf("expected no match in %q, got %v", line, matches)
		}
	}

	// Standalone and punctuation-delimited references still match.
	for _, line := range []string{
		"ask her today",
		"host her.acmecorp.net down",
		"clone git@her:org/repo.git",
		"see corp/tools for the script",
		"https://example.com/corp/tools/blob/main/x",
	} {
		if matches := matcher.Find(line); len(matches) != 1 {
			t.Errorf("expected one match in %q, got %v", line, matches)
		}
	}

	// Word characters adjacent to the name's edges block the match.
	if matches := matcher.Find("acorp/toolset here"); len(matches) != 0 {
		t.Errorf("expected no match for embedded org/repo, got %v", matches)
	}
}

func TestNewMatcher_wildcardEdgesKeepReach(t *testing.T) {
	g := New(config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"*.acmecorp.net"},
	})

	matcher, err := g.NewMatcher()
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	// The leading wildcard still swallows the URL scheme.
	matches := matcher.Find("curl https://internal.acmecorp.net/api now")
	if len(matches) != 1 || matches[0] != "https://internal.acmecorp.net" {
		t.Errorf("expected scheme+host match, got %v", matches)
	}

	// The literal tail now stops at a word boundary: a longer hostname
	// containing the entry as a prefix is not a reference to it.
	if matches := matcher.Find("host foo.acmecorp.network up"); len(matches) != 0 {
		t.Errorf("expected no match inside longer hostname, got %v", matches)
	}
}

func TestNewMatcher_prefersLongestMatch(t *testing.T) {
	g := New(config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"docs.acmecorp.net", "docs.acmecorp.net/runbooks"},
	})

	matcher, err := g.NewMatcher()
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	matches := matcher.Find("link: docs.acmecorp.net/runbooks/oncall")
	if len(matches) != 1 || matches[0] != "docs.acmecorp.net/runbooks" {
		t.Errorf("expected the longer entry to win, got %v", matches)
	}
}

func TestCheckDir_filePatterns(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)

	addFile(t, repoPath, "main.go", []byte("// acmecorp client\n"))
	addFile(t, repoPath, "notes.txt", []byte("acmecorp\n"))

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
		FilePatterns:  []string{"*.go"},
	})

	findings, err := g.CheckDir(repoPath)
	if err != nil {
		t.Fatalf("CheckDir: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding (*.go only), got %d: %v", len(findings), findings)
	}
	if findings[0].File != "main.go" {
		t.Errorf("expected finding in main.go, got %s", findings[0].File)
	}
}

func TestCheckDir_oversizeFileSurfacedAsSkip(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)

	// A tracked file larger than maxFileBytes that mentions a blocked word.
	// Its content must not be scanned, and the skip must be surfaced.
	big := []byte("acmecorp\n" + strings.Repeat("a", maxFileBytes+1))
	addFile(t, repoPath, "big.txt", big)

	var skips []SkippedFile
	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
	})
	g.OnSkip = func(s SkippedFile) { skips = append(skips, s) }

	findings, err := g.CheckDir(repoPath)
	if err != nil {
		t.Fatalf("CheckDir: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("oversize file content should not be scanned, got %v", findings)
	}
	if len(skips) != 1 || filepath.Base(skips[0].Path) != "big.txt" {
		t.Fatalf("expected one skip for big.txt, got %+v", skips)
	}
}

func TestCheckDir_skipsBinary(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)

	addFile(t, repoPath, "blob.bin", append([]byte{0x00, 0x01}, []byte("acmecorp")...))

	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
	})

	findings, err := g.CheckDir(repoPath)
	if err != nil {
		t.Fatalf("CheckDir: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("expected no findings in binary file, got %v", findings)
	}
}

// TestCheckDir_submoduleSurfacedAsSkip: a submodule is a folder git tracks
// as a gitlink. CheckDir read it as a file and failed, so `scan` failed in any
// repo with a submodule. It is now a skip named a submodule pointer, checked
// out or not, and the files beside it are still checked.
func TestCheckDir_submoduleSurfacedAsSkip(t *testing.T) {
	for _, deinit := range []bool{false, true} {
		sub := committedRepo(t)
		addFile(t, sub, "inner.txt", []byte("acmecorp\n"))
		runGit(t, sub, "commit", "-q", "-m", "inner")
		repoPath := committedRepo(t)
		runGit(t, repoPath, "-c", "protocol.file.allow=always",
			"submodule", "--quiet", "add", sub, "sub")
		runGit(t, repoPath, "commit", "-q", "-m", "add sub")
		if deinit {
			// What a clone without --recurse-submodules leaves: an empty folder.
			runGit(t, repoPath, "submodule", "--quiet", "deinit", "-f", "sub")
		}
		addFile(t, repoPath, "beside.md", []byte("acmecorp\n"))

		var skips []SkippedFile
		g := New(config.GuardConfig{
			Enabled:       true,
			WorkspaceDirs: []string{t.TempDir()},
			BlockedWords:  []string{"acmecorp"},
		})
		g.OnSkip = func(s SkippedFile) { skips = append(skips, s) }
		findings, err := g.CheckDir(repoPath)
		if err != nil {
			t.Fatalf("deinit=%v: CheckDir: %v", deinit, err)
		}
		if len(findings) != 1 || findings[0].File != "beside.md" {
			t.Errorf("deinit=%v: findings = %+v, want one in beside.md", deinit, findings)
		}
		want := []SkippedFile{
			{Path: filepath.Join(repoPath, "sub"), Reason: "submodule pointer, not scanned"},
		}
		if !slices.Equal(skips, want) {
			t.Errorf("deinit=%v: skips = %+v, want %+v", deinit, skips, want)
		}
	}
}

// TestCheckDir_symlinkChecksLinkText: git tracks a symlink as its link text.
// CheckDir followed the link, so a link to a folder failed the check, a file
// outside the repo was checked as repo content, a dangling link was skipped,
// and a blocked name in the link text passed. It now checks the link text as
// the file's one line and reads nothing through the link.
func TestCheckDir_symlinkChecksLinkText(t *testing.T) {
	outside := t.TempDir()
	tests := []struct {
		name   string
		target string
		want   []Finding
	}{
		{"link to a folder", outside, nil},
		{
			"link to a file outside the repo",
			writeOutside(t, outside, "notes.txt", "acmecorp\n"),
			nil,
		},
		{"dangling link", filepath.Join(outside, "missing.txt"), nil},
		{
			"blocked name in the link text",
			writeOutside(t, outside, "acmecorp/plain.txt", "plain\n"),
			[]Finding{{Match: "acmecorp", File: "link", Line: 1}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoPath := t.TempDir()
			initGitRepo(t, repoPath)
			if err := os.Symlink(tt.target, filepath.Join(repoPath, "link")); err != nil {
				t.Fatal(err)
			}
			runGit(t, repoPath, "add", "link")

			var skips []SkippedFile
			g := New(config.GuardConfig{
				Enabled:       true,
				WorkspaceDirs: []string{t.TempDir()},
				BlockedWords:  []string{"acmecorp"},
			})
			g.OnSkip = func(s SkippedFile) { skips = append(skips, s) }
			findings, err := g.CheckDir(repoPath)
			if err != nil {
				t.Fatalf("CheckDir: %v", err)
			}
			if !slices.Equal(findings, tt.want) {
				t.Errorf("findings = %+v, want %+v", findings, tt.want)
			}
			if len(skips) != 0 {
				t.Errorf("skips = %+v, want none", skips)
			}
		})
	}
}

// writeOutside writes content to rel under dir, a folder outside any repo,
// and returns its path.
func writeOutside(t *testing.T, dir, rel, content string) string {
	t.Helper()
	abs := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return abs
}

// TestCheckDir_skipOnStderrIsTermSafe: with no OnSkip a skip prints to
// stderr. A path or reason with a newline or an escape sequence prints quoted,
// so a crafted file name cannot redraw the terminal; an ordinary one prints as
// is.
func TestCheckDir_skipOnStderrIsTermSafe(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)
	crafted, plain := "a\n\x1b[2Kb.txt", "plain.txt"
	for _, name := range []string{crafted, plain} {
		addFile(t, repoPath, name, []byte("x\n"))
		if err := os.Remove(filepath.Join(repoPath, name)); err != nil {
			t.Fatal(err)
		}
	}
	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
	})

	got := captureStderr(t, func() {
		if _, err := g.CheckDir(repoPath); err != nil {
			t.Errorf("CheckDir: %v", err)
		}
	})
	craftedAbs, plainAbs := filepath.Join(repoPath, crafted), filepath.Join(repoPath, plain)
	want := "suspenders: skipped " + strconv.Quote(craftedAbs) + " (" +
		strconv.Quote("unreadable: lstat "+craftedAbs+": no such file or directory") + ")\n" +
		"suspenders: skipped " + plainAbs +
		" (unreadable: lstat " + plainAbs + ": no such file or directory)\n"
	if got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	t.Cleanup(func() { os.Stderr = orig })
	os.Stderr = w
	fn()
	os.Stderr = orig
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestStagedFiles(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)

	f := filepath.Join(repoPath, "test.go")
	if err := os.WriteFile(f, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repoPath, "add", "test.go")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	files, err := StagedFiles(repoPath)
	if err != nil {
		t.Fatalf("StagedFiles: %v", err)
	}
	if len(files) != 1 || files[0] != "test.go" {
		t.Errorf("expected [test.go], got %v", files)
	}
}

// TestStagedFiles_nonASCIIName: git quotes a name with non-ASCII bytes in a
// line-based list, which hid it from a hook's *.go pattern. core.quotePath is
// set so a global git config cannot turn the quoting off and hide the fault.
func TestStagedFiles_nonASCIIName(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)
	if err := exec.Command("git", "-C", repoPath, "config", "core.quotePath", "true").Run(); err != nil {
		t.Fatal(err)
	}
	addFile(t, repoPath, "café.go", []byte("package main\n"))

	files, err := StagedFiles(repoPath)
	if err != nil {
		t.Fatalf("StagedFiles: %v", err)
	}
	if len(files) != 1 || files[0] != "café.go" {
		t.Errorf("StagedFiles() = %q, want [café.go]", files)
	}
}

// TestCheck_gitErrorNamesReason: when git rejects a pathspec, the error
// carries git's reason, not only its exit status.
func TestCheck_gitErrorNamesReason(t *testing.T) {
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)
	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
		FilePatterns:  []string{":(nosuchmagic)*.go"},
	})

	for name, check := range map[string]func(string) ([]Finding, error){
		"Check":    g.Check,
		"CheckDir": g.CheckDir,
	} {
		_, err := check(repoPath)
		if err == nil {
			t.Fatalf("%s with a rejected pathspec returned nil, want an error", name)
		}
		if !strings.Contains(err.Error(), "nosuchmagic") {
			t.Errorf("%s error %q does not name the rejected pathspec", name, err)
		}
	}
}

// TestGitReason: the reason is the first non-empty stderr line, cut to a
// bound without splitting a UTF-8 sequence.
func TestGitReason(t *testing.T) {
	long := strings.Repeat("a", maxGitReasonBytes-1) + "é tail"
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "first line",
			err:  &exec.ExitError{Stderr: []byte("\nfatal: bad pathspec\nusage: more\n")},
			want: ": fatal: bad pathspec",
		},
		{
			name: "cut to the bound",
			err:  &exec.ExitError{Stderr: []byte(long)},
			want: ": " + strings.Repeat("a", maxGitReasonBytes-1) + "...",
		},
		{name: "empty stderr", err: &exec.ExitError{}, want: ""},
		{name: "not an exit error", err: os.ErrNotExist, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gitReason(tt.err); got != tt.want {
				t.Errorf("gitReason() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestMatcher_allowPhrasesNeutralizeCompound: a sanctioned compound that
// contains a blocked name passes, in any casing, while the bare name
// elsewhere on the same line still matches. Blank phrases are ignored rather
// than blanking every character.
func TestMatcher_allowPhrasesNeutralizeCompound(t *testing.T) {
	g := New(config.GuardConfig{
		Enabled:      true,
		BlockedWords: []string{"acmecorp"},
		AllowPhrases: []string{"dotfiles-acmecorp", "", "  "},
	})
	matcher, err := g.NewMatcher()
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	if m := matcher.Find("clone dotfiles-acmecorp then Dotfiles-AcmeCorp"); len(m) != 0 {
		t.Errorf("sanctioned compound matched: %v", m)
	}
	m := matcher.Find("dotfiles-acmecorp mirrors acmecorp upstream")
	if len(m) != 1 || m[0] != "acmecorp" {
		t.Errorf("Find = %v, want the bare name only", m)
	}
}

// runGit runs git in dir and fails the test on an error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	base := []string{
		"-C", dir,
		"-c", "user.name=Test",
		"-c", "user.email=test@test.com",
		"-c", "commit.gpgsign=false",
	}
	if out, err := exec.Command("git", append(base, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// committedRepo returns a repo with one commit, so a staged diff has a HEAD
// to compare with.
func committedRepo(t *testing.T) string {
	t.Helper()
	repoPath := t.TempDir()
	initGitRepo(t, repoPath)
	addFile(t, repoPath, "init.txt", []byte("init\n"))
	runGit(t, repoPath, "commit", "-q", "-m", "init")
	return repoPath
}

// checkAcmecorp runs Check with "acmecorp" as the only blocked word.
func checkAcmecorp(t *testing.T, repoPath string) []Finding {
	t.Helper()
	g := New(config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
	})
	findings, err := g.Check(repoPath)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return findings
}

// TestCheck_addedLineStartingWithPlusPlus: git shows an added "++ x" as
// "+++ x", which starts like a file header, and the guard still checks it.
func TestCheck_addedLineStartingWithPlusPlus(t *testing.T) {
	repoPath := committedRepo(t)
	addFile(t, repoPath, "main.go", []byte("++ acmecorp\n"))

	findings := checkAcmecorp(t, repoPath)
	if len(findings) != 1 || findings[0].Match != "acmecorp" {
		t.Errorf("findings = %v, want acmecorp", findings)
	}
}

// TestCheck_ignoresDiffConfig: diff settings in the repo's config, its
// attributes or the environment cannot change the lines the guard checks.
func TestCheck_ignoresDiffConfig(t *testing.T) {
	tests := []struct {
		name   string
		config [][2]string
		attrs  string
		env    [2]string
	}{
		{name: "external diff", config: [][2]string{{"diff.external", "true"}}},
		{name: "external diff from the environment", env: [2]string{"GIT_EXTERNAL_DIFF", "true"}},
		{
			name:   "diff driver command",
			config: [][2]string{{"diff.hide.command", "true"}},
			attrs:  "*.go diff=hide\n",
		},
		{
			name:   "textconv filter",
			config: [][2]string{{"diff.hide.textconv", "sed s/acmecorp/clean/"}},
			attrs:  "*.go diff=hide\n",
		},
		{name: "color.diff always", config: [][2]string{{"color.diff", "always"}}},
		{name: "color.ui always", config: [][2]string{{"color.ui", "always"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoPath := committedRepo(t)
			for _, kv := range tt.config {
				runGit(t, repoPath, "config", kv[0], kv[1])
			}
			if tt.attrs != "" {
				attrs := filepath.Join(repoPath, ".gitattributes")
				if err := os.WriteFile(attrs, []byte(tt.attrs), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.env[0] != "" {
				t.Setenv(tt.env[0], tt.env[1])
			}
			addFile(t, repoPath, "main.go", []byte("// connect to acmecorp\n"))

			findings := checkAcmecorp(t, repoPath)
			if len(findings) != 1 || findings[0].Match != "acmecorp" {
				t.Errorf("findings = %v, want acmecorp", findings)
			}
		})
	}
}

// TestCheck_ignoresSubmoduleDiffSetting: with diff.submodule=diff git prints
// the submodule's own changes for a staged gitlink, content this commit does
// not add, so the guard reads git's one-line form instead.
func TestCheck_ignoresSubmoduleDiffSetting(t *testing.T) {
	sub := committedRepo(t)
	repoPath := committedRepo(t)
	runGit(
		t,
		repoPath,
		"-c",
		"protocol.file.allow=always",
		"submodule",
		"--quiet",
		"add",
		sub,
		"sub",
	)
	runGit(t, repoPath, "commit", "-q", "-m", "add sub")

	subCheckout := filepath.Join(repoPath, "sub")
	addFile(t, subCheckout, "f.txt", []byte("acmecorp\n"))
	runGit(t, subCheckout, "commit", "-q", "-m", "sub change")
	runGit(t, repoPath, "add", "sub")
	runGit(t, repoPath, "config", "diff.submodule", "diff")

	if findings := checkAcmecorp(t, repoPath); len(findings) != 0 {
		t.Errorf("findings = %v, want none for content inside the submodule", findings)
	}
}

// TestCheck_lineOver64KiB: a line past the line reader's default 64 KiB cap
// used to end the check early, so a blocked name after it passed.
func TestCheck_lineOver64KiB(t *testing.T) {
	repoPath := committedRepo(t)
	content := strings.Repeat("a", 70*1024) + "\nacmecorp\n"
	addFile(t, repoPath, "main.go", []byte(content))

	findings := checkAcmecorp(t, repoPath)
	if len(findings) != 1 || findings[0].Match != "acmecorp" {
		t.Errorf("findings = %v, want acmecorp", findings)
	}
}

// TestAddedLines: only lines inside a hunk are content. Header lines are
// skipped, and content that looks like a header is kept.
func TestAddedLines(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/acmecorp.go b/acmecorp.go",
		"new file mode 100644",
		"index 0000000..1111111",
		"--- /dev/null",
		"+++ b/acmecorp.go",
		"@@ -0,0 +1,2 @@",
		"+++ i;",
		"+plain",
		"diff --git a/x.go b/x.go",
		"index 1111111..2222222 100644",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1 +1 @@",
		"--- old",
		"+new",
		`\ No newline at end of file`,
		"diff --git a/img.png b/img.png",
		"index 3333333..4444444 100644",
		"Binary files a/img.png and b/img.png differ",
		"",
	}, "\n")

	got, err := addedLines([]byte(diff))
	if err != nil {
		t.Fatalf("addedLines: %v", err)
	}
	want := []string{"++ i;", "plain", "new"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("addedLines = %q, want %q", got, want)
	}
}

// TestAddedLines_lineOverLimit: a line longer than maxLineBytes fails the
// read instead of ending it.
func TestAddedLines_lineOverLimit(t *testing.T) {
	diff := "diff --git a/x b/x\n@@ -0,0 +1 @@\n+" + strings.Repeat("a", maxLineBytes) + "\n"
	if _, err := addedLines([]byte(diff)); err == nil {
		t.Error("addedLines with an over-long line returned nil, want an error")
	}
}
