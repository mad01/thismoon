package commands

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
	"github.com/mad01/thismoon/tools/suspenders/internal/guard"
)

const (
	// widgetRemote is the made-up origin of the repos these tests build.
	widgetRemote = "git@github.com:acme/widget.git"
	// widgetRepo is widgetRemote as trusted_repos matches it.
	widgetRepo = "github.com/acme/widget"
	// stagedSecret is a made-up value DefaultRules flags as
	// aws-access-key-id.
	stagedSecret = "AWS_ACCESS_KEY_ID=AKIA1234567890ABCDEF\n"
)

// initWidgetRepo creates a git repo whose origin is widgetRemote, with
// repoFile as its .suspenders.yaml, and returns its root.
func initWidgetRepo(t *testing.T, repoFile string) string {
	t.Helper()
	root := t.TempDir()
	initTestRepo(t, root)
	gitIn(t, root, "remote", "add", "origin", widgetRemote)
	writeRepoFile(t, root, ".suspenders.yaml", repoFile)
	return root
}

// TestRepoFileSuppressions_countOnlyInTrustedRepos: a .suspenders.yaml whose
// empty pattern matches every finding hides a staged secret only in a repo
// trusted_repos lists. Anywhere else the hook and `scan --staged` block it
// and print one notice naming the file and why it was ignored.
func TestRepoFileSuppressions_countOnlyInTrustedRepos(t *testing.T) {
	trusts := []struct {
		name    string
		global  string
		trusted bool
	}{
		{"no trusted repos", "", false},
		{"another owner trusted", "trusted_repos: [\"github.com/other/*\"]\n", false},
		{"owner trusted", "trusted_repos: [\"github.com/acme/*\"]\n", true},
		{"repo trusted", "trusted_repos: [\"" + widgetRepo + "\"]\n", true},
	}
	checks := []struct {
		name string
		run  func(root string, cfg *config.Config) error
	}{
		{"hook", runPreCommit},
		{"scan --staged", func(root string, _ *config.Config) error {
			prevStaged, prevFail := scanStaged, scanFailOnFindings
			scanStaged, scanFailOnFindings = true, true
			defer func() { scanStaged, scanFailOnFindings = prevStaged, prevFail }()
			return runScan(nil, []string{root})
		}},
	}
	for _, tr := range trusts {
		for _, check := range checks {
			t.Run(tr.name+"/"+check.name, func(t *testing.T) {
				xdgConfig(t, tr.global)
				root := initWidgetRepo(t, "patterns: [\"\"]\n")
				writeRepoFile(t, root, "creds.env", stagedSecret)
				gitIn(t, root, "add", "creds.env")
				cfg, err := loadConfig()
				if err != nil {
					t.Fatalf("loadConfig: %v", err)
				}

				var runErr error
				out := captureOutput(t, func() { runErr = check.run(root, cfg) })
				notice := "suspenders: ignoring the suppressions in " +
					filepath.Join(root, ".suspenders.yaml") + ": " + widgetRepo +
					" is not in trusted_repos"
				if tr.trusted {
					if runErr != nil {
						t.Errorf("got %v, want the trusted repo file to hide the secret", runErr)
					}
					if strings.Contains(out, "ignoring the suppressions") {
						t.Errorf("output %q has a notice for a trusted repo", out)
					}
					return
				}
				if !errors.Is(runErr, secretscan.ErrFindingsFound) {
					t.Errorf("got %v, want the staged secret to block", runErr)
				}
				if strings.Count(out, notice) != 1 {
					t.Errorf("output %q does not hold the notice %q once", out, notice)
				}
			})
		}
	}
}

// TestNoteIgnoredRepoConfig_noHostOwnerRepo: a repo with no origin remote,
// or with one that names no host/owner/repo, cannot be in trusted_repos, and
// the notice says which. It names the remote without the user part of a URL.
func TestNoteIgnoredRepoConfig_noHostOwnerRepo(t *testing.T) {
	tests := []struct {
		name    string
		remote  string // "" adds no origin remote
		want    string
		notWant string
	}{
		{name: "no origin remote", want: "the repo has no origin remote to match"},
		{
			name:   "remote alias",
			remote: "gh:acme/widget",
			want:   "the origin remote gh:acme/widget names no host/owner/repo to match",
		},
		{
			name:    "URL with a user part",
			remote:  "https://deploy@example.com/widget.git",
			want:    "the origin remote https://example.com/widget.git names no host/owner/repo",
			notWant: "deploy",
		},
		{
			name:    "URL with a token that holds a slash",
			remote:  "https://u:to/ken@example.com/widget.git",
			want:    "the origin remote https://example.com/widget.git names no host/owner/repo",
			notWant: "to/ken",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			initTestRepo(t, root)
			if tt.remote != "" {
				gitIn(t, root, "remote", "add", "origin", tt.remote)
			}
			writeRepoFile(t, root, ".suspenders.yaml", "paths: [\"**\"]\n")
			cfg := &config.Config{TrustedRepos: []string{"*/*/*"}}

			var b strings.Builder
			noteIgnoredRepoConfig(&b, root, cfg)
			if !strings.Contains(b.String(), tt.want) {
				t.Errorf("notice %q does not contain %q", b.String(), tt.want)
			}
			if tt.notWant != "" && strings.Contains(b.String(), tt.notWant) {
				t.Errorf("notice %q contains %q", b.String(), tt.notWant)
			}
		})
	}
}

