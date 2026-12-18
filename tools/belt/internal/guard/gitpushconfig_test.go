package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// pushMapRepo lays out a repo whose branch fix tracks main on origin, as
// `git checkout -b fix origin/main` leaves it, with fix checked out. repoCfg
// is extra config for the repo's own file and globalCfg the whole global
// file, which GIT_CONFIG_GLOBAL points at. The origin URL names a repo on
// no exempt list, and nothing is ever pushed: the guard only reads.
func pushMapRepo(t *testing.T, origin string, repoCfg, globalCfg map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	for key, value := range globalCfg {
		gitIn(t, t.TempDir(), "config", "--file", global, key, value)
	}
	dir := initRepo(t, filepath.Join(t.TempDir(), "repo"), origin)
	gitIn(t, dir, "checkout", "-q", "-b", "fix")
	gitIn(t, dir, "config", "branch.fix.remote", "origin")
	gitIn(t, dir, "config", "branch.fix.merge", "refs/heads/main")
	for key, value := range repoCfg {
		gitIn(t, dir, "config", key, value)
	}
	return dir
}

// TestGitPushMainPersistedMapping pins that a push is judged on where the
// config git reads at push time sends it, not on the names in the command.
// Branch fix tracks main. Under push.default upstream (or tracking, its old
// name) git sends a bare push, a push naming only the remote and a refspec
// with no :dst to that upstream; a remote.origin.push mapping sends fix to
// main; push.default matching pushes main beside fix. Each is denied as a
// push to main. A refspec that names its destination, HEAD and git's own
// default, simple, keep their answer.
func TestGitPushMainPersistedMapping(t *testing.T) {
	const other = "git@github.com:mad01/other.git"
	upstream := map[string]string{"push.default": "upstream"}
	tests := []struct {
		name      string
		repoCfg   map[string]string
		globalCfg map[string]string
		command   string
		wantDeny  bool
	}{
		{"upstream: bare push", nil, upstream, "git push", true},
		{"upstream: the remote alone", nil, upstream, "git push origin", true},
		{"upstream: -u with a refspec", nil, upstream, "git push -u origin fix", true},
		{"upstream: refs/heads/ refspec", nil, upstream, "git push origin refs/heads/fix", true},
		{
			"upstream: current-branch substitution",
			nil, upstream, `git push origin "$(git branch --show-current)"`, true,
		},
		{"upstream: destination named", nil, upstream, "git push origin fix:fix", false},
		{"upstream: HEAD", nil, upstream, "git push origin HEAD", false},
		{"upstream: delete", nil, upstream, "git push origin --delete fix", false},
		{"upstream: tags alone", nil, upstream, "git push --tags", false},
		{"upstream in the repo's own config", upstream, nil, "git push", true},
		{
			"tracking, upstream's old name",
			map[string]string{"push.default": "tracking"},
			nil,
			"git push",
			true,
		},
		{
			"matching: bare push",
			map[string]string{"push.default": "matching"},
			nil,
			"git push",
			true,
		},
		{
			"matching: refspec named",
			map[string]string{"push.default": "matching"},
			nil,
			"git push origin fix",
			false,
		},
		{
			"unknown push.default",
			map[string]string{"push.default": "Upstream"},
			nil,
			"git push origin fix",
			true,
		},
		{
			"remote.origin.push maps fix to main",
			map[string]string{"remote.origin.push": "refs/heads/fix:refs/heads/main"},
			nil,
			"git push origin fix", true,
		},
		{
			"remote.origin.push is a bare push's refspec",
			map[string]string{"remote.origin.push": "refs/heads/fix:refs/heads/main"},
			nil,
			"git push", true,
		},
		{
			"remote.origin.push with the destination named",
			map[string]string{"remote.origin.push": "refs/heads/fix:refs/heads/main"},
			nil,
			"git push origin fix:fix", false,
		},
		{
			"remote.origin.push pattern keeps the name",
			map[string]string{"remote.origin.push": "refs/heads/*:refs/heads/*"},
			nil,
			"git push origin fix", false,
		},
		{
			"remote.origin.push pattern pushes every branch",
			map[string]string{"remote.origin.push": "refs/heads/*:refs/heads/*"},
			nil,
			"git push", true,
		},
		{
			"remote.origin.push to a review ref",
			map[string]string{"remote.origin.push": "HEAD:refs/for/main"},
			nil,
			"git push", false,
		},
		{
			"remote.origin.mirror",
			map[string]string{"remote.origin.mirror": "true"},
			nil,
			"git push",
			true,
		},
		{"simple: bare push", nil, nil, "git push", false},
		{"simple: the remote alone", nil, nil, "git push origin", false},
		{"simple: -u with a refspec", nil, nil, "git push -u origin fix", false},
		{
			"simple: explicit simple",
			nil,
			map[string]string{"push.default": "simple"},
			"git push origin fix",
			false,
		},
		{
			"upstream: a new branch with no upstream",
			nil, upstream, "git push -u origin feature", false,
		},
		{
			"upstream: a branch step in the same command may set one",
			nil, upstream, "git branch feature origin/main && git push -u origin feature", true,
		},
		{
			"simple: a branch step in the same command changes nothing",
			nil, nil, "git branch feature origin/main && git push -u origin feature", false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := pushMapRepo(t, other, tt.repoCfg, tt.globalCfg)
			g := NewGitPushMain(config.Config{})
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: dir})
			if (d != nil) != tt.wantDeny {
				t.Fatalf("Check(%q) = %v, want deny %v", tt.command, d, tt.wantDeny)
			}
			if d != nil && !strings.HasPrefix(d.Reason, "belt["+GitPushMainID+"]") {
				t.Errorf("reason missing guard id: %q", d.Reason)
			}
		})
	}
}

