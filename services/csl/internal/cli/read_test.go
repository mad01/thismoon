package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/cobratest"
)

// setupReadRepos lays out two git repos whose names share a prefix,
// testorg/app and testorg/app-two, each with an f.txt that names its repo,
// and points csl at them.
func setupReadRepos(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	for _, name := range []string{"app", "app-two"} {
		dir := filepath.Join(tmp, "org", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("in "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitInit(t, dir)
		gitSetRemote(t, dir, "git@github.com:testorg/"+name+".git")
	}
	setupTestConfig(t, "dirs:\n  - "+tmp+"\n")
}

// runReadCmd runs `csl read f.txt --repo <repo>` with fresh flags.
func runReadCmd(t *testing.T, repo string) (string, error) {
	t.Helper()
	cobratest.ResetFlags(t, rootCmd)
	return runCLI(t, "read", "f.txt", "--repo", repo)
}

// TestReadCmd_RepoSelectsOne: --repo is a regex without case on the
// org/repo name, and a name that equals the flag wins over a longer one.
func TestReadCmd_RepoSelectsOne(t *testing.T) {
	setupReadRepos(t)
	tests := []struct {
		name, repo, want string
	}{
		{"the full name wins over a longer name", "testorg/app", "     1\tin app\n"},
		{"a part only one repo holds", "app-two", "     1\tin app-two\n"},
		{"a regex, matched without case", "APP-TWO$", "     1\tin app-two\n"},
		{"an anchored regex keeps the longer name out", "/app$", "     1\tin app\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runReadCmd(t, tt.repo)
			if err != nil {
				t.Fatalf("csl read --repo %s: %v", tt.repo, err)
			}
			if got != tt.want {
				t.Errorf("stdout = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestReadCmd_RepoRefusals: a --repo that selects several repos, or none,
// is an error and reads nothing.
func TestReadCmd_RepoRefusals(t *testing.T) {
	setupReadRepos(t)
	tests := []struct {
		name, repo string
		want       []string
	}{
		{"several repos match", "app", []string{"ambiguous", "testorg/app", "testorg/app-two"}},
		{"no repo matches", "nope", []string{"no repo matching", "nope"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runReadCmd(t, tt.repo)
			if err == nil {
				t.Fatalf("csl read --repo %s read %q, want an error", tt.repo, got)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to hold %q", err, want)
				}
			}
			if got != "" {
				t.Errorf("stdout = %q, want nothing", got)
			}
		})
	}
}