// TestNoteIgnoredRepoConfig_checksOnlyFile: a file that only adds checks
// loses nothing in an untrusted repo, so no notice prints.
func TestNoteIgnoredRepoConfig_checksOnlyFile(t *testing.T) {
	root := initWidgetRepo(t, "guard:\n  blocked_words: [project-x]\n")

	var b strings.Builder
	noteIgnoredRepoConfig(&b, root, &config.Config{})
	if b.String() != "" {
		t.Errorf("notice %q, want none for a file with no suppressions", b.String())
	}
}

// TestRepoGuardAllowlist_countsOnlyInTrustedRepos: a repo's guard.allowlist
// unblocks a name the global config blocks only in a trusted repo. Its
// blocked_words add to the list either way.
func TestRepoGuardAllowlist_countsOnlyInTrustedRepos(t *testing.T) {
	const repoFile = "guard:\n  allowlist: [Dummy-Internal]\n  blocked_words: [repo-extra]\n"
	tests := []struct {
		name      string
		trusted   []string
		wantNames []string
	}{
		{"untrusted", nil, []string{"dummy-internal", "repo-extra"}},
		{"trusted", []string{"github.com/acme/*"}, []string{"repo-extra"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := initWidgetRepo(t, repoFile)
			cfg := &config.Config{
				TrustedRepos: tt.trusted,
				Scan:         config.ScanConfig{Enabled: new(false)},
				Guard: config.GuardConfig{
					Enabled:      true,
					BlockedWords: []string{"dummy-internal"},
				},
			}

			gcfg, err := guardConfigFor(root, cfg)
			if err != nil {
				t.Fatalf("guardConfigFor: %v", err)
			}
			names, err := guard.New(gcfg).CollectNames()
			if err != nil {
				t.Fatalf("CollectNames: %v", err)
			}
			if !slices.Equal(names, tt.wantNames) {
				t.Errorf("blocked names = %v, want %v", names, tt.wantNames)
			}

			writeRepoFile(t, root, "notes.txt", "see dummy-internal\n")
			gitIn(t, root, "add", "notes.txt")
			var runErr error
			_ = captureOutput(t, func() { runErr = runPreCommit(root, cfg) })
			wantBlocked := len(tt.trusted) == 0
			if blocked := errors.Is(runErr, secretscan.ErrFindingsFound); blocked != wantBlocked {
				t.Errorf("hook err = %v, want blocked = %v", runErr, wantBlocked)
			}
		})
	}
}

// TestTrustFor_linkedWorktree: a linked worktree of a trusted repo is
// trusted, since git reads the origin remote from the config the worktrees
// share.
func TestTrustFor_linkedWorktree(t *testing.T) {
	root := initWidgetRepo(t, "rules: []\n")
	gitCommitAll(t, root, "initial")
	wt := filepath.Join(t.TempDir(), "widget-feature")
	gitIn(t, root, "worktree", "add", "-q", "-b", "feature", wt)
	cfg := &config.Config{TrustedRepos: []string{"github.com/acme/*"}}

	got := trustFor(filepath.Join(wt, ".suspenders.yaml"), cfg)
	if got.repo != widgetRepo || !got.trusted {
		t.Errorf("trustFor(worktree) = %+v, want %s trusted", got, widgetRepo)
	}
}

// TestDoctorReportsRepoTrust: doctor says whether the repo's file counts in
// full, and names the identity it matched.
func TestDoctorReportsRepoTrust(t *testing.T) {
	root := initWidgetRepo(t, "guard:\n  allowlist: [monitoring]\n")
	tests := []struct {
		name   string
		global string
		want   []string
	}{
		{"untrusted", "", []string{
			"+0 safe references, +0 blocked words",
			"trusted repo: no (" + widgetRepo + " is not in trusted_repos",
		}},
		{"trusted", "trusted_repos: [\"github.com/acme/*\"]\n", []string{
			"+1 safe references, +0 blocked words",
			"trusted repo: yes (" + widgetRepo + " matches trusted_repos)",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := runDoctorString(t, tt.global, root)
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("output missing %q:\n%s", want, out)
				}
			}
		})
	}
}
