package gitcmd_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd"
	"github.com/mad01/thismoon/services/csl/internal/gitcmd/gitcmdtest"
)

// behindURL is the origin URL of the clones a pull test makes; each clone's
// own config rewrites it to a local bare repo.
const behindURL = "https://example.com/org/behind.git"

// TestReadsStartNoProgramTheCheckoutNames: in a checkout whose own config
// names a program for the fsmonitor and for every hook a status may run,
// with a tracked file whose stat data no longer matches the index, none of
// the read commands csl runs starts one.
func TestReadsStartNoProgramTheCheckoutNames(t *testing.T) {
	reads := [][]string{
		{"rev-parse", "HEAD"},
		{"rev-parse", "--abbrev-ref", "HEAD"},
		{"status", "--porcelain"},
		{"status", "--porcelain", "-uno"},
		{"status", "--porcelain=v1", "-z", "--untracked-files=all"},
		{"ls-files", "-z"},
	}
	for _, args := range reads {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			gitcmdtest.Isolate(t)
			repo := gitcmdtest.Repo(t, filepath.Join(t.TempDir(), "repo"))
			ran := gitcmdtest.Plant(t, repo)
			gitcmdtest.Restat(t, filepath.Join(repo, "a.txt"))

			if out, err := gitcmd.Command(context.Background(), repo, args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			if got := ran(); len(got) != 0 {
				t.Errorf("git %v started %v from the checkout's config, want nothing", args, got)
			}
		})
	}
}

// TestPullStartsNoProgramTheCheckoutNames: a fast-forward pull, and the
// ahead and behind count that follows one, start none of the programs the
// checkout's own config names, and the pull still lands.
func TestPullStartsNoProgramTheCheckoutNames(t *testing.T) {
	gitcmdtest.Isolate(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitcmdtest.Behind(t, clone, behindURL)
	ran := gitcmdtest.Plant(t, clone)
	before := gitcmdtest.Git(t, clone, "rev-parse", "HEAD")

	ctx := context.Background()
	if out, err := gitcmd.Command(ctx, clone, "pull", "--ff-only", "--no-rebase").CombinedOutput(); err != nil {
		t.Fatalf("pull: %v\n%s", err, out)
	}
	if out, err := gitcmd.Command(ctx, clone, "rev-list", "--count", "--left-right", "@{u}...HEAD").CombinedOutput(); err != nil {
		t.Fatalf("rev-list: %v\n%s", err, out)
	}
	if after := gitcmdtest.Git(t, clone, "rev-parse", "HEAD"); after == before {
		t.Errorf("HEAD is still %s after the pull, want the origin's next commit", before)
	}
	if got := ran(); len(got) != 0 {
		t.Errorf("the pull started %v from the checkout's config, want nothing", got)
	}
}

// TestPullRefusesAnExtRemote: a checkout whose own config allows the ext
// transport and points origin at an ext:: URL gets a pull that fails
// without running the command in that URL.
func TestPullRefusesAnExtRemote(t *testing.T) {
	gitcmdtest.Isolate(t)
	repo, marker := extRemote(t)

	if err := gitcmd.Command(context.Background(), repo, "pull", "--ff-only", "--no-rebase").Run(); err == nil {
		t.Error("the pull from an ext:: remote succeeded, want git to refuse it")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command in the ext:: remote URL ran")
	}
}

// TestPlantStartsUnderPlainGit is the control for the tests above: plain
// git, with no overrides, starts the programs the plant names, so a test
// that sees none ran saw the overrides work.
func TestPlantStartsUnderPlainGit(t *testing.T) {
	t.Run("status", func(t *testing.T) {
		gitcmdtest.Isolate(t)
		repo := gitcmdtest.Repo(t, filepath.Join(t.TempDir(), "repo"))
		ran := gitcmdtest.Plant(t, repo)
		gitcmdtest.Restat(t, filepath.Join(repo, "a.txt"))
		gitcmdtest.Git(t, repo, "status", "--porcelain")
		got := ran()
		for _, want := range []string{"fsmonitor", "post-index-change"} {
			if !slices.Contains(got, want) {
				t.Errorf("plain git status started %v, want %s among them", got, want)
			}
		}
	})
	t.Run("pull", func(t *testing.T) {
		gitcmdtest.Isolate(t)
		clone := filepath.Join(t.TempDir(), "clone")
		gitcmdtest.Behind(t, clone, behindURL)
		ran := gitcmdtest.Plant(t, clone)
		gitcmdtest.Git(t, clone, "pull", "--ff-only", "--no-rebase")
		if got := ran(); !slices.Contains(got, "post-merge") {
			t.Errorf("plain git pull started %v, want post-merge among them", got)
		}
	})
	t.Run("ext remote", func(t *testing.T) {
		gitcmdtest.Isolate(t)
		repo, marker := extRemote(t)
		cmd := exec.Command("git", "pull", "--ff-only", "--no-rebase")
		cmd.Dir = repo
		_ = cmd.Run() // fails either way: the command speaks no git protocol
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("plain git pull from the ext:: remote did not run its command: %v", err)
		}
	})
}

// extRemote makes a repo whose own config allows the ext transport and
// whose main tracks an origin at an ext:: URL that creates marker. It
// returns the repo and the marker path.
func extRemote(t *testing.T) (repo, marker string) {
	t.Helper()
	repo = gitcmdtest.Repo(t, filepath.Join(t.TempDir(), "repo"))
	marker = filepath.Join(t.TempDir(), "ext-ran")
	gitcmdtest.Git(t, repo, "remote", "add", "origin", "ext::sh -c touch% "+marker)
	gitcmdtest.Git(t, repo, "config", "protocol.ext.allow", "always")
	gitcmdtest.Git(t, repo, "config", "branch.main.remote", "origin")
	gitcmdtest.Git(t, repo, "config", "branch.main.merge", "refs/heads/main")
	return repo, marker
}