// TestGitPushMainMappedInExemptRepo: a repo on direct_main_repos takes a
// push its config sends to main, as it takes `git push origin main`, when
// the push plainly goes to origin.
func TestGitPushMainMappedInExemptRepo(t *testing.T) {
	const dotfiles = "github.com/mad01/dotfiles"
	dir := pushMapRepo(
		t,
		"git@github.com:mad01/dotfiles.git",
		map[string]string{"push.default": "upstream"},
		nil,
	)
	g := NewGitPushMain(config.Config{DirectMainRepos: []string{dotfiles}})
	for _, command := range []string{"git push", "git push origin fix"} {
		if d := g.Check(Input{Event: EventBash, Command: command, Cwd: dir}); d != nil {
			t.Errorf("Check(%q) = %v, want the exemption to allow it", command, d)
		}
	}
}

// TestGitPushMainMappingUnread: when the config read fails, a push it may
// map is denied, and one that names every destination is not asked about.
func TestGitPushMainMappingUnread(t *testing.T) {
	g := newGitPushGuard("fix")
	asked := 0
	g.resolvePushConfig = func(string) pushConfig {
		asked++
		return pushConfig{failed: true}
	}
	for _, tt := range []struct {
		command  string
		wantDeny bool
	}{
		{"git push", true},
		{"git push -u origin fix", true},
		{"git push origin fix:fix", false},
		{"git push origin --delete fix", false},
	} {
		d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: "/tmp"})
		if (d != nil) != tt.wantDeny {
			t.Errorf("Check(%q) = %v, want deny %v", tt.command, d, tt.wantDeny)
		}
	}
	if asked != 2 {
		t.Errorf("config read %d times, want 2 (only the pushes it may map)", asked)
	}
}

// TestGitPushConfigRead pins the real read: what git config prints for a
// key set in the repo, a key with no value, and a directory git refuses.
func TestGitPushConfigRead(t *testing.T) {
	dir := pushMapRepo(t, "git@github.com:mad01/other.git", nil, nil)
	writeFiles(t, map[string]string{
		filepath.Join(dir, ".git", "config.add"): "[remote \"origin\"]\n\tmirror\n",
	})
	gitIn(t, dir, "config", "include.path", "config.add")
	got := gitPushConfig(dir)
	if got.failed {
		t.Fatal("read failed")
	}
	if e, ok := got.last("branch.fix.merge"); !ok || e.value != "refs/heads/main" || !e.valued {
		t.Errorf("branch.fix.merge = %+v, %v", e, ok)
	}
	if m := got.remoteValues("origin", "mirror"); len(m) != 1 || m[0].valued {
		t.Errorf("remote.origin.mirror = %+v, want one entry with no value", m)
	}
	if empty := gitPushConfig(t.TempDir()); empty.failed || len(empty.entries) != 0 {
		t.Errorf("outside a repo = %+v, want no entries", empty)
	}
	writeFiles(t, map[string]string{filepath.Join(dir, ".git", "config"): "[broken\n"})
	if broken := gitPushConfig(dir); !broken.failed {
		t.Errorf("broken config = %+v, want a failed read", broken)
	}
}
