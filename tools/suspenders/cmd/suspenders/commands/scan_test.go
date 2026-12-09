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

// initTestRepo creates a git repo at path so rev-parse resolves a top-level.
func initTestRepo(t *testing.T, path string) {
	t.Helper()
	if err := exec.Command("git", "init", path).Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
}

// writeBrokenRepoConfig writes a .suspenders.yaml under dir that does not
// parse (blocked_words must be a list) and returns its path.
func writeBrokenRepoConfig(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, ".suspenders.yaml")
	if err := os.WriteFile(p, []byte("guard:\n  blocked_words: not-a-list\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestTermSafe: text a terminal draws as written passes byte for byte,
// non-ASCII letters included; a control character, an escape, a format rune
// or invalid UTF-8 comes back quoted. A content line keeps its tabs.
func TestTermSafe(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantPath string // termSafe
		wantLine string // termSafeLine
	}{
		{"plain path", "cmd/main.go", "cmd/main.go", "cmd/main.go"},
		{"space", "my notes.md", "my notes.md", "my notes.md"},
		{"non-ASCII letters", "café/é.txt", "café/é.txt", "café/é.txt"},
		{"newline", "a\nb", `"a\nb"`, `"a\nb"`},
		{"carriage return", "a\rb", `"a\rb"`, `"a\rb"`},
		{"tab", "a\tb", `"a\tb"`, "a\tb"},
		{"escape sequence", "a\x1b[2Kb", `"a\x1b[2Kb"`, `"a\x1b[2Kb"`},
		{"C1 control", "a\u009bb", `"a\u009bb"`, `"a\u009bb"`},
		{"bidi override", "a\u202eb", `"a\u202eb"`, `"a\u202eb"`},
		{"invalid UTF-8", "a\xffb", `"a\xffb"`, `"a\xffb"`},
		{"indented line with escape", "\tx\x1b[1A", `"\tx\x1b[1A"`, `"\tx\x1b[1A"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := termSafe(tt.in); got != tt.wantPath {
				t.Errorf("termSafe(%q) = %q, want %q", tt.in, got, tt.wantPath)
			}
			if got := termSafeLine(tt.in); got != tt.wantLine {
				t.Errorf("termSafeLine(%q) = %q, want %q", tt.in, got, tt.wantLine)
			}
		})
	}
}

func TestRepoConfigPath(t *testing.T) {
	t.Run("finds config at scan root", func(t *testing.T) {
		root := t.TempDir()
		p := filepath.Join(root, ".suspenders.yaml")
		if err := os.WriteFile(p, []byte("rules: []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := repoConfigPath(root); got != p {
			t.Errorf("got %q, want %q", got, p)
		}
	})

	t.Run("falls back to git top-level from a subdirectory", func(t *testing.T) {
		root := t.TempDir()
		initTestRepo(t, root)
		p := filepath.Join(root, ".suspenders.yaml")
		if err := os.WriteFile(p, []byte("rules: []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sub := filepath.Join(root, "docs", "guide")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		got := repoConfigPath(sub)
		// macOS tempdirs live under /private symlinks; compare resolved paths.
		wantResolved, _ := filepath.EvalSymlinks(p)
		gotResolved, _ := filepath.EvalSymlinks(got)
		if gotResolved != wantResolved {
			t.Errorf("got %q, want %q", got, p)
		}
	})

	t.Run("accepts .yml extension", func(t *testing.T) {
		root := t.TempDir()
		p := filepath.Join(root, ".suspenders.yml")
		if err := os.WriteFile(p, []byte("rules: []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := repoConfigPath(root); got != p {
			t.Errorf("got %q, want %q", got, p)
		}
	})

	t.Run("empty when no config exists", func(t *testing.T) {
		if got := repoConfigPath(t.TempDir()); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
}

func TestGuardConfigFor(t *testing.T) {
	cfg := &config.Config{
		Guard: config.GuardConfig{
			Enabled:      true,
			BlockedWords: []string{"acmecorp"},
			Allowlist:    []string{"global-safe"},
		},
	}

	t.Run("appends per-repo guard overrides", func(t *testing.T) {
		root := t.TempDir()
		repoCfg := "guard:\n  allowlist:\n    - monitoring\n  blocked_words:\n    - repo-secret-name\n"
		if err := os.WriteFile(filepath.Join(root, ".suspenders.yaml"), []byte(repoCfg), 0o644); err != nil {
			t.Fatal(err)
		}

		got, err := guardConfigFor(root, cfg)
		if err != nil {
			t.Fatalf("guardConfigFor: %v", err)
		}
		wantAllow := []string{"global-safe", "monitoring"}
		wantBlocked := []string{"acmecorp", "repo-secret-name"}
		if len(got.Allowlist) != 2 || got.Allowlist[0] != wantAllow[0] ||
			got.Allowlist[1] != wantAllow[1] {
			t.Errorf("allowlist: got %v, want %v", got.Allowlist, wantAllow)
		}
		if len(got.BlockedWords) != 2 || got.BlockedWords[1] != wantBlocked[1] {
			t.Errorf("blocked_words: got %v, want %v", got.BlockedWords, wantBlocked)
		}
		// The global config's slices must be untouched.
		if len(cfg.Guard.Allowlist) != 1 || len(cfg.Guard.BlockedWords) != 1 {
			t.Errorf("global config mutated: %v %v", cfg.Guard.Allowlist, cfg.Guard.BlockedWords)
		}
	})

	t.Run("no per-repo config returns global unchanged", func(t *testing.T) {
		got, err := guardConfigFor(t.TempDir(), cfg)
		if err != nil {
			t.Fatalf("guardConfigFor: %v", err)
		}
		if len(got.Allowlist) != 1 || got.Allowlist[0] != "global-safe" {
			t.Errorf("got %v, want [global-safe]", got.Allowlist)
		}
	})

	t.Run("broken per-repo config is an error naming the file", func(t *testing.T) {
		p := writeBrokenRepoConfig(t, t.TempDir())
		_, err := guardConfigFor(filepath.Dir(p), cfg)
		if err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("err = %v, want one naming %s", err, p)
		}
	})
}

// TestCheckBlockedNames_brokenRepoConfigFails: scan's guard pass must stop on
// a .suspenders.yaml that does not parse, not run with the global lists only
// and drop the names the repo guards.
func TestCheckBlockedNames_brokenRepoConfigFails(t *testing.T) {
	xdgConfig(t, "")
	root := t.TempDir()
	initTestRepo(t, root)
	p := writeBrokenRepoConfig(t, root)
	cfg := &config.Config{
		Guard: config.GuardConfig{Enabled: true, BlockedWords: []string{"acmecorp"}},
	}

	_, err := checkBlockedNames(root, cfg, nil)
	if err == nil {
		t.Fatal("checkBlockedNames with a broken per-repo config returned nil, want an error")
	}
	for _, want := range []string{"guard check failed", p, "run again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestGuardExempt(t *testing.T) {
	// A repo with no origin remote resolves its name as parentdir/repodir,
	// so a repo at <tmp>/myorg/dotfiles is named "myorg/dotfiles".
	parent := t.TempDir()
	root := filepath.Join(parent, "myorg", "dotfiles")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, root)

	tests := []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{
			name: "exclude matches repo name exactly",
			cfg:  config.Config{Exclude: []string{"myorg/dotfiles"}},
			want: true,
		},
		{
			name: "exclude matches repo name by glob",
			cfg:  config.Config{Exclude: []string{"*/dotfiles"}},
			want: true,
		},
		{
			name: "exclude for a different repo does not exempt",
			cfg:  config.Config{Exclude: []string{"myorg/other"}},
			want: false,
		},
		{
			name: "no excludes and no workspace dirs",
			cfg:  config.Config{},
			want: false,
		},
		{
			name: "repo inside a workspace dir",
			cfg: config.Config{
				Guard: config.GuardConfig{WorkspaceDirs: []string{parent}},
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := guardExempt(root, &tt.cfg); got != tt.want {
				t.Errorf("guardExempt = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestApplyExcludeRules covers the rule-filter shared by `scan` and the
// pre-commit hook: excluded IDs are dropped, others kept in order, and an
// empty exclude list is a no-op. IDs are arbitrary labels, not secrets.
func TestApplyExcludeRules(t *testing.T) {
	rules := []secretscan.Rule{
		{ID: "alpha"},
		{ID: "beta"},
		{ID: "gamma"},
	}

	tests := []struct {
		name    string
		exclude []string
		want    []string
	}{
		{name: "no excludes keeps all", exclude: nil, want: []string{"alpha", "beta", "gamma"}},
		{name: "drops one", exclude: []string{"beta"}, want: []string{"alpha", "gamma"}},
		{name: "drops several", exclude: []string{"alpha", "gamma"}, want: []string{"beta"}},
		{
			name:    "unknown id is ignored",
			exclude: []string{"missing"},
			want:    []string{"alpha", "beta", "gamma"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Copy so the in-place filter never mutates the shared fixture.
			in := append([]secretscan.Rule{}, rules...)
			got := applyExcludeRules(in, tt.exclude)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d rules, want %d (%v)", len(got), len(tt.want), tt.want)
			}
			for i, id := range tt.want {
				if got[i].ID != id {
					t.Errorf("rule %d: got %q, want %q", i, got[i].ID, id)
				}
			}
		})
	}
}

// TestInvalidConfigEntry_stopsEveryCheck: a watch rule, allowlist entry or
// ignore glob that does not compile stops the hook, scan and history scan
// with an error naming the file and the entry, in the global config and in a
// repo's .suspenders.yaml alike. None of them warns or skips and goes on.
func TestInvalidConfigEntry_stopsEveryCheck(t *testing.T) {
	const (
		badWatch = "watch:\n  - id: bad-watch\n    pattern: \"[unclosed\"\n"
		badAllow = "allowlist:\n  - match: known-safe\n    paths: [\"[unclosed\"]\n"
	)
	sources := []struct {
		name   string
		global string // global config.yaml content
		repo   string // .suspenders.yaml content
		want   string // how the error names the entry
	}{
		{"global watch", badWatch, "", "bad-watch"},
		{"global allowlist", badAllow, "", "allowlist entry 1"},
		{"per-repo watch", "", badWatch, "bad-watch"},
		{"per-repo allowlist", "", badAllow, "allowlist entry 1"},
		{"per-repo ignore path", "", "paths:\n  - \"[unclosed\"\n", "[unclosed"},
	}
	checks := []struct {
		name string
		run  func(root string, cfg *config.Config) error
	}{
		{"hook", runPreCommit},
		{"scan", func(root string, _ *config.Config) error { return runScan(nil, []string{root}) }},
		{"history scan", func(root string, cfg *config.Config) error {
			_, err := scanHistory(root, cfg, "HEAD")
			return err
		}},
	}
	for _, src := range sources {
		for _, check := range checks {
			t.Run(src.name+"/"+check.name, func(t *testing.T) {
				xdgConfig(t, src.global)
				root := t.TempDir()
				initTestRepo(t, root)
				if err := os.WriteFile(filepath.Join(root, "notes.txt"),
					[]byte("nothing to see\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				gitCommitAll(t, root, "add notes")
				file := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "suspenders", "config.yaml")
				if src.repo != "" {
					file = filepath.Join(root, ".suspenders.yaml")
					if err := os.WriteFile(file, []byte(src.repo), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				cfg, err := loadConfig()
				if err != nil {
					t.Fatalf("loadConfig: %v", err)
				}

				err = check.run(root, cfg)
				if err == nil {
					t.Fatal("got nil, want an error for the invalid entry")
				}
				if errors.Is(err, secretscan.ErrFindingsFound) {
					t.Errorf("err = %v, want a check failure (exit 2), not a findings block", err)
				}
				for _, want := range []string{file, src.want} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err, want)
					}
				}
			})
		}
	}
}
