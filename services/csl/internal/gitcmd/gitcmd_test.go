package gitcmd_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