// configHookEvents are the hook events the git commands csl runs fire.
var configHookEvents = []string{
	"post-index-change",
	"post-merge",
	"reference-transaction",
	"pre-auto-gc",
}

// hookEvents are all the hook events githooks(5) lists.
var hookEvents = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch", "pre-commit",
	"pre-merge-commit", "prepare-commit-msg", "commit-msg", "post-commit",
	"pre-rebase", "post-checkout", "post-merge", "pre-push", "pre-receive",
	"update", "proc-receive", "post-receive", "post-update",
	"reference-transaction", "push-to-checkout", "pre-auto-gc",
	"post-rewrite", "sendemail-validate", "fsmonitor-watchman",
	"p4-changelist", "p4-prepare-changelist", "p4-post-changelist",
	"p4-pre-submit", "post-index-change",
}

// TestConfigHooksStartNothing: a checkout's own config defines a hook
// (hook.<name>.command, which core.hooksPath does not reach) for every
// event githooks(5) lists, and a status or a pull starts none of them
// under gitcmd, so no event outside configHookEvents fires either. Plain
// git runs the hooks of the events the command fires, the control.
func TestConfigHooksStartNothing(t *testing.T) {
	t.Run("status", func(t *testing.T) {
		checkConfigHooks(t, []string{"status", "--porcelain"}, []string{"post-index-change"},
			func(t *testing.T) string {
				repo := gitcmdtest.Repo(t, filepath.Join(t.TempDir(), "repo"))
				gitcmdtest.Restat(t, filepath.Join(repo, "a.txt"))
				return repo
			})
	})
	t.Run("pull", func(t *testing.T) {
		checkConfigHooks(t, []string{"pull", "--ff-only", "--no-rebase"}, configHookEvents,
			func(t *testing.T) string {
				clone := filepath.Join(t.TempDir(), "clone")
				gitcmdtest.Behind(t, clone, behindURL)
				forceAutoGC(t, clone)
				return clone
			})
	})
}

// checkConfigHooks runs args with plain git in one checkout setup makes,
// and through gitcmd in another, each with a hook in its own config for
// every event in hookEvents. Plain git must run every event in want;
// gitcmd must run none. It skips on a git without hooks in config, and on
// git 2.54, which has them but not the hook.<event>.enabled switch.
func checkConfigHooks(t *testing.T, args, want []string, setup func(t *testing.T) string) {
	t.Helper()
	gitcmdtest.Isolate(t)

	plain := setup(t)
	plainRan := plantConfigHooks(t, plain)
	gitcmdtest.Git(t, plain, args...)
	got := plainRan()
	if len(got) == 0 {
		t.Skip("this git runs no hook defined in config; git 2.54 added them")
	}
	for _, e := range want {
		if !slices.Contains(got, e) {
			t.Errorf("plain git %v ran the config hooks for %v, want %s among them", args, got, e)
		}
	}

	guarded := setup(t)
	guardedRan := plantConfigHooks(t, guarded)
	if out, err := gitcmd.Command(context.Background(), guarded, args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	if got := guardedRan(); len(got) != 0 {
		if v := gitcmdtest.Git(t, guarded, "version"); strings.HasPrefix(v, "git version 2.54.") {
			t.Skipf(
				"%s runs hooks defined in config and has no hook.<event>.enabled to shut them; ran %v",
				v,
				got,
			)
		}
		t.Errorf("git %v ran the config hooks for %v, want none", args, got)
	}
}

// plantConfigHooks defines a hook in dir's own config for each event in
// hookEvents, each logging its event. It returns a func that reads the
// events logged so far, once each.
func plantConfigHooks(t *testing.T, dir string) (ran func() []string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "ran.log")
	for _, e := range hookEvents {
		name := "hook.planted-" + e
		gitcmdtest.Git(t, dir, "config", name+".command", "echo "+e+" >> '"+log+"'")
		gitcmdtest.Git(t, dir, "config", name+".event", e)
	}
	return func() []string {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var events []string
		for line := range strings.Lines(string(data)) {
			// A hook gets its arguments after the command, so echo logs them too.
			if f := strings.Fields(line); len(f) > 0 && !slices.Contains(events, f[0]) {
				events = append(events, f[0])
			}
		}
		return events
	}
}

// forceAutoGC makes the auto maintenance after the next pull in dir run
// git gc --auto in the foreground, which fires pre-auto-gc: the gc
// strategy, a threshold of one loose object, and loose objects past it.
func forceAutoGC(t *testing.T, dir string) {
	t.Helper()
	gitcmdtest.Git(t, dir, "config", "gc.auto", "1")
	gitcmdtest.Git(t, dir, "config", "maintenance.strategy", "gc")
	gitcmdtest.Git(t, dir, "config", "maintenance.autoDetach", "false")
	// gc counts the loose objects in one of the 256 object folders, so
	// spread enough objects that it surely holds more than one.
	src := t.TempDir()
	args := []string{"hash-object", "-w"}
	for i := range 1000 {
		path := filepath.Join(src, strconv.Itoa(i))
		if err := os.WriteFile(path, []byte(strconv.Itoa(i)), 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, path)
	}
	gitcmdtest.Git(t, dir, args...)
}
