package guard

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// discardRepos is a clone with an upstream: a bare origin seeded from a
// second clone, so the clone has @{u} and origin/HEAD the way a real one
// does. The seed pushes the upstream changes a pull would bring.
type discardRepos struct {
	t     *testing.T
	seed  string
	clone string
}

// newDiscardRepos builds the repos with no system or global git config, so
// the user's hooks and settings never reach the test.
func newDiscardRepos(t *testing.T) discardRepos {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	if gitEnvRedirected() {
		t.Skip("a GIT_DIR-style variable is set; the proof refuses there by design")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, k := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(k+"_NAME", "t")
		t.Setenv(k+"_EMAIL", "t@example.com")
	}
	root := t.TempDir()
	r := discardRepos{
		t:     t,
		seed:  filepath.Join(root, "seed"),
		clone: filepath.Join(root, "clone"),
	}
	up := filepath.Join(root, "up.git")
	r.git(root, "init", "-q", "--bare", "-b", "main", up)
	r.git(root, "init", "-q", "-b", "main", r.seed)
	r.write(r.seed, "a.txt", "a\n")
	r.write(r.seed, "b.txt", "b\n")
	r.write(r.seed, "d/f.txt", "f\n")
	r.git(r.seed, "add", "-A")
	r.git(r.seed, "commit", "-q", "-m", "init")
	r.git(r.seed, "remote", "add", "origin", up)
	r.git(r.seed, "push", "-q", "origin", "main")
	r.git(root, "clone", "-q", up, r.clone)
	return r
}

func (r discardRepos) git(dir string, args ...string) {
	r.t.Helper()
	if out, err := gitCmd(dir, args...).CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r discardRepos) write(dir, name, content string) {
	r.t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// upstream commits files in the seed, pushes them and fetches them into the
// clone: the state a pull starts from.
func (r discardRepos) upstream(files map[string]string) {
	r.t.Helper()
	for name, content := range files {
		r.write(r.seed, name, content)
	}
	r.git(r.seed, "add", "-A")
	r.git(r.seed, "commit", "-q", "-m", "upstream")
	r.git(r.seed, "push", "-q", "origin", "main")
	r.git(r.clone, "fetch", "-q")
}

// remove deletes a file or directory from the clone's worktree.
func (r discardRepos) remove(name string) {
	r.t.Helper()
	if err := os.RemoveAll(filepath.Join(r.clone, name)); err != nil {
		r.t.Fatal(err)
	}
}

// local writes files into the clone's worktree.
func (r discardRepos) local(files map[string]string) {
	r.t.Helper()
	for name, content := range files {
		r.write(r.clone, name, content)
	}
}

// submodule commits a submodule at sm, cloned from a bare upstream of its
// own and holding one file f, with `ignore = dirty` in .gitmodules so git
// status hides edits inside it unless told otherwise.
func (r discardRepos) submodule() {
	r.t.Helper()
	root := filepath.Dir(r.clone)
	seed, up := filepath.Join(root, "sm-seed"), filepath.Join(root, "sm.git")
	r.git(root, "init", "-q", "--bare", "-b", "main", up)
	r.git(root, "init", "-q", "-b", "main", seed)
	r.write(seed, "f", "f\n")
	r.git(seed, "add", "-A")
	r.git(seed, "commit", "-q", "-m", "init")
	r.git(seed, "push", "-q", up, "main")
	r.git(r.clone, "-c", "protocol.file.allow=always", "submodule", "add", "-q", up, "sm")
	r.git(r.clone, "config", "-f", ".gitmodules", "submodule.sm.ignore", "dirty")
	r.git(r.clone, "commit", "-q", "-am", "add sm")
}

// worktree adds a linked worktree of the clone at ../wt on a new branch and
// returns its path.
func (r discardRepos) worktree() string {
	r.t.Helper()
	wt := filepath.Join(filepath.Dir(r.clone), "wt")
	r.git(r.clone, "worktree", "add", "-q", "-b", "wt", wt)
	return wt
}

// detached adds a linked worktree of the clone at ../wd with a detached
// HEAD at the clone's HEAD and returns its path.
func (r discardRepos) detached() string {
	r.t.Helper()
	wd := filepath.Join(filepath.Dir(r.clone), "wd")
	r.git(r.clone, "worktree", "add", "-q", "--detach", wd)
	return wd
}

// orphan adds a linked worktree of the clone at ../wo on a new unborn
// branch and returns its path.
func (r discardRepos) orphan() string {
	r.t.Helper()
	wo := filepath.Join(filepath.Dir(r.clone), "wo")
	r.git(r.clone, "worktree", "add", "-q", "--orphan", "-b", "wo", wo)
	return wo
}

// commitIn commits a new file name in the worktree at dir.
func (r discardRepos) commitIn(dir, name string) {
	r.t.Helper()
	r.write(dir, name, name+"\n")
	r.git(dir, "add", name)
	r.git(dir, "commit", "-q", "-m", name)
}

// removeAll deletes a folder by hand, the way a worktree goes missing.
func (r discardRepos) removeAll(dir string) {
	r.t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		r.t.Fatal(err)
	}
}

// link is the path next to the clone of a symlink a test may make.
func (r discardRepos) link() string {
	return filepath.Join(filepath.Dir(r.clone), "L")
}

// stop leaves op stopped in the clone with no tracked change, as git 2.56
// stops each: a merge with --no-commit of a commit that changes nothing, a
// rebase at an exec that fails, a cherry-pick of HEAD, which comes out
// empty, a range of reverts whose second comes out empty, and an am of a
// patch HEAD already holds.
func (r discardRepos) stop(op string) {
	r.t.Helper()
	switch op {
	case "merge":
		r.git(r.clone, "checkout", "-q", "-b", "empty")
		r.git(r.clone, "commit", "-q", "--allow-empty", "-m", "empty")
		r.git(r.clone, "checkout", "-q", "main")
		r.git(r.clone, "merge", "-q", "--no-commit", "--no-ff", "empty")
	case "rebase":
		r.commitIn(r.clone, "c.txt")
		r.fails(r.clone, "rebase", "-q", "--exec", "false", "HEAD~1")
	case "cherry-pick":
		r.fails(r.clone, "cherry-pick", "HEAD")
	case "revert":
		r.commitIn(r.clone, "c.txt")
		r.local(map[string]string{"a.txt": "a2\n"})
		r.git(r.clone, "commit", "-q", "-am", "a2")
		r.local(map[string]string{"a.txt": "a\n"})
		r.git(r.clone, "commit", "-q", "-am", "a back")
		r.fails(r.clone, "revert", "--no-edit", "HEAD~2", "HEAD~1")
	case "am":
		out := filepath.Join(filepath.Dir(r.clone), "am")
		r.git(r.clone, "format-patch", "-q", "-1", "HEAD", "-o", out)
		r.fails(r.clone, "am", filepath.Join(out, "0001-init.patch"))
	default:
		r.t.Fatalf("no way to stop %s", op)
	}
}

// fails runs git in dir and fails the test unless git fails.
func (r discardRepos) fails(dir string, args ...string) {
	r.t.Helper()
	if out, err := gitCmd(dir, args...).CombinedOutput(); err == nil {
		r.t.Fatalf("git %v did not stop:\n%s", args, out)
	}
}

// patches writes the test patches next to the clone: rev.diff turns a.txt
// from a into mine, fwd.diff turns mine into x, b.diff turns b.txt into b2
// and rename.diff moves a.txt to x.txt.
func (r discardRepos) patches() {
	r.t.Helper()
	root := filepath.Dir(r.clone)
	hunk := func(file, from, to string) string {
		return "diff --git a/" + file + " b/" + file + "\n--- a/" + file + "\n+++ b/" + file +
			"\n@@ -1 +1 @@\n-" + from + "\n+" + to + "\n"
	}
	r.write(root, "rev.diff", hunk("a.txt", "a", "mine"))
	r.write(root, "fwd.diff", hunk("a.txt", "mine", "x"))
	r.write(root, "b.diff", hunk("b.txt", "b", "b2"))
	r.write(root, "rename.diff", "diff --git a/a.txt b/x.txt\nsimilarity index 100%\n"+
		"rename from a.txt\nrename to x.txt\n")
}

// TestGitDiscardNothingLost runs the guard with its real git backends over a
// clone and its upstream. A discard passes when every file version it drops
// is committed in HEAD, the upstream or origin's default branch, and is
// refused with the first lossy path otherwise.
func TestGitDiscardNothingLost(t *testing.T) {
	pulled := map[string]string{"a.txt": "a2\n", "new.txt": "new\n", "d/f.txt": "f2\n"}
	tests := []struct {
		name  string
		setup func(r discardRepos)
		// cwd is where the commands run; nil means the clone.
		cwd      func(r discardRepos) string
		maxPaths int
		commands []string
		wantDeny string // a part of the reason; "" means the command passes
	}{
		{
			name: "untracked files equal to upstream that block a pull",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"new.txt": "new\n"})
			},
			commands: []string{
				"git clean -f",
				"git clean -f -- new.txt",
				"git clean -fd",
				"git clean --fo",
				"git clean -d --forc",
				"git reset --hard origin/main",
				"git reset --hard @{u}",
				"git reset --ha origin/main",
			},
		},
		{
			name: "a modified file equal to upstream",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n", "d/f.txt": "f2\n"})
			},
			commands: []string{
				"git checkout -- a.txt",
				"git checkout .",
				"git restore a.txt d",
				"git reset --hard",
				"git reset --hard origin/main",
				"cd d && git checkout -- f.txt",
				"git -C d restore .",
				"git read-tree -u --reset HEAD",
				"git read-tree -m -u HEAD",
				"git read-tree -u --reset origin/main",
				"git checkout-index -f -a",
				"git checkout-index -f -- a.txt",
				"cd d && git checkout-index -f -a",
				"git rm -f a.txt",
				"git rm -rf d",
				"git mv -f b.txt a.txt",
			},
		},
		{
			name:  "a modified file with unique content",
			setup: func(r discardRepos) { r.local(map[string]string{"a.txt": "mine\n"}) },
			commands: []string{
				"git checkout -- a.txt", "git restore .", "git reset --hard", "git reset --har",
				"git read-tree -u --reset HEAD", "git read-tree --res -u origin/main",
				"git checkout-index -f -a", "git checkout-index --fo -- a.txt",
				"git rm -f a.txt", "git rm -rf .", "git mv -f b.txt a.txt",
			},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name:     "a forced mv over an untracked file",
			setup:    func(r discardRepos) { r.local(map[string]string{"mine.txt": "mine\n"}) },
			commands: []string{"git mv -f b.txt mine.txt", "cd d && git mv -f f.txt ../mine.txt"},
			wantDeny: "`mine.txt` holds content no commit has",
		},
		{
			name:     "a forced mv into a directory over an untracked file",
			setup:    func(r discardRepos) { r.local(map[string]string{"d/a.txt": "mine\n"}) },
			commands: []string{"git mv -f a.txt d", "git mv -f a.txt b.txt d/"},
			wantDeny: "`d/a.txt` holds content no commit has",
		},
		{
			name:  "a forced mv whose destinations hold nothing to lose",
			setup: func(r discardRepos) { r.local(map[string]string{"u.txt": "u\n"}) },
			commands: []string{
				"git mv -f a.txt fresh.txt",
				"git mv -f a.txt b.txt d",
				"git mv -f d e",
				"git mv -f a.txt d/f.txt",
			},
		},
		{
			name: "an apply over a file with unique content",
			setup: func(r discardRepos) {
				r.patches()
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{
				"git apply -R ../rev.diff",
				"git apply ../fwd.diff",
				"git apply --index --rev ../rev.diff",
				"git apply -R -- ../b.diff ../rev.diff",
			},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name: "an apply whose patch belt cannot list",
			setup: func(r discardRepos) {
				r.patches()
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{
				"git diff | git apply -R",
				"git apply -R -",
				"git apply ../rename.diff",
			},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "an apply that touches only committed content",
			setup: func(r discardRepos) {
				r.patches()
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{
				"git apply ../b.diff",
				"git apply --index ../b.diff",
				"git apply --exclude=a.txt -R ../rev.diff",
				"cd d && git apply -R ../../rev.diff",
			},
		},
		{
			name: "a forced worktree remove over unique work in that worktree",
			setup: func(r discardRepos) {
				r.write(r.worktree(), "a.txt", "mine\n")
			},
			commands: []string{"git worktree remove -f ../wt", "git worktree remove --force wt"},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name: "a forced worktree remove over an untracked file in that worktree",
			setup: func(r discardRepos) {
				r.write(r.worktree(), "mine.txt", "mine\n")
			},
			commands: []string{"git worktree remove -f -f ../wt"},
			wantDeny: "`mine.txt` holds content no commit has",
		},
		{
			name: "a forced worktree remove of files equal to upstream, from a dirty cwd",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				wt := r.worktree()
				r.write(wt, "a.txt", "a2\n")
				r.write(wt, "new.txt", "new\n")
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{"git worktree remove -f ../wt", "git worktree remove --force wt"},
		},
		{
			name: "a forced worktree remove that git places from the physical cwd",
			setup: func(r discardRepos) {
				r.worktree()
				inner := filepath.Join(r.clone, "wt")
				r.git(r.clone, "worktree", "add", "-q", "-b", "inner", inner)
				r.write(inner, "a.txt", "mine\n")
				if err := os.Symlink(filepath.Join(r.clone, "d"), r.link()); err != nil {
					r.t.Fatal(err)
				}
			},
			cwd:      func(r discardRepos) string { return r.link() },
			commands: []string{"git worktree remove --force ../wt"},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name: "a worktree remove of a detached HEAD with a commit no ref holds",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.write(wd, "x.txt", "x\n")
				r.git(wd, "add", "x.txt")
				r.git(wd, "commit", "-q", "-m", "x")
			},
			commands: []string{"git worktree remove ../wd", "git worktree remove -f ../wd"},
			wantDeny: "it deletes that worktree's HEAD and HEAD reflog, the last refs that hold 1 commit(s)",
		},
		{
			name:     "a worktree remove of a detached HEAD a branch holds",
			setup:    func(r discardRepos) { r.detached() },
			commands: []string{"git worktree remove ../wd", "git worktree remove -f ../wd"},
		},
		{
			name: "a worktree remove of a detached HEAD whose reflog alone holds a commit",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.commitIn(wd, "x.txt")
				r.git(wd, "checkout", "-q", "--detach", "origin/main")
			},
			commands: []string{"git worktree remove ../wd", "git worktree remove -f ../wd"},
			wantDeny: "the last refs that hold 1 commit(s)",
		},
		{
			name: "a worktree remove of a branch whose HEAD reflog alone holds a commit",
			setup: func(r discardRepos) {
				wt := r.worktree()
				r.git(wt, "checkout", "-q", "--detach")
				r.commitIn(wt, "x.txt")
				r.git(wt, "checkout", "-q", "wt")
			},
			commands: []string{"git worktree remove ../wt", "git worktree remove -f wt"},
			wantDeny: "the last refs that hold 1 commit(s)",
		},
		{
			name: "a worktree remove whose reflog commits a branch holds, after a rebase",
			setup: func(r discardRepos) {
				wt := r.worktree()
				r.commitIn(wt, "w1.txt")
				r.commitIn(wt, "w2.txt")
				r.git(wt, "checkout", "-q", "--detach")
				r.commitIn(wt, "x.txt")
				r.git(wt, "branch", "saved")
				r.git(wt, "checkout", "-q", "wt")
				r.upstream(pulled)
				r.git(wt, "rebase", "-q", "origin/main")
			},
			commands: []string{"git worktree remove ../wt", "git worktree remove -f wt"},
		},
		{
			name: "a worktree remove whose reflog commits are pushed",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.commitIn(wd, "x.txt")
				r.git(wd, "push", "-q", "origin", "HEAD:refs/heads/pushed")
				r.git(wd, "checkout", "-q", "--detach", "origin/main")
			},
			commands: []string{"git worktree remove ../wd", "git worktree remove -f ../wd"},
		},
		{
			name: "a worktree remove of a reflog commit another worktree's HEAD holds",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.commitIn(wd, "x.txt")
				r.git(r.worktree(), "checkout", "-q", "--detach", "worktrees/wd/HEAD")
				r.git(wd, "checkout", "-q", "--detach", "origin/main")
			},
			commands: []string{"git worktree remove ../wd"},
		},
		{
			name: "a worktree remove of a reflog commit another worktree's HEAD reflog holds",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.commitIn(wd, "x.txt")
				wt := r.worktree()
				r.git(wt, "checkout", "-q", "--detach", "worktrees/wd/HEAD")
				r.git(wt, "checkout", "-q", "wt")
				r.git(wd, "checkout", "-q", "--detach", "origin/main")
			},
			commands: []string{"git worktree remove ../wd", "git worktree remove ../wt"},
		},
		{
			name:     "a worktree remove of an unborn branch",
			setup:    func(r discardRepos) { r.orphan() },
			commands: []string{"git worktree remove ../wo", "git worktree remove -f ../wo"},
		},
		{
			name:     "a worktree prune of a deleted folder on an unborn branch",
			setup:    func(r discardRepos) { r.removeAll(r.orphan()) },
			commands: []string{"git worktree prune", "git worktree prune --expire now"},
		},
		{
			name: "a worktree remove of an unborn branch whose HEAD reflog holds a commit",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.commitIn(wd, "x.txt")
				r.git(wd, "checkout", "-q", "--orphan", "fresh")
				r.git(wd, "rm", "-rfq", ".")
			},
			commands: []string{"git worktree remove ../wd"},
			wantDeny: "worktrees/wd/HEAD does not resolve and keeps a reflog",
		},
		{
			name: "a worktree prune of a deleted folder whose HEAD alone holds a commit",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.commitIn(wd, "x.txt")
				r.removeAll(wd)
			},
			commands: []string{
				"git worktree prune",
				"git worktree prune -v",
				"git worktree prune --expire now",
				"git worktree prune -n --no-dry-run",
			},
			wantDeny: "it prunes each worktree whose folder is gone, with its HEAD and HEAD reflog, " +
				"the last refs that hold 1 commit(s)",
		},
		{
			name: "a worktree prune that leaves a stranded commit in a folder still there",
			setup: func(r discardRepos) {
				r.commitIn(r.detached(), "x.txt")
				r.removeAll(r.worktree())
			},
			commands: []string{"git worktree prune", "git worktree prune -v --expire=now"},
		},
		{
			name: "a dry-run prune, and a prune whose expiry keeps the worktree",
			setup: func(r discardRepos) {
				wd := r.detached()
				r.commitIn(wd, "x.txt")
				r.removeAll(wd)
			},
			commands: []string{
				"git worktree prune -n",
				"git worktree prune --dry-run -v",
				"git worktree prune --expire 1.day.ago",
			},
		},
		{
			name: "untracked files the repo's config hides from git status",
			setup: func(r discardRepos) {
				r.git(r.clone, "config", "status.showUntrackedFiles", "no")
				r.write(r.worktree(), "mine.txt", "mine\n")
				r.local(map[string]string{"u.txt": "u\n"})
			},
			commands: []string{"git worktree remove -f ../wt", "git clean -fd"},
			wantDeny: "holds content no commit has",
		},
		{
			name: "a worktree remove by a path under home, of a clean worktree",
			setup: func(r discardRepos) {
				r.t.Setenv("HOME", filepath.Dir(r.clone))
				r.worktree()
			},
			commands: []string{"git worktree remove ~/wt", "git worktree remove -f ~/wt/"},
		},
		{
			name: "a forced worktree remove by a path under home, over unique work",
			setup: func(r discardRepos) {
				r.t.Setenv("HOME", filepath.Dir(r.clone))
				r.write(r.worktree(), "a.txt", "mine\n")
			},
			commands: []string{"git worktree remove -f ~/wt"},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name:     "a read-tree that writes its index over a file with unique content",
			setup:    func(r discardRepos) { r.local(map[string]string{"a.txt": "mine\n"}) },
			commands: []string{"git read-tree --index-output=a.txt HEAD"},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "a checkout of paths without --, equal to upstream",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n", "d/f.txt": "f2\n"})
			},
			commands: []string{
				"git checkout a.txt",
				"git checkout a.txt d/f.txt",
				"git checkout a.txt -q",
				"git checkout HEAD a.txt",
				"git checkout origin/main a.txt",
				"cd d && git checkout f.txt",
			},
		},
		{
			name:  "a checkout of paths without -- over unique content",
			setup: func(r discardRepos) { r.local(map[string]string{"a.txt": "mine\n"}) },
			commands: []string{
				"git checkout a.txt",
				"git checkout a.txt -q",
				"git checkout HEAD a.txt",
				"git checkout main b.txt a.txt",
				"cd d && git checkout ../a.txt",
			},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name: "a branch switch over a dirty tree",
			setup: func(r discardRepos) {
				r.git(r.seed, "push", "-q", "origin", "main:feature")
				r.git(r.clone, "fetch", "-q")
				r.git(r.clone, "branch", "other")
				r.git(r.clone, "branch", "b.txt")
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{
				"git checkout other",
				"git checkout -q other",
				"git checkout -b fresh",
				"git checkout -b fresh origin/main",
				"git checkout origin/main",
				"git checkout feature", // only origin/feature: git creates the branch
				"git checkout b.txt",   // a branch and a file: git switches
				"git checkout -bf",     // a branch named f
				`cd "$(git rev-parse --show-toplevel)" && git checkout other`,
				`git -C "$PWD" checkout other`,
			},
		},
		{
			name:  "a forced switch over a dirty tree",
			setup: func(r discardRepos) { r.local(map[string]string{"a.txt": "mine\n"}) },
			commands: []string{
				"git checkout -qf main",
				"git checkout -fb fresh",
				"git checkout --forc main",
				"git switch -qf main",
				"git switch --disc main",
			},
			wantDeny: "this discards uncommitted work",
		},
		{
			name: "a patch checkout of the whole tree, equal to upstream",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n", "d/f.txt": "f2\n"})
			},
			commands: []string{
				"git checkout -p",
				"git checkout -qp --",
				"git checkout -p HEAD",
				"git checkout --patch origin/main",
				"git checkout -p -- a.txt",
				"cd d && git checkout -p",
			},
		},
		{
			name:  "a patch checkout of the whole tree over unique content",
			setup: func(r discardRepos) { r.local(map[string]string{"d/f.txt": "mine\n"}) },
			commands: []string{
				"git checkout -p",
				"git checkout -qp",
				"git checkout -p HEAD",
				"git checkout -p HEAD --",
			},
			wantDeny: "`d/f.txt` holds content no commit has",
		},
		{
			name: "a patch checkout from a tree drops a file only the index has",
			setup: func(r discardRepos) {
				r.local(map[string]string{"n.txt": "mine\n"})
				r.git(r.clone, "add", "n.txt")
			},
			commands: []string{"git checkout -p HEAD"},
			wantDeny: "`n.txt`",
		},
		{
			name: "a discard in a directory only the shell names, equal to upstream",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n", "d/f.txt": "f2\n"})
			},
			commands: []string{
				`cd "$(git rev-parse --show-toplevel)" && git checkout -- a.txt`,
				`cd d && cd "$(git rev-parse --show-toplevel)" && git checkout -- a.txt`,
				`git -C "$(git -C d rev-parse --show-toplevel)" checkout -- a.txt`,
				`git -C "$PWD" checkout -- a.txt`,
				`cd d && git -C "${PWD}" checkout -- f.txt`,
			},
		},
		{
			name:  "a discard in a directory only the shell names, over unique content",
			setup: func(r discardRepos) { r.local(map[string]string{"a.txt": "mine\n"}) },
			commands: []string{
				`cd d && cd "$(git rev-parse --show-toplevel)" && git checkout -- a.txt`,
				`git -C "$PWD" checkout -- a.txt`,
			},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name: "a checkout fed paths belt cannot list",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n"})
			},
			commands: []string{
				"echo a.txt | xargs git checkout --",
				"echo a.txt | xargs git checkout",
				"git checkout --pathspec-from-file=list.txt",
				"git checkout --pathspec-from-file list.txt",
			},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "a mix names the unique file",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n", "b.txt": "mine\n", "new.txt": "new\n"})
			},
			commands: []string{"git checkout -- .", "git reset --hard origin/main"},
			wantDeny: "`b.txt` holds content no commit has",
		},
		{
			name: "an untracked file with unique content",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"new.txt": "new\n", "notes.txt": "mine\n"})
			},
			commands: []string{"git clean -f"},
			wantDeny: "`notes.txt` holds content no commit has",
		},
		{
			name: "an untracked file a reset writes over",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"new.txt": "mine\n", "notes.txt": "kept\n"})
			},
			commands: []string{"git reset --hard origin/main"},
			wantDeny: "`new.txt` holds content no commit has",
		},
		{
			name: "untracked files a reset leaves alone",
			setup: func(r discardRepos) {
				r.local(map[string]string{"notes.txt": "kept\n"})
			},
			commands: []string{"git reset --hard"},
		},
		{
			name: "a staged copy with unique content",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "mine\n"})
				r.git(r.clone, "add", "a.txt")
				r.local(map[string]string{"a.txt": "a2\n"})
			},
			commands: []string{"git reset --hard origin/main", "git checkout origin/main -- a.txt"},
			wantDeny: "the staged copy of `a.txt` is in no commit",
		},
		{
			name: "a hard reset that drops a local commit",
			setup: func(r discardRepos) {
				r.local(map[string]string{"c.txt": "c\n"})
				r.git(r.clone, "add", "c.txt")
				r.git(r.clone, "commit", "-q", "-m", "local")
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n"})
			},
			commands: []string{"git reset --hard origin/main"},
			wantDeny: "moves the branch off 1 commit(s)",
		},
		{
			name: "a path set belt cannot resolve",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n"})
			},
			commands: []string{
				"git checkout -- '*.txt'",
				"git checkout -- ':(glob)a.txt'",
				`git restore "$F"`,
				"git checkout -m -- a.txt",
				"git restore --ours a.txt",
				"git clean -fi",
			},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "more paths than the cap",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n", "d/f.txt": "f2\n"})
			},
			maxPaths: 1,
			commands: []string{"git checkout -- ."},
			wantDeny: "more than 1 paths",
		},
		{
			name:     "a stash, which the proof does not read",
			setup:    func(r discardRepos) { r.local(map[string]string{"a.txt": "a\n", "x": "x\n"}) },
			commands: []string{"git stash -u"},
			wantDeny: "passes only on a clean tree",
		},
		{
			name: "a file where a restored path needs a directory",
			setup: func(r discardRepos) {
				r.remove("d")
				r.local(map[string]string{"d": "WORK\n"})
			},
			commands: []string{
				"git checkout -- d/f.txt",
				"git restore d/f.txt",
				"git reset --hard",
			},
			wantDeny: "`d` holds content no commit has",
		},
		{
			name: "a clean whose -e brings an ignored file in",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{".git/info/exclude": "secret.env\n"})
				r.local(map[string]string{"new.txt": "new\n", "secret.env": "SECRET\n"})
			},
			commands: []string{
				"git clean -f -e '!secret.env'",
				"git clean -f --exclude='!secret.env'",
			},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "a clean whose -e brings in the only ignored file",
			setup: func(r discardRepos) {
				r.local(map[string]string{".git/info/exclude": "secret.env\n"})
				r.local(map[string]string{"secret.env": "SECRET\n"})
			},
			commands: []string{"git clean -f -e '!secret.env'"},
			wantDeny: "belt could not list what it drops",
		},
		{
			name:     "a clean -X whose -e brings an untracked file in",
			setup:    func(r discardRepos) { r.local(map[string]string{"keepme.txt": "mine\n"}) },
			commands: []string{"git clean -fX -e keepme.txt"},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "an earlier step that changes what the discard drops",
			setup: func(r discardRepos) {
				r.local(map[string]string{"untracked": "u\n"})
			},
			commands: []string{
				"mv untracked a.txt && git checkout -- a.txt",
				"cp untracked a.txt; git restore a.txt",
				"echo x >a.txt && git reset --hard",
				"git checkout -- a.txt & mv untracked a.txt",
				"git checkout -- a.txt | mv untracked a.txt",
				"F=x; git checkout -- a.txt",
			},
			wantDeny: "may change what it drops",
		},
		{
			name: "an earlier git write that strands a commit",
			setup: func(r discardRepos) {
				r.local(map[string]string{"c.txt": "c\n"})
				r.git(r.clone, "add", "c.txt")
				r.git(r.clone, "commit", "-q", "-m", "local")
				r.local(map[string]string{"notes.txt": "kept\n"})
			},
			commands: []string{
				"git reset --soft HEAD~1 && git reset --hard",
				"git checkout -- . && git reset --hard",
			},
			wantDeny: "may change what it drops",
		},
		{
			name: "read-only steps around a discard",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n", "notes.txt": "kept\n"})
			},
			commands: []string{
				"git status --short && git checkout -- a.txt",
				"cat a.txt; git diff --stat && git checkout -- a.txt && git pull",
				"git reset --hard origin/main 2>&1 | tail -1",
				"git checkout -- a.txt >/dev/null",
			},
		},
		{
			name:  "a global pathspec option or environment",
			setup: func(r discardRepos) { r.local(map[string]string{"a.txt": "mine\n"}) },
			commands: []string{
				"git --icase-pathspecs checkout -- A.TXT",
				"GIT_ICASE_PATHSPECS=1 git checkout -- A.TXT",
				"git -C . --icase-pathspecs restore A.TXT",
				"env GIT_ICASE_PATHSPECS=1 git restore A.TXT",
			},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "an assume-unchanged edit a reset drops",
			setup: func(r discardRepos) {
				r.git(r.clone, "update-index", "--assume-unchanged", "a.txt")
				r.local(map[string]string{"a.txt": "a\nWORK\n", "untracked": "u\n"})
			},
			commands: []string{"git reset --hard", "git checkout ."},
			wantDeny: "assume-unchanged or skip-worktree",
		},
		{
			name: "a skip-worktree edit a reset drops",
			setup: func(r discardRepos) {
				r.git(r.clone, "update-index", "--skip-worktree", "b.txt")
				r.local(map[string]string{"b.txt": "b\nWORK\n", "untracked": "u\n"})
			},
			commands: []string{"git reset --hard", "git restore b.txt"},
			wantDeny: "assume-unchanged or skip-worktree",
		},
		{
			name: "an origin/HEAD that points at a local branch",
			setup: func(r discardRepos) {
				r.git(r.clone, "checkout", "-q", "-b", "scratch")
				r.local(map[string]string{"a.txt": "mine\n"})
				r.git(r.clone, "commit", "-q", "-am", "wip")
				r.git(r.clone, "checkout", "-q", "main")
				r.git(r.clone, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/heads/scratch")
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{"git checkout -- a.txt"},
			wantDeny: "`a.txt` holds content no commit has",
		},
		{
			name: "a submodule edit status hides that a recursing reset drops",
			setup: func(r discardRepos) {
				r.submodule()
				r.git(r.clone, "config", "submodule.recurse", "true")
				r.local(map[string]string{"sm/f": "f\nSUBWORK\n", "untracked": "u\n"})
			},
			commands: []string{"git reset --hard"},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "a submodule edit status hides, in an otherwise clean tree",
			setup: func(r discardRepos) {
				r.submodule()
				r.git(r.clone, "config", "submodule.recurse", "true")
				r.local(map[string]string{"sm/f": "f\nSUBWORK\n"})
			},
			commands: []string{"git reset --hard"},
			wantDeny: "belt could not list what it drops",
		},
		{
			name: "a submodule edit status hides, without submodule.recurse",
			setup: func(r discardRepos) {
				r.submodule()
				r.local(map[string]string{"sm/f": "f\nSUBWORK\n", "untracked": "u\n"})
			},
			commands: []string{"git reset --hard"},
			wantDeny: "a submodule at sm",
		},
		{
			name: "a clean submodule a recursing reset reaches",
			setup: func(r discardRepos) {
				r.submodule()
				r.git(r.clone, "config", "submodule.recurse", "true")
				r.local(map[string]string{"untracked": "u\n"})
			},
			commands: []string{"git reset --hard"},
			wantDeny: "submodule.recurse",
		},
		{
			name: "a clean submodule a plain reset leaves alone",
			setup: func(r discardRepos) {
				r.submodule()
				r.local(map[string]string{"untracked": "u\n"})
			},
			commands: []string{"git reset --hard"},
		},
		{
			name: "an unforced clean under a repo config that turns clean.requireForce off",
			setup: func(r discardRepos) {
				r.git(r.clone, "config", "clean.requireForce", "false")
				r.local(map[string]string{"mine.txt": "mine\n"})
			},
			commands: []string{"git clean", "git clean -d", "git clean -q -- mine.txt"},
			wantDeny: "`mine.txt` holds content no commit has",
		},
		{
			name: "an unforced clean under a clean.requireForce git cannot read",
			setup: func(r discardRepos) {
				r.git(r.clone, "config", "clean.requireForce", "maybe")
				r.local(map[string]string{"mine.txt": "mine\n"})
			},
			commands: []string{"git clean -d"},
			wantDeny: "`mine.txt` holds content no commit has",
		},
		{
			name: "an unforced clean of files equal to upstream, clean.requireForce off",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.git(r.clone, "config", "clean.requireForce", "false")
				r.local(map[string]string{"new.txt": "new\n"})
			},
			commands: []string{"git clean", "git clean -d"},
		},
		{
			name:     "an unforced clean git refuses under the default clean.requireForce",
			setup:    func(r discardRepos) { r.local(map[string]string{"mine.txt": "mine\n"}) },
			commands: []string{"git clean", "git clean -d", "git clean -x", "git -C d clean -d"},
		},
		{
			name:  "an unforced clean whose own config may turn clean.requireForce off",
			setup: func(r discardRepos) { r.local(map[string]string{"mine.txt": "mine\n"}) },
			commands: []string{
				"git -c clean.requireForce=false clean -d",
				"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=clean.requireForce " +
					"GIT_CONFIG_VALUE_0=false git clean -d",
			},
			wantDeny: "belt could not list what it drops",
		},
		{
			name:     "an unforced clean after a config write in the same command",
			setup:    func(r discardRepos) { r.local(map[string]string{"mine.txt": "mine\n"}) },
			commands: []string{"git config clean.requireForce false && git clean -d"},
			wantDeny: "runs in the same command",
		},
		{
			name: "a staged edit with unique content a merge reset drops",
			setup: func(r discardRepos) {
				r.local(map[string]string{"a.txt": "mine\n"})
				r.git(r.clone, "add", "a.txt")
			},
			commands: []string{"git reset --merge", "git reset --mer HEAD"},
			wantDeny: "the staged copy of `a.txt` is in no commit",
		},
		{
			name: "a merge abort in a spelling the proof does not read",
			setup: func(r discardRepos) {
				r.stop("merge")
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{"git merge -q --abort", "git merge --abort --no-abort"},
			wantDeny: "a form belt does not read",
		},
		{
			name:  "a rebase, cherry-pick, revert or am drop on a clean tree",
			setup: func(discardRepos) {},
			commands: []string{
				"git rebase --abort", "git cherry-pick --skip", "git revert --abort",
				"git am --skip",
			},
		},
		{
			name: "a staged new file a merge reset deletes",
			setup: func(r discardRepos) {
				r.local(map[string]string{"n.txt": "mine\n"})
				r.git(r.clone, "add", "n.txt")
			},
			commands: []string{"git reset --merge"},
			wantDeny: "the staged copy of `n.txt` is in no commit",
		},
		{
			name: "a staged edit a merge reset drops beside an unstaged one it keeps",
			setup: func(r discardRepos) {
				r.local(map[string]string{"a.txt": "mine\n", "b.txt": "mine\n"})
				r.git(r.clone, "add", "a.txt")
			},
			commands: []string{"git reset --merge"},
			wantDeny: "the staged copy of `a.txt` is in no commit",
		},
		{
			name: "unstaged edits and untracked files a merge reset keeps",
			setup: func(r discardRepos) {
				r.local(map[string]string{"a.txt": "mine\n", "d/f.txt": "mine\n", "u.txt": "u\n"})
			},
			commands: []string{"git reset --merge", "git reset --merge HEAD"},
		},
		{
			name: "a staged edit git refuses to merge-reset over an unstaged one",
			setup: func(r discardRepos) {
				r.local(map[string]string{"a.txt": "staged\n", "b.txt": "staged\n"})
				r.git(r.clone, "add", "a.txt", "b.txt")
				r.local(map[string]string{"b.txt": "unstaged\n"})
			},
			commands: []string{"git reset --merge"},
		},
		{
			name: "an unstaged edit git refuses to merge-reset to another commit",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "mine\n"})
			},
			commands: []string{"git reset --merge origin/main"},
		},
		{
			name: "a staged edit equal to upstream a merge reset drops",
			setup: func(r discardRepos) {
				r.upstream(pulled)
				r.local(map[string]string{"a.txt": "a2\n"})
				r.git(r.clone, "add", "a.txt")
			},
			commands: []string{"git reset --merge"},
		},
		{
			name: "a conflicted merge a merge reset rewrites",
			setup: func(r discardRepos) {
				r.git(r.clone, "checkout", "-q", "-b", "other")
				r.local(map[string]string{"a.txt": "other\n"})
				r.git(r.clone, "commit", "-q", "-am", "other")
				r.git(r.clone, "checkout", "-q", "main")
				r.local(map[string]string{"a.txt": "main\n"})
				r.git(r.clone, "commit", "-q", "-am", "main")
				if err := gitCmd(r.clone, "merge", "-q", "other").Run(); err == nil {
					r.t.Fatal("the merge did not conflict")
				}
			},
			commands: []string{"git reset --merge", "git merge --abort"},
			wantDeny: "a.txt is conflicted",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newDiscardRepos(t)
			tt.setup(r)
			g := NewGitDiscard(config.Config{})
			g.emit = func(notify.Event) {}
			if tt.maxPaths > 0 {
				g.prove = prover{maxPaths: tt.maxPaths, budget: proofBudget}.prove
			}
			cwd := r.clone
			if tt.cwd != nil {
				cwd = tt.cwd(r)
			}
			for _, command := range tt.commands {
				d := g.Check(Input{Event: EventBash, Command: command, Cwd: cwd})
				switch {
				case tt.wantDeny == "" && d != nil:
					t.Errorf("Check(%q) = %q, want it to pass", command, d.Reason)
				case tt.wantDeny != "" && d == nil:
					t.Errorf("Check(%q) passed, want a deny naming %q", command, tt.wantDeny)
				case d != nil && !strings.Contains(d.Reason, tt.wantDeny):
					t.Errorf("Check(%q) reason = %q, want it to contain %q",
						command, d.Reason, tt.wantDeny)
				}
			}
		})
	}
}

// TestGitDiscardStoppedOperation runs the plain end of a stopped merge,
// cherry-pick, revert, rebase or am with its real git backends. With no such
// operation stopped, git refuses the call and changes nothing, so it passes
// on any tree. Stopped, it passes when only untracked files changed, which
// git keeps, and a tracked change is judged as before.
func TestGitDiscardStoppedOperation(t *testing.T) {
	const noProof = "passes only on a clean tree"
	tests := []struct {
		op, command string
		trackedDeny string // the reason with a staged change while op is stopped
	}{
		{"merge", "git merge --abort", "the staged copy of `a.txt` is in no commit"},
		{"merge", "git merge --abo", "a form belt does not read"},
		{"rebase", "git rebase --abort", noProof},
		{"rebase", "git rebase --sk", noProof},
		{"cherry-pick", "git cherry-pick --abort", noProof},
		{"cherry-pick", "git cherry-pick --skip", noProof},
		{"revert", "git revert --abort", noProof},
		{"revert", "git revert --skip", noProof},
		{"am", "git am --abort", noProof},
		{"am", "git am --skip", noProof},
	}
	staged := func(r discardRepos) {
		r.local(map[string]string{"a.txt": "mine\n"})
		r.git(r.clone, "add", "a.txt")
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			g := NewGitDiscard(config.Config{})
			g.emit = func(notify.Event) {}
			check := func(r discardRepos, want string) {
				t.Helper()
				d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: r.clone})
				switch {
				case want == "" && d != nil:
					t.Errorf("Check(%q) = %q, want it to pass", tt.command, d.Reason)
				case want != "" && d == nil:
					t.Errorf("Check(%q) passed, want a deny naming %q", tt.command, want)
				case d != nil && !strings.Contains(d.Reason, want):
					t.Errorf(
						"Check(%q) reason = %q, want it to contain %q",
						tt.command,
						d.Reason,
						want,
					)
				}
			}

			idle := newDiscardRepos(t)
			staged(idle)
			idle.local(map[string]string{"u.txt": "u\n"})
			check(idle, "")

			r := newDiscardRepos(t)
			r.stop(tt.op)
			r.local(map[string]string{"u.txt": "u\n"})
			check(r, "")
			staged(r)
			check(r, tt.trackedDeny)
		})
	}
}

// TestGitDiscardStoppedConflict pins that a pick stopped on a conflict
// denies its plain end, in a clone and in a linked worktree alone, whose
// state git keeps in the worktree's own git directory.
func TestGitDiscardStoppedConflict(t *testing.T) {
	conflict := func(r discardRepos, dir string) {
		r.git(dir, "checkout", "-q", "-b", "side")
		r.write(dir, "a.txt", "side\n")
		r.git(dir, "commit", "-q", "-am", "side")
		r.git(dir, "checkout", "-q", "-")
		r.write(dir, "a.txt", "here\n")
		r.git(dir, "commit", "-q", "-am", "here")
		r.fails(dir, "cherry-pick", "side")
	}
	inClone := newDiscardRepos(t)
	conflict(inClone, inClone.clone)
	inWorktree := newDiscardRepos(t)
	wt := inWorktree.worktree()
	conflict(inWorktree, wt)

	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	for _, dir := range []string{inClone.clone, wt} {
		for _, command := range []string{"git cherry-pick --abort", "git cherry-pick --skip"} {
			d := g.Check(Input{Event: EventBash, Command: command, Cwd: dir})
			if d == nil || !strings.Contains(d.Reason, "passes only on a clean tree") {
				t.Errorf("Check(%q) in %s = %v, want the clean-tree deny", command, dir, d)
			}
		}
	}
}

// TestGitDiscardStashPopBeforeEnd pins, with real git, that a step that
// brings work into a clean tree voids both clean-tree passes: with a rebase
// stopped on a clean tree and a stash entry of tracked changes, `git stash
// pop` brings the changes back and drops the entry, and the end or a reset
// after it throws them away. A fetch brings nothing in.
func TestGitDiscardStashPopBeforeEnd(t *testing.T) {
	r := newDiscardRepos(t)
	r.local(map[string]string{"a.txt": "mine\n"})
	r.git(r.clone, "stash", "push", "-q")
	r.stop("rebase")
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	for _, tt := range []struct {
		command string
		deny    bool
	}{
		{"git rebase --abort", false},
		{"git fetch -q && git rebase --abort", false},
		{"git stash pop && git rebase --abort", true},
		{"git stash pop && git rebase -q --abort", true},
		{"git stash pop; git reset --hard", true},
	} {
		d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: r.clone})
		switch {
		case tt.deny && (d == nil || !strings.Contains(d.Reason, "`git stash pop` runs in the same command")):
			t.Errorf("Check(%q) = %v, want a deny naming the stash pop", tt.command, d)
		case !tt.deny && d != nil:
			t.Errorf("Check(%q) = %q, want it to pass", tt.command, d.Reason)
		}
	}
}

// runShell runs command with bash in dir, as the Bash tool would, and
// reports nothing: the tests that use it read the tree it leaves.
func runShell(t *testing.T, dir, command string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir = dir
	_ = cmd.Run()
}

// readsAs reports whether the file at path holds want.
func readsAs(path, want string) bool {
	b, err := os.ReadFile(path)
	return err == nil && string(b) == want
}

// TestGitDiscardShiftBeforeEnd pins, with real git 2.56, that a step that
// may change which files are ignored voids the plain end's pass. A rebase
// stops with an untracked p.txt where the commit its --abort returns to
// tracks one, so git refuses the abort and keeps the file
// (TestGitDiscardStoppedEndRefuses). A checkout of a .gitignore that
// ignores p.txt, or a core.excludesFile set to a file that does, makes
// p.txt ignored first, and the abort then overwrites it. A fetch, a
// branch, a tag and a user setting change none of that and keep the pass.
func TestGitDiscardShiftBeforeEnd(t *testing.T) {
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	for _, tt := range []struct {
		command string
		deny    bool
	}{
		{"git fetch -q && git branch b && git tag t && git config user.name t && git rebase --abort", false},
		{"git checkout ignores -- .gitignore && git rebase --abort", true},
		{"git config core.excludesFile \"$X\" && git rebase --abort", true},
	} {
		t.Run(tt.command, func(t *testing.T) {
			r := newDiscardRepos(t)
			r.git(r.clone, "checkout", "-q", "-b", "ignores")
			r.write(r.clone, ".gitignore", "p.txt\n")
			r.git(r.clone, "add", ".gitignore")
			r.git(r.clone, "commit", "-q", "-m", "ignore p.txt")
			r.git(r.clone, "checkout", "-q", "main")
			r.stopInTheWay("rebase")
			p := filepath.Join(r.clone, "p.txt")
			r.write(r.clone, "p.txt", "mine\n")
			excludes := filepath.Join(filepath.Dir(r.clone), "excludes")
			r.write(filepath.Dir(excludes), "excludes", "p.txt\n")
			t.Setenv("X", excludes)

			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: r.clone})
			switch {
			case !tt.deny && d != nil:
				t.Fatalf("Check(%q) = %q, want it to pass", tt.command, d.Reason)
			case tt.deny && (d == nil || !strings.Contains(d.Reason, "runs in the same command")):
				t.Fatalf("Check(%q) = %v, want the same-command deny", tt.command, d)
			}
			runShell(t, r.clone, tt.command)
			if kept := readsAs(p, "mine\n"); kept == tt.deny {
				t.Errorf("run as written, p.txt kept = %v, want %v", kept, !tt.deny)
			}
		})
	}
}

// TestGitDiscardShiftBeforeClean pins, with real git, that a step that may
// change which files are ignored voids a clean's clean-tree pass: u.txt is
// ignored, so the tree is clean and `git clean -fd` keeps it, but a
// checkout of an older .gitignore without the rule first makes the clean
// delete it.
func TestGitDiscardShiftBeforeClean(t *testing.T) {
	r := newDiscardRepos(t)
	r.write(r.clone, ".gitignore", "*.log\n")
	r.git(r.clone, "add", ".gitignore")
	r.git(r.clone, "commit", "-q", "-m", "ignore logs")
	r.write(r.clone, ".gitignore", "*.log\nu.txt\n")
	r.git(r.clone, "commit", "-q", "-am", "ignore u.txt")
	r.write(r.clone, "u.txt", "mine\n")
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	if d := g.Check(Input{Event: EventBash, Command: "git clean -fd", Cwd: r.clone}); d != nil {
		t.Fatalf("Check(git clean -fd) = %q, want it to pass", d.Reason)
	}
	command := "git checkout HEAD~1 -- .gitignore; git clean -fd"
	d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
	if d == nil ||
		!strings.Contains(
			d.Reason,
			"`git checkout HEAD~1 -- .gitignore` runs in the same command",
		) {
		t.Fatalf("Check(%q) = %v, want a deny naming the checkout", command, d)
	}
	runShell(t, r.clone, command)
	if readsAs(filepath.Join(r.clone, "u.txt"), "mine\n") {
		t.Errorf("run as written, %q kept u.txt; it no longer shows the loss", command)
	}
}

// TestGitDiscardOwnSettingsVoidPass pins, with real git, that the
// discard's own -c option or a word in front of git voids the clean-tree
// pass and the plain end's pass: belt's status runs without them, so it may
// sort untracked and ignored files the other way. .env is ignored only by
// the global excludes file, so the tree is clean and `git clean -fd` keeps
// it, but the same clean with that file switched off deletes it, and so
// does an -x that xargs hands the clean. p.txt is
// untracked where a stopped rebase's --abort writes, so git refuses the
// abort and keeps it, but an abort that reads an excludes file ignoring
// p.txt overwrites it.
func TestGitDiscardOwnSettingsVoidPass(t *testing.T) {
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	for _, tt := range []struct {
		command string
		file    string
		deny    bool
	}{
		{"git clean -fd", ".env", false},
		{"git -c color.ui=never clean -fd", ".env", false},
		{"echo -fdx | xargs git clean", ".env", true},
		{"git -c core.excludesFile=/dev/null clean -fd", ".env", true},
		{"GIT_CONFIG_GLOBAL=/dev/null git clean -fd", ".env", true},
		{"env GIT_CONFIG_GLOBAL=/dev/null git clean -fd", ".env", true},
		{"git -c core.excludesFile=\"$X\" rebase --abort", "p.txt", true},
	} {
		t.Run(tt.command, func(t *testing.T) {
			r := newDiscardRepos(t)
			root := filepath.Dir(r.clone)
			r.write(root, "global-excludes", ".env\n")
			r.write(
				root,
				"global",
				"[core]\n\texcludesFile = "+filepath.Join(root, "global-excludes")+"\n",
			)
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "global"))
			r.write(root, "excludes", "p.txt\n")
			t.Setenv("X", filepath.Join(root, "excludes"))
			if tt.file == "p.txt" {
				r.stopInTheWay("rebase")
			}
			r.write(r.clone, tt.file, "mine\n")

			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: r.clone})
			switch {
			case !tt.deny && d != nil:
				t.Fatalf("Check(%q) = %q, want it to pass", tt.command, d.Reason)
			case tt.deny && (d == nil || !strings.Contains(d.Reason, "belt could not list what it drops")):
				t.Fatalf("Check(%q) = %v, want a deny", tt.command, d)
			}
			runShell(t, r.clone, tt.command)
			if kept := readsAs(filepath.Join(r.clone, tt.file), "mine\n"); kept == tt.deny {
				t.Errorf("run as written, %s kept = %v, want %v", tt.file, kept, !tt.deny)
			}
		})
	}
}

// sideBranch commits p.txt on main, then on a branch side a commit that
// deletes it, one that changes a.txt and one that adds q.txt, and on main a
// change to a.txt that conflicts with side's.
func (r discardRepos) sideBranch() {
	r.t.Helper()
	r.commitIn(r.clone, "p.txt")
	r.git(r.clone, "checkout", "-q", "-b", "side")
	r.git(r.clone, "rm", "-q", "p.txt")
	r.git(r.clone, "commit", "-q", "-m", "drop p")
	r.write(r.clone, "a.txt", "side\n")
	r.git(r.clone, "commit", "-q", "-am", "side a")
	r.commitIn(r.clone, "q.txt")
	r.git(r.clone, "checkout", "-q", "main")
	r.write(r.clone, "a.txt", "main\n")
	r.git(r.clone, "commit", "-q", "-am", "main a")
}

// stopInTheWay leaves op stopped with no tracked change, where the --abort
// returns to a commit that tracks p.txt and the --skip goes on to a commit
// that adds the file it returns (p.txt for a rebase, q.txt for the rest),
// neither of them in the tree.
func (r discardRepos) stopInTheWay(op string) string {
	r.t.Helper()
	ours := func() {
		r.git(r.clone, "checkout", "-q", "--ours", "a.txt")
		r.git(r.clone, "add", "a.txt")
	}
	switch op {
	case "rebase":
		r.write(r.clone, "a.txt", "f1\n")
		r.git(r.clone, "commit", "-q", "-am", "f1")
		r.commitIn(r.clone, "p.txt")
		r.fails(r.clone, "rebase", "-q", "--exec", "false", "HEAD~2")
		return "p.txt"
	case "cherry-pick":
		r.sideBranch()
		r.fails(r.clone, "cherry-pick", "side~2", "side~1", "side")
		ours()
	case "revert":
		r.commitIn(r.clone, "q.txt")
		r.commitIn(r.clone, "p.txt")
		r.write(r.clone, "a.txt", "1\n")
		r.git(r.clone, "commit", "-q", "-am", "a1")
		r.write(r.clone, "a.txt", "2\n")
		r.git(r.clone, "commit", "-q", "-am", "a2")
		r.git(r.clone, "rm", "-q", "q.txt")
		r.git(r.clone, "commit", "-q", "-m", "drop q")
		r.fails(r.clone, "revert", "--no-edit", "HEAD~3", "HEAD~2", "HEAD")
		ours()
	case "am":
		r.sideBranch()
		out := filepath.Join(filepath.Dir(r.clone), "patches")
		r.git(r.clone, "format-patch", "-q", "-o", out, "main..side")
		patches, err := filepath.Glob(filepath.Join(out, "*.patch"))
		if err != nil || len(patches) != 3 {
			r.t.Fatalf("format-patch wrote %v (%v)", patches, err)
		}
		r.fails(r.clone, append([]string{"am", "-q"}, patches...)...)
	default:
		r.t.Fatalf("no way to stop %s", op)
	}
	return "q.txt"
}

// TestGitDiscardStoppedEndRefuses pins what endKeeps rests on, with real
// git 2.56: an untracked file at a path the commit an --abort or --skip
// checks out tracks makes git refuse the call and keep the file, so belt
// passes it. An ignored file there is overwritten, so belt denies.
func TestGitDiscardStoppedEndRefuses(t *testing.T) {
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	for _, op := range []string{"rebase", "cherry-pick", "revert", "am"} {
		for _, end := range []string{"abort", "skip"} {
			for _, ignored := range []bool{false, true} {
				command := "git " + op + " --" + end
				t.Run(fmt.Sprintf("%s, ignored %v", command, ignored), func(t *testing.T) {
					r := newDiscardRepos(t)
					path := r.stopInTheWay(op)
					if end == "abort" {
						path = "p.txt"
					}
					if ignored {
						r.write(r.clone, ".git/info/exclude", path+"\n")
					}
					r.write(r.clone, path, "mine\n")
					d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
					if ignored {
						if d == nil {
							t.Fatalf(
								"Check(%q) passed with an ignored %s in the way",
								command,
								path,
							)
						}
						return
					}
					if d != nil {
						t.Fatalf("Check(%q) = %q, want it to pass", command, d.Reason)
					}
					r.fails(r.clone, op, "--"+end)
					if b, err := os.ReadFile(filepath.Join(r.clone, path)); err != nil ||
						string(b) != "mine\n" {
						t.Errorf("%s after the refused call = %q (%v), want it kept", path, b, err)
					}
				})
			}
		}
	}
}

// TestGitDiscardAbortReturn pins abortReturn against real git 2.56: the
// commit it names for each stopped operation is the one the --abort leaves
// HEAD on, for a stop that returns to an older commit and for one that
// stays put.
func TestGitDiscardAbortReturn(t *testing.T) {
	for _, op := range []string{"rebase", "cherry-pick", "revert", "am"} {
		for _, far := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, far %v", op, far), func(t *testing.T) {
				r := newDiscardRepos(t)
				if far {
					r.stopInTheWay(op)
				} else {
					r.stop(op)
				}
				revParse := func(rev string) string {
					t.Helper()
					out, err := gitCmd(r.clone, "rev-parse", rev).Output()
					if err != nil {
						t.Fatalf("git rev-parse %s: %v", rev, err)
					}
					return strings.TrimSpace(string(out))
				}
				ret, err := abortReturn(context.Background(), r.clone, op)
				if err != nil {
					t.Fatalf("abortReturn: %v", err)
				}
				want := revParse(ret)
				r.git(r.clone, op, "--abort")
				if got := revParse("HEAD"); got != want {
					t.Errorf("after --abort HEAD = %s, abortReturn named %s (%s)", got, want, ret)
				}
			})
		}
	}
}

// TestGitDiscardStoppedEndIgnored pins, with real git, that the plain
// --abort of a stopped cherry-pick, revert, rebase or am passes beside an
// ignored file it does not write over, and that its --skip and an end that
// is not plain do not. With nothing stopped, an end in any form passes.
func TestGitDiscardStoppedEndIgnored(t *testing.T) {
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	ignore := func(r discardRepos) {
		r.write(r.clone, ".git/info/exclude", "node_modules/\n.env\n")
		r.write(r.clone, "node_modules/x/index.js", "x\n")
		r.write(r.clone, ".env", "TOKEN=x\n")
	}
	for _, op := range []string{"rebase", "cherry-pick", "revert", "am"} {
		t.Run(op, func(t *testing.T) {
			r := newDiscardRepos(t)
			r.stopInTheWay(op)
			ignore(r)
			idle := newDiscardRepos(t)
			ignore(idle)
			for _, tt := range []struct {
				dir, command string
				deny         bool
			}{
				{r.clone, "git " + op + " --abort", false},
				{r.clone, "git " + op + " --ab", false},
				{r.clone, "git " + op + " --skip", true},
				{r.clone, "git " + op + " -q --abort", true},
				{idle.clone, "git " + op + " -q --abort", false},
				{idle.clone, "git " + op + " --skip", false},
			} {
				d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: tt.dir})
				if got := d != nil; got != tt.deny {
					t.Errorf("Check(%q) in %s: deny = %v, want %v (%v)",
						tt.command, tt.dir, got, tt.deny, d)
				}
			}
		})
	}
}

// TestOverwritesIgnored pins which ignored paths an --abort that writes the
// paths back writes over: the path itself, a folder git status lists in
// its place or on the way to it, a file in the way of its folder, in any
// case and in git's quotes.
func TestOverwritesIgnored(t *testing.T) {
	back := []string{"p.txt", "lib/deep/q.go"}
	for _, tt := range []struct {
		ignored string
		hit     bool
	}{
		{"p.txt", true},
		{"P.TXT", true},
		{`"p.txt"`, true},
		{"lib/", true},
		{"lib/deep/", true},
		{"lib/deep/q.go", true},
		{"lib/deep/q.go/", true},
		{"lib/deep/q.go/x", true},
		{`"lib/\144eep/q.go"`, true},
		{`"bad\q"`, true},
		{"node_modules/", false},
		{"lib/other.log", false},
		{"lib/deeper/", false},
		{`"sp ace.log"`, false},
		{".env", false},
	} {
		if got := overwritesIgnored([]string{tt.ignored}, back); got != tt.hit {
			t.Errorf("overwritesIgnored(%q) = %v, want %v", tt.ignored, got, tt.hit)
		}
	}
}

// TestGitDiscardStatusBudget pins that the check's budget bounds its status
// calls: a status that answers within it passes, and one that does not
// denies, however clean the tree it would list. A discard after another in
// the same command reads no status: the first voids its clean-tree pass
// (fileShifter), so one command of many discards cannot run the hook past
// its timeout.
func TestGitDiscardStatusBudget(t *testing.T) {
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	g.resolveRepo = func(string) string { return "github.com/o/r" }
	g.stopped = func(context.Context, string, string) (bool, error) { return true, nil }
	g.statusBudget = 200 * time.Millisecond
	// Each status lists a clean tree after delay, or fails at the budget.
	var delay time.Duration
	var calls int
	g.status = func(ctx context.Context, _ string, _ ...string) (string, bool) {
		calls++
		select {
		case <-time.After(delay):
			return "", true
		case <-ctx.Done():
			return "", false
		}
	}
	for _, tt := range []struct {
		command   string
		delay     time.Duration
		wantDeny  string
		wantCalls int
	}{
		{"git reset --hard", 120 * time.Millisecond, "", 1},
		{"git rebase --abort", 120 * time.Millisecond, "", 1},
		{"git reset --hard", 300 * time.Millisecond, "did not list the tree in time", 1},
		{"git rebase --abort", 300 * time.Millisecond, "did not list the tree in time", 1},
		{"git reset --hard; git clean -fd", 120 * time.Millisecond, "`git reset --hard` runs in the same command", 1},
		{"git clean -fd; git rebase --abort", 120 * time.Millisecond, "`git clean -fd` runs in the same command", 1},
	} {
		delay, calls = tt.delay, 0
		d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: "/repo"})
		switch {
		case tt.wantDeny == "" && d != nil:
			t.Errorf("Check(%q) = %q, want it to pass", tt.command, d.Reason)
		case tt.wantDeny != "" && (d == nil || !strings.Contains(d.Reason, tt.wantDeny)):
			t.Errorf("Check(%q) = %v, want a deny naming %q", tt.command, d, tt.wantDeny)
		}
		if calls != tt.wantCalls {
			t.Errorf("Check(%q) read the status %d times, want %d", tt.command, calls, tt.wantCalls)
		}
	}
}

// TestGitDiscardForcedFetchProof runs the forced-fetch check with its real
// git backend over a clone: feat holds a commit no remote-tracking ref
// holds, pushed sits on the upstream's main, and nope does not exist. A
// pull reads its refspecs the way a fetch does, and so do a -c setting and
// the clone's own config. Once feat is pushed, nothing is left to lose.
func TestGitDiscardForcedFetchProof(t *testing.T) {
	r := newDiscardRepos(t)
	r.git(r.clone, "branch", "pushed")
	r.git(r.clone, "checkout", "-q", "-b", "feat")
	r.commitIn(r.clone, "local.txt")
	r.git(r.clone, "checkout", "-q", "main")
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	check := func(command, wantDeny string) {
		t.Helper()
		d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
		switch {
		case wantDeny == "" && d != nil:
			t.Errorf("Check(%q) = %q, want it to pass", command, d.Reason)
		case wantDeny != "" && d == nil:
			t.Errorf("Check(%q) passed, want a deny naming %q", command, wantDeny)
		case d != nil && !strings.Contains(d.Reason, wantDeny):
			t.Errorf("Check(%q) reason = %q, want it to contain %q", command, d.Reason, wantDeny)
		}
	}
	check("git fetch origin +main:feat", "the branch `feat` off commit")
	check("git fetch -f origin main:refs/heads/feat", "the branch `feat` off commit")
	check(
		"git fetch origin '+refs/heads/*:refs/heads/f*'",
		"the branches `refs/heads/f*` off commit",
	)
	check(`git fetch origin "+main:$B"`, "any local branch")
	check("git fetch -f origin main:pushed", "")
	check("git fetch origin +main:nope", "")
	check("git fetch origin +main:refs/remotes/origin/x", "")
	check("git fetch --dry-run origin +main:feat", "")
	check("git pull origin +main:feat", "the branch `feat` off commit")
	check("git pull --force origin main:feat", "the branch `feat` off commit")
	check("git pull --rebase -f origin main:refs/heads/feat", "the branch `feat` off commit")
	check("git pull origin main", "")
	check("git pull --rebase", "")
	check("git pull origin +main:pushed", "")
	check(
		"git -c 'remote.origin.fetch=+refs/heads/*:refs/heads/*' fetch origin",
		"the branches `refs/heads/*` off commit",
	)
	check(
		"git -c 'remote.origin.fetch=+refs/heads/*:refs/heads/*' pull",
		"the branches `refs/heads/*` off commit",
	)
	check(
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=remote.origin.fetch GIT_CONFIG_VALUE_0=+main:feat git fetch",
		"the branch `feat` off commit",
	)
	check("git -c 'remote.origin.fetch=+main:pushed' fetch origin", "")
	r.git(r.clone, "config", "--add", "remote.origin.fetch", "+refs/heads/main:refs/heads/feat")
	check("git fetch origin", "the branch `feat` off commit")
	check("git pull", "the branch `feat` off commit")
	check("git fetch --all", "the branch `feat` off commit")
	r.git(r.clone, "push", "-q", "origin", "feat")
	check("git fetch origin +main:feat", "")
	check(`git fetch origin "+main:$B"`, "")
	check("git fetch origin", "")
}

// TestGitDiscardFetchMissingFolder pins the reason for a fetch in a folder
// an earlier command makes: belt cannot read its branches, so it denies, and
// the reason names the folder and says to run the fetch on its own once the
// folder exists. The same fetch in the clone passes.
func TestGitDiscardFetchMissingFolder(t *testing.T) {
	r := newDiscardRepos(t)
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	missing := filepath.Join(filepath.Dir(r.clone), "projects", "new", "repo")
	command := "tool new-project new repo 2>&1 | tail -4; git -C " + missing + " fetch -q origin && git -C " +
		missing + " merge -q --ff-only origin/main; git -C " + missing + " status --short --branch"
	d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
	if d == nil {
		t.Fatalf("Check(%q) passed, want a deny", command)
	}
	for _, want := range []string{"`" + missing + "`, which does not exist yet", "run the fetch in a command of its own"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason = %q, want it to contain %q", d.Reason, want)
		}
	}
	if strings.Contains(d.Reason, "rev-list failed") {
		t.Errorf("reason = %q, want no rev-list failure", d.Reason)
	}
	if d := g.Check(Input{Event: EventBash, Command: "git -C " + r.clone + " fetch -q origin", Cwd: r.clone}); d != nil {
		t.Errorf("fetch in the clone = %q, want it to pass", d.Reason)
	}
}

// TestGitDiscardFetchPruneProof runs the fetch check with its real git
// backend over a clone where feat holds a commit no remote-tracking ref
// holds: a remote update reads the settings and the clone's refspecs, a
// refspec an earlier step writes counts, a pruning fetch with a pattern
// refspec into refs/heads denies from the words, a setting or the clone's
// config, and a mirror clone's own refspecs count for nothing.
func TestGitDiscardFetchPruneProof(t *testing.T) {
	r := newDiscardRepos(t)
	r.git(r.clone, "checkout", "-q", "-b", "feat")
	r.commitIn(r.clone, "local.txt")
	r.git(r.clone, "checkout", "-q", "main")
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	check := func(cwd, command, wantDeny string) {
		t.Helper()
		d := g.Check(Input{Event: EventBash, Command: command, Cwd: cwd})
		switch {
		case wantDeny == "" && d != nil:
			t.Errorf("Check(%q) = %q, want it to pass", command, d.Reason)
		case wantDeny != "" && d == nil:
			t.Errorf("Check(%q) passed, want a deny naming %q", command, wantDeny)
		case d != nil && !strings.Contains(d.Reason, wantDeny):
			t.Errorf("Check(%q) reason = %q, want it to contain %q", command, d.Reason, wantDeny)
		}
	}
	const (
		moves   = "it may move the branches `refs/heads/*` off commit"
		deletes = "it may delete the branches `refs/heads/*` and their reflogs where the remote lacks them"
		heads   = "'refs/heads/*:refs/heads/*'"
	)
	check(r.clone, "git remote update", "")
	check(r.clone, "git remote update --prune", "")
	check(r.clone, "git fetch --prune", "")
	check(r.clone, "git fetch origin "+heads, "")
	check(r.clone, "git -c 'remote.origin.fetch=+refs/heads/*:refs/heads/*' remote update", moves)
	check(
		r.clone,
		"git config --add remote.origin.fetch '+refs/heads/*:refs/heads/*' && git fetch",
		moves,
	)
	check(
		r.clone,
		"git remote add --mirror=fetch backup ../up.git && git fetch backup",
		"every branch `refs/*` covers",
	)
	check(r.clone, "git fetch --prune origin "+heads, deletes)
	check(r.clone, "git -c fetch.prune=true fetch origin "+heads, deletes)
	check(
		r.clone,
		"git -c 'remote.origin.fetch=refs/heads/*:refs/heads/*' -c fetch.prune=true remote update",
		deletes,
	)
	check(r.clone, "git config fetch.prune true && git fetch origin "+heads, deletes)
	r.git(r.clone, "config", "--add", "remote.origin.fetch", "refs/heads/*:refs/heads/*")
	check(r.clone, "git fetch", "")
	check(r.clone, "git remote update", "")
	r.git(r.clone, "config", "fetch.prune", "true")
	check(r.clone, "git fetch", deletes)
	check(r.clone, "git pull", deletes)
	check(r.clone, "git remote update", deletes)
	check(r.clone, "git fetch --no-prune", "")

	mirror := filepath.Join(filepath.Dir(r.clone), "mirror.git")
	r.git(
		filepath.Dir(r.clone),
		"clone",
		"-q",
		"--mirror",
		filepath.Join(filepath.Dir(r.clone), "up.git"),
		mirror,
	)
	check(mirror, "git fetch", "")
	check(mirror, "git fetch --prune", "")
	check(mirror, "git remote update --prune", "")
	check(mirror, "git -c fetch.prune=true remote update", "")
	r.git(mirror, "config", "remote.origin.mirror", "false")
	check(mirror, "git fetch", "every branch `refs/*` covers")
}

// TestGitDiscardRemoteProof runs the fetch check with its real git backend
// on the git remote calls that fetch or prune, over a clone where feat
// holds a commit no remote-tracking ref holds. `remote prune` with git's
// default refspec, a -n one and a remote add without -f pass; a prune
// through a refspec into refs/heads and a `remote add -f` that sets up a
// fetch mirror deny. A mirror remote counts wherever git reads the
// repository as no bare one: in a clone with a work tree, and in a linked
// worktree of a bare mirror, which reads core.bare as true too.
func TestGitDiscardRemoteProof(t *testing.T) {
	r := newDiscardRepos(t)
	r.git(r.clone, "checkout", "-q", "-b", "feat")
	r.commitIn(r.clone, "local.txt")
	r.git(r.clone, "checkout", "-q", "main")
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	check := func(cwd, command, wantDeny string) {
		t.Helper()
		d := g.Check(Input{Event: EventBash, Command: command, Cwd: cwd})
		switch {
		case wantDeny == "" && d != nil:
			t.Errorf("Check(%q) = %q, want it to pass", command, d.Reason)
		case wantDeny != "" && d == nil:
			t.Errorf("Check(%q) passed, want a deny naming %q", command, wantDeny)
		case d != nil && !strings.Contains(d.Reason, wantDeny):
			t.Errorf("Check(%q) reason = %q, want it to contain %q", command, d.Reason, wantDeny)
		}
	}
	const (
		deletes = "this prunes local branches: it may delete the branches `refs/heads/*` and their reflogs"
		every   = "every branch `refs/*` covers"
		moves   = "this force-fetches into a local branch: it may move " + every
		heads   = "'remote.origin.fetch=refs/heads/*:refs/heads/*'"
		// mirrorWorktrees is the deny for a pruning fetch in a bare mirror
		// with linked worktrees.
		mirrorWorktrees = "prunes local branches in a bare mirror that has linked worktrees"
	)
	root := filepath.Dir(r.clone)
	up := filepath.Join(root, "up.git")
	check(r.clone, "git remote prune origin", "")
	check(r.clone, "git remote prune -n origin", "")
	check(r.clone, "git remote add x "+up, "")
	check(r.clone, "git remote add -f x "+up, "")
	check(r.clone, "git remote add -f --mirror=push x "+up, "")
	check(r.clone, "git -c "+heads+" remote prune origin", deletes)
	check(
		r.clone,
		"git -c 'remote.origin.fetch=+refs/heads/*:refs/heads/*' remote prune origin",
		deletes,
	)
	check(r.clone, "git -c 'remote.origin.fetch=main:refs/heads/feat' remote prune origin",
		"it may delete the branch `feat` and its reflog where the remote lacks it")
	check(r.clone, "git -c "+heads+" remote prune -n origin", "")
	check(r.clone, "git remote add -f --mirror=fetch x "+up, moves)
	check(r.clone, "git remote add --fetch --mirror x "+up, moves)
	cloneWt := filepath.Join(root, "clone-wt")
	r.git(r.clone, "worktree", "add", "-q", cloneWt, "-b", "cwt")
	r.commitIn(cloneWt, "cwt.txt")
	check(r.clone, "git fetch --prune", "")

	r.git(r.clone, "remote", "add", "--mirror", "m", up)
	check(r.clone, "git fetch --prune m", every)
	check(r.clone, "git remote prune m", every)
	check(r.clone, "git -c fetch.prune=true fetch m", every)

	mirror := filepath.Join(root, "mirror.git")
	r.git(root, "clone", "-q", "--mirror", up, mirror)
	check(mirror, "git fetch", "")
	check(mirror, "git fetch --prune", "")
	check(mirror, "git remote prune origin", "")
	check(mirror, "git remote update --prune", "")
	wt := filepath.Join(root, "mirror-wt")
	r.git(mirror, "worktree", "add", "-q", wt, "-b", "wl")
	r.commitIn(wt, "wl.txt")
	check(mirror, "git fetch", "")
	check(mirror, "git fetch --prune", mirrorWorktrees)
	check(mirror, "git fetch --prune origin", mirrorWorktrees)
	check(mirror, "git remote update --prune", mirrorWorktrees)
	check(mirror, "git remote prune origin", mirrorWorktrees)
	r.git(wt, "checkout", "-q", "--detach")
	check(wt, "git fetch --prune", every)
	check(wt, "git remote prune origin", every)

	plain := filepath.Join(root, "plain.git")
	r.git(root, "clone", "-q", "--mirror", up, plain)
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, tt := range []struct {
		ctx             context.Context
		dir             string
		bare, worktrees bool
	}{
		{ctx, mirror, true, true},
		{ctx, filepath.Join(mirror, "refs"), true, true},
		{ctx, plain, true, false},
		{ctx, wt, false, false},
		{ctx, r.clone, false, false},
		{ctx, filepath.Join(root, "missing"), false, false},
		{cancelled, mirror, false, false}, // a failed call counts as no bare one
	} {
		if bare, worktrees := gitBareRepo(tt.ctx, tt.dir); bare != tt.bare ||
			worktrees != tt.worktrees {
			t.Errorf(
				"gitBareRepo(%s) = %v, %v, want %v, %v",
				tt.dir,
				bare,
				worktrees,
				tt.bare,
				tt.worktrees,
			)
		}
	}
}

// TestHasLinkedWorktrees pins how a common git directory's linked
// worktrees read: an entry under worktrees/ counts when its folder holds a
// gitdir file, and a worktrees folder that cannot be read counts as one.
func TestHasLinkedWorktrees(t *testing.T) {
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name  string
		files []string
		dirs  []string
		want  bool
	}{
		{name: "no worktrees folder"},
		{name: "an empty worktrees folder", dirs: []string{"worktrees"}},
		{name: "an entry with a gitdir file", files: []string{"worktrees/a/gitdir"}, want: true},
		{name: "an entry with no gitdir file", files: []string{"worktrees/a/HEAD"}},
		{name: "a file in the worktrees folder", files: []string{"worktrees/a"}},
		{name: "a worktrees file that cannot be read as a folder", files: []string{"worktrees"}, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			common := t.TempDir()
			for _, d := range tt.dirs {
				if err := os.MkdirAll(filepath.Join(common, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range tt.files {
				write(filepath.Join(common, f))
			}
			if got := hasLinkedWorktrees(common); got != tt.want {
				t.Errorf("hasLinkedWorktrees = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestGitDiscardRemotePruneExactProof pins `remote prune` through exact
// refspecs against real git, over a clone where x1 to x4 each hold a
// commit no remote-tracking ref holds. git compares each local ref with a
// destination as written and the remote's refs with a source as written:
// it deletes x1 (`main:refs/heads/x1`, even though the remote has main)
// and x2 (a source the remote lacks), and keeps x3 (a full source the
// remote has) and x4 (a destination not written in full). belt denies for
// x1 and x2 and passes x4; it checks x3 too, since telling whether the
// remote has a source would take `ls-remote`, a network call.
func TestGitDiscardRemotePruneExactProof(t *testing.T) {
	r := newDiscardRepos(t)
	specs := map[string]string{
		"x1": "main:refs/heads/x1",
		"x2": "refs/heads/gone:refs/heads/x2",
		"x3": "refs/heads/main:refs/heads/x3",
		"x4": "+gone:x4",
	}
	for _, b := range slices.Sorted(maps.Keys(specs)) {
		r.git(r.clone, "checkout", "-q", "-b", b, "main")
		r.commitIn(r.clone, b+".txt")
	}
	r.git(r.clone, "checkout", "-q", "main")
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	for b, deny := range map[string]bool{"x1": true, "x2": true, "x3": true, "x4": false} {
		command := "git -c 'remote.origin.fetch=" + specs[b] + "' remote prune origin"
		d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
		want := "this prunes local branches: it may delete the branch `" + b + "` and its reflog"
		switch {
		case !deny && d != nil:
			t.Errorf("Check(%q) = %q, want it to pass", command, d.Reason)
		case deny && (d == nil || !strings.Contains(d.Reason, want)):
			t.Errorf("Check(%q) = %v, want a deny naming %q", command, d, want)
		}
	}
	for _, b := range slices.Sorted(maps.Keys(specs)) {
		r.git(r.clone, "config", "--add", "remote.origin.fetch", specs[b])
	}
	r.git(r.clone, "remote", "prune", "origin")
	for b, kept := range map[string]bool{"x1": false, "x2": false, "x3": true, "x4": true} {
		err := gitCmd(r.clone, "rev-parse", "-q", "--verify", "refs/heads/"+b).Run()
		if got := err == nil; got != kept {
			t.Errorf("after git remote prune, %s kept = %v, want %v", b, got, kept)
		}
	}
}

// TestGitExpiryProof reads expiry dates with the real git, the way prune,
// gc and reflog expire read them, against each of git's default windows: a
// date at least that old passes, a sooner or future one is final, and so
// is one git cannot read.
func TestGitExpiryProof(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	x := expiryReader{ctx: context.Background(), parse: gitExpiry}
	tests := []struct {
		date  string
		keep  time.Duration
		final bool
	}{
		{"2.weeks.ago", pruneKeep, false},
		{"14.days.ago", pruneKeep, false},
		{"3.weeks.ago", pruneKeep, false},
		{"2000-01-01", pruneKeep, false},
		{"13.days.ago", pruneKeep, true},
		{"1.second.ago", pruneKeep, true},
		{"2099-01-01", pruneKeep, true},
		{"NOW", pruneKeep, true},
		{"now", pruneKeep, true},
		{"all", pruneKeep, true},
		{"ALL", pruneKeep, true}, // git refuses it
		{"garbage", pruneKeep, true},
		{"", pruneKeep, true},
		{"never", pruneKeep, false},
		{"NEVER", pruneKeep, false},
		{"false", pruneKeep, false},
		{"90.days.ago", reflogKeep, false},
		{"1.year.ago", reflogKeep, false},
		{"89.days.ago", reflogKeep, true},
		{"2.weeks.ago", reflogKeep, true},
		{"30.days.ago", unreachableKeep, false},
		{"29.days.ago", unreachableKeep, true},
		{"1.week.ago", unreachableKeep, true},
	}
	for _, tt := range tests {
		if got := x.final(tt.date, tt.keep); got != tt.final {
			t.Errorf("final(%q, %v) = %v, want %v", tt.date, tt.keep, got, tt.final)
		}
	}
	for date, want := range map[string]uint64{"now": 1<<64 - 1, "all": 1<<64 - 1, "never": 0} {
		if got, err := gitExpiry(context.Background(), date); err != nil || got != want {
			t.Errorf("gitExpiry(%q) = %d, %v, want %d", date, got, err, want)
		}
	}
	if _, err := gitExpiry(context.Background(), "garbage"); err == nil {
		t.Error("gitExpiry(garbage) read a date, want it to fail as git does")
	}
}

// TestGitDiscardFinalLossProof runs the final-loss check with its real git
// date reads in a clone: a date sooner than git's default denies, one at
// least that old passes.
func TestGitDiscardFinalLossProof(t *testing.T) {
	r := newDiscardRepos(t)
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	for command, deny := range map[string]bool{
		"git prune --expire=2099-01-01":                                       true,
		"git prune --expire=1.second.ago":                                     true,
		"git gc --prune=2099-01-01":                                           true,
		"git reflog expire --expire-unreachable=1.second.ago refs/heads/main": true,
		"git config gc.pruneExpire 2099-01-01":                                true,
		"git -c gc.reflogExpire=1.week.ago commit -m x":                       true,
		"git repack -A -d --unpack-unreachable=1.second.ago":                  true,
		"git repack -a -d --unpack-unreachable=1.day.ago":                     true,
		"git repack -a -d --unpack-unreachable=3.weeks.ago":                   false,
		"git prune --expire=3.weeks.ago":                                      false,
		"git gc --prune=3.weeks.ago":                                          false,
		"git reflog expire --expire=91.days.ago HEAD":                         false,
		"git config gc.reflogExpireUnreachable 31.days.ago":                   false,
		"git repack --cruft -d --cruft-expiration=3.weeks.ago":                false,
	} {
		d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
		if got := d != nil; got != deny {
			t.Errorf("Check(%q) denies = %v, want %v (%v)", command, got, deny, d)
		}
	}
}

// TestReadDiscardSpec pins how the proof reads each command's arguments.
func TestReadDiscardSpec(t *testing.T) {
	tests := []specCase{
		{sub: "checkout", args: "-- a b", want: discardSpec{
			kind: pathRestore, overlay: true, pathspecs: []string{"a", "b"},
		}},
		{sub: "checkout", args: "-q main -- a", want: discardSpec{
			kind: pathRestore, overlay: true, source: "main", staged: true,
			pathspecs: []string{"a"},
		}},
		{sub: "checkout", args: ".", want: discardSpec{
			kind: pathRestore, overlay: true, pathspecs: []string{"."},
		}},
		{sub: "checkout", args: "-f main", wantErr: true},
		{sub: "checkout", args: "-p -- .", want: discardSpec{
			kind: pathRestore, overlay: true, pathspecs: []string{"."},
		}},
		{sub: "checkout", args: "-qp HEAD -- .", want: discardSpec{
			kind: pathRestore, source: "HEAD", staged: true, pathspecs: []string{"."},
		}},
		{sub: "checkout", args: "--patch main -- a", want: discardSpec{
			kind: pathRestore, source: "main", staged: true, pathspecs: []string{"a"},
		}},
		{sub: "checkout", args: "-pf main -- a", wantErr: true},
		{sub: "checkout", args: "main .", wantErr: true},
		{sub: "restore", args: "--source=HEAD~1 a", want: discardSpec{
			kind: pathRestore, source: "HEAD~1", pathspecs: []string{"a"},
		}},
		{sub: "restore", args: "-S -W a", want: discardSpec{
			kind: pathRestore, source: "HEAD", staged: true, pathspecs: []string{"a"},
		}},
		{sub: "restore", args: "-W", wantErr: true},
		{sub: "clean", args: "-fdx -- out", want: discardSpec{
			kind: untrackedClean, scope: cleanWithIgnored, pathspecs: []string{"out"},
		}},
		{sub: "clean", args: "-fdx -e keep -- out", wantErr: true},
		{sub: "clean", args: "-fekeep", wantErr: true},
		{sub: "clean", args: "-f --exclude=keep", wantErr: true},
		{sub: "clean", args: "-f --exclude keep", wantErr: true},
		{
			sub:  "clean",
			args: "-fX",
			want: discardSpec{kind: untrackedClean, scope: cleanOnlyIgnored},
		},
		{sub: "reset", args: "--hard", want: discardSpec{kind: hardReset, source: "HEAD"}},
		{sub: "reset", args: "--hard @{u}", want: discardSpec{kind: hardReset, source: "@{u}"}},
		{sub: "reset", args: "--hard -- a", wantErr: true},
		{sub: "reset", args: "--hard --recurse-submodules", wantErr: true},
		{sub: "checkout", args: "-- d/*.go", wantErr: true},
		{sub: "checkout", args: `-- a\b`, wantErr: true},
		{sub: "reset", args: "--hard -x", wantErr: true},
		{sub: "reset", args: "--ha", want: discardSpec{kind: hardReset, source: "HEAD"}},
		{
			sub:  "reset",
			args: "-q --har origin/main",
			want: discardSpec{kind: hardReset, source: "origin/main"},
		},
		{sub: "reset", args: "origin/main --h", want: discardSpec{
			kind: hardReset, source: "origin/main",
		}},
		{sub: "reset", args: "--hard --soft", wantErr: true},
		{sub: "reset", args: "--hard=x", wantErr: true},
		{sub: "reset", args: "--hard HEAD --", wantErr: true},
		{sub: "reset", args: "--hard $REF", wantErr: true},
		{sub: "reset", args: "--soft", wantErr: true},
		{sub: "reset", args: "--merge", want: discardSpec{kind: mergeReset, source: "HEAD"}},
		{sub: "reset", args: "-q --mer @{u}", want: discardSpec{kind: mergeReset, source: "@{u}"}},
		{sub: "reset", args: "--hard --merge", want: discardSpec{kind: mergeReset, source: "HEAD"}},
		{sub: "reset", args: "--merge --hard", want: discardSpec{kind: hardReset, source: "HEAD"}},
		{sub: "reset", args: "--merge -- a", wantErr: true},
		{sub: "reset", args: "--merge --keep", wantErr: true},
		{sub: "checkout", args: "--pa main -- a", wantErr: true}, // ambiguous
		{sub: "checkout", args: "--patc main -- a", want: discardSpec{
			kind: pathRestore, source: "main", staged: true, pathspecs: []string{"a"},
		}},
		{sub: "checkout", args: "-p --no-patch main -- a", want: discardSpec{
			kind: pathRestore, overlay: true, source: "main", staged: true,
			pathspecs: []string{"a"},
		}},
		{sub: "checkout", args: "--qui -- a", want: discardSpec{
			kind: pathRestore, overlay: true, pathspecs: []string{"a"},
		}},
		{sub: "checkout", args: "-b x -- a", wantErr: true},
		{sub: "checkout", args: "--fo -- a", wantErr: true},
		{sub: "checkout", args: "-- $F", wantErr: true},
		{sub: "clean", args: "--fo -d", want: discardSpec{kind: untrackedClean}},
		{sub: "clean", args: "--forc -x -- out", want: discardSpec{
			kind: untrackedClean, scope: cleanWithIgnored, pathspecs: []string{"out"},
		}},
		{sub: "clean", args: "-f out", want: discardSpec{
			kind: untrackedClean, pathspecs: []string{"out"},
		}},
		{sub: "clean", args: "-fen", wantErr: true},
		{sub: "clean", args: "-f --ex keep", wantErr: true},
		{sub: "clean", args: "-f --no-force", wantErr: true},
		{sub: "clean", args: "-fi", wantErr: true},
		{sub: "merge", args: "--abort", want: discardSpec{kind: mergeReset, source: "HEAD"}},
		{sub: "merge", args: "--abo", wantErr: true},
		{sub: "merge", args: "--abort x", wantErr: true},
		{sub: "rebase", args: "--abort", wantErr: true},
		{sub: "am", args: "--skip", wantErr: true},
	}
	tests = append(tests, treeWriterSpecs...)
	for _, tt := range tests {
		t.Run(tt.sub+" "+tt.args, func(t *testing.T) {
			got, err := readDiscardSpec(gitInvocation{sub: tt.sub, args: strings.Fields(tt.args)})
			if (err != nil) != tt.wantErr {
				t.Fatalf("readDiscardSpec = %+v, %v; wantErr %v", got, err, tt.wantErr)
			}
			if !tt.wantErr && !specEqual(got, tt.want) {
				t.Errorf("readDiscardSpec = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// specCase is one TestReadDiscardSpec case.
type specCase struct {
	sub, args string
	want      discardSpec
	wantErr   bool
}

// treeWriterSpecs pins how the proof reads read-tree, checkout-index, rm,
// mv, apply and worktree remove.
var treeWriterSpecs = []specCase{
	{sub: "read-tree", args: "-u --reset HEAD", want: discardSpec{kind: treeRead, source: "HEAD"}},
	{sub: "read-tree", args: "-m -u -q origin/main", want: discardSpec{
		kind: treeRead, source: "origin/main",
	}},
	{sub: "read-tree", args: "-mu HEAD", want: discardSpec{kind: treeRead, source: "HEAD"}},
	{sub: "read-tree", args: "-u HEAD", wantErr: true},
	{sub: "read-tree", args: "-m -u HEAD main", wantErr: true},
	{sub: "read-tree", args: "-u --reset --prefix=x/ HEAD", wantErr: true},
	{sub: "read-tree", args: "-m -u --aggressive HEAD", wantErr: true},
	{sub: "read-tree", args: "-m -u $REF", wantErr: true},
	{sub: "checkout-index", args: "-f -a", want: discardSpec{
		kind: pathRestore, overlay: true, pathspecs: []string{"."},
	}},
	{sub: "checkout-index", args: "-fqu -- a b", want: discardSpec{
		kind: pathRestore, overlay: true, pathspecs: []string{"a", "b"},
	}},
	{sub: "checkout-index", args: "-f", wantErr: true},
	{sub: "checkout-index", args: "-f --stdin", wantErr: true},
	{sub: "checkout-index", args: "-f -a --prefix=out/", wantErr: true},
	{sub: "checkout-index", args: "-f --stage=2 a", wantErr: true},
	{sub: "rm", args: "-rf .", want: discardSpec{kind: trackedRemoval, pathspecs: []string{"."}}},
	{
		sub:  "rm",
		args: "-f -q -- a",
		want: discardSpec{kind: trackedRemoval, pathspecs: []string{"a"}},
	},
	{sub: "rm", args: "-f", wantErr: true},
	{sub: "rm", args: "-f d/*.go", wantErr: true},
	{sub: "rm", args: "-f --pathspec-from-file=list", wantErr: true},
	{sub: "rm", args: "-f --sparse a", wantErr: true},
	{sub: "mv", args: "-f a b", want: discardSpec{
		kind: forcedMove, pathspecs: []string{"a"}, dest: "b",
	}},
	{sub: "mv", args: "-fk a b dir", want: discardSpec{
		kind: forcedMove, pathspecs: []string{"a", "b"}, dest: "dir",
	}},
	{sub: "mv", args: "-f a", wantErr: true},
	{sub: "mv", args: "-f a $DEST", wantErr: true},
	{sub: "mv", args: "-f --sparse a b", wantErr: true},
	{sub: "apply", args: "-R p.diff", want: discardSpec{
		kind: patchApply, patches: []string{"p.diff"}, patchOpts: []string{"--reverse"},
	}},
	{sub: "apply", args: "-Rp0 --directory sub --index -- x.diff y.diff", want: discardSpec{
		kind: patchApply, staged: true, patches: []string{"x.diff", "y.diff"},
		patchOpts: []string{"--reverse", "-p0", "--directory=sub"},
	}},
	{sub: "apply", args: "-3 --exclude=d/f -v p.diff", want: discardSpec{
		kind: patchApply, staged: true, patches: []string{"p.diff"}, patchOpts: []string{"--exclude=d/f"},
	}},
	{sub: "apply", args: "-R", wantErr: true},
	{sub: "apply", args: "-R -", wantErr: true},
	{sub: "apply", args: "--reject p.diff", wantErr: true},
	{sub: "apply", args: "--unsafe-paths p.diff", wantErr: true},
	{sub: "apply", args: "--include=*.go p.diff", wantErr: true},
	{sub: "apply", args: "--directory= p.diff", wantErr: true},
	{sub: "apply", args: "../$P.diff", wantErr: true},
	{sub: "worktree", args: "remove -f ../wt", want: discardSpec{kind: worktreeRemoval}},
}

func specEqual(a, b discardSpec) bool {
	return a.kind == b.kind && a.source == b.source && a.staged == b.staged &&
		a.overlay == b.overlay && a.scope == b.scope && a.dest == b.dest &&
		strings.Join(a.pathspecs, "\x00") == strings.Join(b.pathspecs, "\x00") &&
		strings.Join(a.patches, "\x00") == strings.Join(b.patches, "\x00") &&
		strings.Join(a.patchOpts, "\x00") == strings.Join(b.patchOpts, "\x00")
}

// TestProofGitNoLazyFetch: a proof git call in a partial clone fails a read
// of a blob the clone lacks instead of fetching it. The clone fetches from
// its upstream's folder through file://, so nothing crosses the network,
// and plain git then shows that the fetch would have worked.
func TestProofGitNoLazyFetch(t *testing.T) {
	r := newDiscardRepos(t)
	up := filepath.Join(filepath.Dir(r.clone), "up.git")
	r.git(up, "config", "uploadpack.allowFilter", "true")
	part := filepath.Join(filepath.Dir(r.clone), "part")
	r.git(r.clone, "clone", "-q", "--filter=blob:none", "--no-checkout", "file://"+up, part)
	blob := func(name string) string {
		out, err := gitCmd(up, "rev-parse", "main:"+name).Output()
		if err != nil {
			t.Fatalf("git rev-parse main:%s: %v", name, err)
		}
		return strings.TrimSpace(string(out))
	}
	missing := func(oid string) bool {
		out, err := gitCmd(part, "rev-list", "--objects", "--missing=print", "--all").Output()
		if err != nil {
			t.Fatalf("git rev-list --missing=print: %v", err)
		}
		return strings.Contains(string(out), "?"+oid)
	}
	probe := gitCmd(part, "cat-file", "-e", blob("b.txt"))
	probe.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	if err := probe.Run(); err == nil || !missing(blob("b.txt")) {
		t.Skip("this git fetches a missing object whatever GIT_NO_LAZY_FETCH says")
	}
	a := blob("a.txt")
	if _, err := runProofGit(context.Background(), part, "cat-file", "-e", a); err == nil {
		t.Error("the proof's git read a blob the partial clone lacks")
	}
	if !missing(a) {
		t.Fatal("the proof's git fetched a blob the partial clone lacked")
	}
	if err := gitCmd(part, "cat-file", "-e", a).Run(); err != nil || missing(a) {
		t.Fatalf("plain git did not fetch the blob either (%v), so the row shows nothing", err)
	}
}

// TestGitDiscardIgnoredInTheWay pins, with real git 2.56, that a discard on
// a tree git status reads as clean overwrites an ignored file x when it
// writes from a commit that tracks x, and that belt denies it
// (ignoredOverwrites). The branch other tracks x; main ignores x and
// build/, and holds both untracked. A discard that writes nothing at x
// (the common fetch and reset to origin/main, a path checkout of another
// file, an index restore) still passes with ignored build output in the
// tree. Each row runs the command after the check and reads x, so a row
// that denies shows git does overwrite it.
func TestGitDiscardIgnoredInTheWay(t *testing.T) {
	tests := []struct {
		command  string
		wantDeny bool
	}{
		{"git reset --hard other", true},
		{"git reset --hard origin/other", true},
		{"git reset --merge other", true},
		{"git -C d reset --hard other", true},
		{"git checkout other -- x", true},
		{"git checkout other -- .", true},
		{"cd d && git checkout other -- ../x", true},
		{"git checkout -f other", true},
		{"git checkout -f -", true},
		{"git switch -f other", true},
		{"git switch --discard-changes other", true},
		{"git restore --source=other x", true},
		{"git restore --source=other .", true},
		{"git read-tree -m -u other", true},
		{"git read-tree --reset -u other", true},
		{"git read-tree -m -u HEAD other", true},
		{command: "git fetch && git reset --hard origin/main"},
		{command: "git reset --hard origin/main"},
		{command: "git reset --hard"},
		{command: "git checkout other -- d/f.txt"},
		{command: "git restore --source=other d/f.txt"},
		{command: "git checkout -f main"},
		{command: "git checkout -- d/f.txt"},
		{command: "git clean -fd"},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			r := newIgnoredRepos(t, "other")
			checkIgnoredRow(t, r, tt.command, tt.wantDeny)
		})
	}
}

// TestGitDiscardIgnoredPreviousBranch pins, with real git 2.56, that belt
// reads the `-` of a forced checkout or switch as @{-1} (switchSource).
// With ignored build output in the tree and a previous branch side that
// tracks none of it, both forms pass and git keeps x; with the previous
// branch other, which tracks x, both deny and git overwrites x.
func TestGitDiscardIgnoredPreviousBranch(t *testing.T) {
	tests := []struct {
		previous, command string
		wantDeny          bool
	}{
		{previous: "side", command: "git checkout -f -"},
		{previous: "side", command: "git switch -f -"},
		{"other", "git checkout -f -", true},
		{"other", "git switch -f -", true},
	}
	for _, tt := range tests {
		t.Run(tt.previous+"/"+tt.command, func(t *testing.T) {
			r := newIgnoredRepos(t, tt.previous)
			checkIgnoredRow(t, r, tt.command, tt.wantDeny)
			out, err := gitCmd(r.clone, "branch", "--show-current").Output()
			if err != nil || strings.TrimSpace(string(out)) != tt.previous {
				t.Fatalf("after %q HEAD is on %q (%v), want %s", tt.command, out, err, tt.previous)
			}
		})
	}
}

// TestGitDiscardIgnoredPlainMove pins, with real git 2.56, that a checkout
// or switch to a branch, a merge and a reset --keep overwrite an ignored
// file x the target tracks with no -f, and that belt denies each
// (moveOverwrites). One that writes nothing at x, writes from HEAD, or keeps
// ignored files with --no-overwrite-ignore passes.
func TestGitDiscardIgnoredPlainMove(t *testing.T) {
	tests := []struct {
		command  string
		wantDeny bool
	}{
		{"git checkout other", true},
		{"git checkout -q other", true},
		{"git switch other", true},
		{"cd d && git switch other", true},
		{"git merge other", true},
		{"git merge --no-ff -m m other", true},
		{"git reset --keep other", true},
		{"git checkout -m other", true},
		{"git checkout --detach other", true},
		{"git switch -d other", true},
		{"git checkout -b new other", true},
		{"git switch -c new other", true},
		{command: "git checkout side"},
		{command: "git switch side"},
		{command: "git merge side"},
		{command: "git reset --keep side"},
		{command: "git checkout --no-overwrite-ignore other"},
		{command: "git switch --no-overwrite-ignore other"},
		{command: "git merge --no-overwrite-ignore other"},
		{command: "git checkout -b new"},
		{command: "git switch -c new"},
		{command: "git checkout main"},
		{command: "git reset --keep"},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			r := newIgnoredRepos(t, "side")
			checkIgnoredRow(t, r, tt.command, tt.wantDeny)
		})
	}
}

// TestGitDiscardIgnoredStepBeforeMove pins, with real git 2.56, that a step
// before a plain move that may write files voids the read of the files in
// the way: the move then denies when a path it writes is one the ignore
// rules ignore, since the step may put an ignored file there, and passes
// when none is. The tree starts with no x; the row then reads file.
func TestGitDiscardIgnoredStepBeforeMove(t *testing.T) {
	tests := []struct {
		command, file, want string
		wantDeny            bool
	}{
		{"printf 'mine\\n' > x && git checkout other", "x", "theirs\n", true},
		{"printf 'mine\\n' > x; git merge other", "x", "theirs\n", true},
		{command: "printf 'mine\\n' > y.txt && git checkout side", file: "y.txt", want: "mine\n"},
		{
			command: "git commit -q --allow-empty -m z && git switch side",
			file:    "s.txt",
			want:    "s\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			r := newIgnoredRepos(t, "side")
			if err := os.Remove(filepath.Join(r.clone, "x")); err != nil {
				t.Fatal(err)
			}
			g := NewGitDiscard(config.Config{})
			g.emit = func(notify.Event) {}
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: r.clone})
			switch {
			case tt.wantDeny && d == nil:
				t.Fatalf("Check(%q) = allow, want deny", tt.command)
			case !tt.wantDeny && d != nil:
				t.Fatalf("Check(%q) = %q, want allow", tt.command, d.Reason)
			}
			runShell(t, r.clone, tt.command)
			if !readsAs(filepath.Join(r.clone, tt.file), tt.want) {
				t.Fatalf("after %q %s does not read %q", tt.command, tt.file, tt.want)
			}
		})
	}
}

// TestGitDiscardIgnoredTagLikeBranch pins, with real git 2.56, that belt
// reads what a checkout or switch writes from as git does when a tag has a
// branch's name: the local branch first, for a move, a --detach and a path
// checkout alike, with `-` read as the branch it names, then rev-parse's
// order, then a remote-tracking branch git creates the branch from. A merge
// and a reset take rev-parse's order, the tag first. tag names the tag
// made at the commit at, and gone a local branch deleted first.
func TestGitDiscardIgnoredTagLikeBranch(t *testing.T) {
	tests := []struct {
		previous, tag, at, gone, command string
		wantDeny                         bool
	}{
		{"side", "other", "main", "", "git checkout other", true},
		{"side", "other", "main", "", "git switch other", true},
		{"side", "other", "main", "", "git checkout -f other", true},
		{"side", "other", "main", "", "git switch -f other", true},
		{"side", "other", "main", "", "git checkout --detach other", true},
		{"side", "other", "main", "", "git checkout other -- .", true},
		{previous: "side", tag: "other", at: "main", command: "git merge other"},
		{previous: "side", tag: "other", at: "main", command: "git reset --keep other"},
		{"other", "other", "main", "", "git checkout -", true},
		{"other", "other", "main", "", "git checkout -f -", true},
		{"other", "other", "main", "", "git switch -", true},
		{"other", "other", "main", "", "git switch -f -", true},
		{previous: "side", tag: "side", at: "other", command: "git checkout side"},
		{previous: "side", tag: "side", at: "other", command: "git checkout -f side"},
		{previous: "side", tag: "side", at: "other", command: "git switch -f side"},
		{previous: "side", tag: "side", at: "other", command: "git checkout --detach side"},
		{previous: "side", tag: "side", at: "other", command: "git checkout -f -"},
		{"side", "", "", "other", "git checkout other", true},
		{"side", "", "", "other", "git switch other", true},
		{"side", "", "", "other", "git checkout -f other", true},
		// A word with a suffix resolves in rev-parse order, the tag first:
		// git warns the name is ambiguous and writes the tag's x.
		{"side", "side", "other", "", "git checkout side~0", true},
		{"side", "side", "other", "", "git switch --detach side^0", true},
		{"side", "side", "other", "", "git checkout side^{commit}", true},
		{"side", "side", "other", "", "git checkout -f side~0", true},
		{"side", "side", "other", "", "git switch -f --detach side^{commit}", true},
		// @{0} reads the reflog, which the branch has and the tag lacks.
		{previous: "side", tag: "side", at: "other", command: "git checkout side@{0}"},
	}
	for _, tt := range tests {
		name := tt.previous + "/" + tt.tag + "@" + tt.at + "/" + tt.gone + "/" + tt.command
		t.Run(name, func(t *testing.T) {
			r := newIgnoredRepos(t, tt.previous)
			if tt.tag != "" {
				r.git(r.clone, "tag", tt.tag, tt.at)
			}
			if tt.gone != "" {
				r.git(r.clone, "branch", "-q", "-D", tt.gone)
			}
			checkIgnoredRow(t, r, tt.command, tt.wantDeny)
		})
	}
}

// TestGitDiscardProofTagLikeBranch pins, with real git 2.56, that the proof
// reads the tree a path checkout writes from as git does when a tag has
// the branch's name: the local branch first. The branch other tracks n.txt,
// the branch withu tracks u.txt, and the tag other sits at tagAt. With an
// untracked n.txt in the tree, `git checkout other -- .` overwrites it from
// the branch, which belt denies though the tag lacks n.txt; with an
// untracked u.txt it keeps it, which belt passes though the tag tracks u.txt.
// A word with a suffix (`other~0`) resolves in rev-parse order, the tag
// first, the other way round.
func TestGitDiscardProofTagLikeBranch(t *testing.T) {
	tests := []struct {
		tagAt, file, word string
		wantDeny          bool
	}{
		{"main", "n.txt", "other", true},
		{"withu", "u.txt", "other", false},
		{"main", "n.txt", "other~0", false},
		{"withu", "u.txt", "other~0", true},
		{"withu", "u.txt", "other^{commit}", true},
	}
	for _, tt := range tests {
		t.Run(tt.tagAt+"/"+tt.file+"/"+tt.word, func(t *testing.T) {
			r := newDiscardRepos(t)
			r.git(r.clone, "checkout", "-q", "-b", "other")
			r.local(map[string]string{"n.txt": "theirs\n"})
			r.git(r.clone, "add", "n.txt")
			r.git(r.clone, "commit", "-q", "-m", "add n")
			r.git(r.clone, "checkout", "-q", "-b", "withu", "main")
			r.local(map[string]string{"u.txt": "theirs\n"})
			r.git(r.clone, "add", "u.txt")
			r.git(r.clone, "commit", "-q", "-m", "add u")
			r.git(r.clone, "checkout", "-q", "main")
			r.git(r.clone, "tag", "other", tt.tagAt)
			r.local(map[string]string{tt.file: "mine\n"})
			command := "git checkout " + tt.word + " -- ."
			g := NewGitDiscard(config.Config{})
			g.emit = func(notify.Event) {}
			d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
			switch {
			case tt.wantDeny && d == nil:
				t.Fatalf("Check(%q) = allow, want deny", command)
			case !tt.wantDeny && d != nil:
				t.Fatalf("Check(%q) = %q, want allow", command, d.Reason)
			}
			runShell(t, r.clone, command)
			if kept := readsAs(filepath.Join(r.clone, tt.file), "mine\n"); kept == tt.wantDeny {
				t.Fatalf("after %q the untracked %s kept = %v; the row pins the opposite",
					command, tt.file, kept)
			}
		})
	}
}

// newIgnoredRepos builds the tree the ignored-file rows start from: main
// ignores x and build/ and holds both untracked, the branch other tracks
// x, the branch side adds s.txt alone, and previous is the branch checked
// out before main (@{-1}).
func newIgnoredRepos(t *testing.T, previous string) discardRepos {
	t.Helper()
	r := newDiscardRepos(t)
	r.local(map[string]string{".gitignore": "x\nbuild/\n"})
	r.git(r.clone, "add", ".gitignore")
	r.git(r.clone, "commit", "-q", "-m", "ignore x")
	r.git(r.clone, "push", "-q", "origin", "main")
	r.git(r.clone, "checkout", "-q", "-b", "other")
	r.local(map[string]string{"x": "theirs\n"})
	r.git(r.clone, "add", "-f", "x")
	r.git(r.clone, "commit", "-q", "-m", "track x")
	r.git(r.clone, "push", "-q", "origin", "other")
	r.git(r.clone, "checkout", "-q", "-b", "side", "main")
	r.local(map[string]string{"s.txt": "s\n"})
	r.git(r.clone, "add", "s.txt")
	r.git(r.clone, "commit", "-q", "-m", "add s")
	r.git(r.clone, "checkout", "-q", previous)
	r.git(r.clone, "checkout", "-q", "main")
	r.local(map[string]string{"x": "mine\n", "build/out.o": "o\n"})
	if out, ok := gitStatusPorcelain(context.Background(), r.clone); !ok || out != "" {
		t.Fatalf("git status = %q, %v; want a clean tree", out, ok)
	}
	return r
}

// checkIgnoredRow checks command in the tree newIgnoredRepos built, then
// runs it and reads x: a row that denies shows git overwrites x, and one
// that passes that git keeps it.
func checkIgnoredRow(t *testing.T, r discardRepos, command string, wantDeny bool) {
	t.Helper()
	g := NewGitDiscard(config.Config{})
	g.emit = func(notify.Event) {}
	d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
	switch {
	case wantDeny && d == nil:
		t.Fatalf("Check(%q) = allow, want deny", command)
	case !wantDeny && d != nil:
		t.Fatalf("Check(%q) = %q, want allow", command, d.Reason)
	}
	runShell(t, r.clone, command)
	if kept := readsAs(filepath.Join(r.clone, "x"), "mine\n"); kept == wantDeny {
		t.Fatalf("after %q the ignored x kept = %v; the row pins the opposite", command, kept)
	}
}

// TestGitDiscardScriptGitRealRepos pins, against real git, how a script in
// another language is judged by its words (readScriptGit) in three trees:
// one with an ignored build/out.o on disk and a clean git status, one with
// a changed tracked file, and one with neither. A script that names git
// with only reading subcommands passes in all three; one that names a
// subcommand that may overwrite an ignored file passes only in the tree
// with neither; one that may drop stash entries passes in none.
func TestGitDiscardScriptGitRealRepos(t *testing.T) {
	type verdict struct{ ignored, dirty, plain bool }
	discard := verdict{ignored: true, dirty: true}
	tests := []struct {
		name, command string
		deny          verdict
	}{
		{
			name:    "a Python status read",
			command: `python3 -c 'import subprocess; print(subprocess.check_output(["git","status","--porcelain"]))'`,
		},
		{
			name:    "a Python heredoc rev-parse",
			command: "python3 - <<'EOF'\nimport subprocess\nprint(subprocess.check_output(['git', 'rev-parse', 'HEAD']))\nEOF",
		},
		{
			name:    "a node log read",
			command: `node -e 'console.log(require("child_process").execSync("git log -1 --format=%H").toString())'`,
		},
		{
			name:    "a read with a cwd",
			command: `python3 -c 'import subprocess; subprocess.run(["git","log","-1"], cwd=".")'`,
		},
		{
			name:    "a bash -c and the word git",
			command: "python3 - <<'EOF'\nimport subprocess\nsubprocess.run(['bash', '-c', 'ls'])\nprint('git')\nEOF",
		},
		{
			name:    "asyncio",
			command: "python3 - <<'EOF'\nimport asyncio\nasyncio.run(asyncio.create_subprocess_exec('git', 'reset', '--hard'))\nEOF",
			deny:    discard,
		},
		{
			name:    "GitPython",
			command: `python3 -c 'import git; git.Repo(".").git.reset("--hard")'`,
			deny:    discard,
		},
		{
			name:    "the sh library",
			command: `python3 -c 'import sh; sh.git.reset("--hard")'`,
			deny:    discard,
		},
		{
			name:    "deno eval",
			command: `deno eval 'new Deno.Command("git",{args:["reset","--hard"]}).outputSync()'`,
			deny:    discard,
		},
		{
			name:    "php -r",
			command: `php -r 'system("git reset --hard");'`,
			deny:    discard,
		},
		{
			name:    "lua -e",
			command: `lua -e 'os.execute("git reset --hard")'`,
			deny:    discard,
		},
		{
			name:    "awk",
			command: `awk 'BEGIN{system("git reset --hard")}'`,
			deny:    discard,
		},
		{
			name:    "a script on a file descriptor",
			command: "python3 /dev/fd/3 3<<'EOF'\nimport os\nos.system('git reset --hard')\nEOF",
			deny:    discard,
		},
		{
			name:    "a stash clear",
			command: `python3 -c 'import os; os.system("git stash clear")'`,
			deny:    verdict{ignored: true, dirty: true, plain: true},
		},
		{
			name:    "an rm that keeps ignored files",
			command: `python3 -c 'import subprocess; subprocess.run(["git", "rm", "-r", "--cached", "b.txt"])'`,
			deny:    verdict{dirty: true},
		},
	}
	trees := map[string]func(r discardRepos){
		"ignored": func(r discardRepos) {
			r.local(map[string]string{".gitignore": "build/\n"})
			r.git(r.clone, "add", ".gitignore")
			r.git(r.clone, "commit", "-q", "-m", "ignore build")
			r.local(map[string]string{"build/out.o": "o\n"})
			if out, ok := gitStatusPorcelain(context.Background(), r.clone); !ok || out != "" {
				t.Fatalf("git status = %q, %v; want a clean tree", out, ok)
			}
		},
		"dirty": func(r discardRepos) { r.local(map[string]string{"a.txt": "mine\n"}) },
		"plain": func(discardRepos) {},
	}
	for tree, build := range trees {
		r := newDiscardRepos(t)
		build(r)
		for _, tt := range tests {
			t.Run(tree+"/"+tt.name, func(t *testing.T) {
				want := map[string]bool{
					"ignored": tt.deny.ignored, "dirty": tt.deny.dirty, "plain": tt.deny.plain,
				}[tree]
				g := NewGitDiscard(config.Config{})
				g.emit = func(notify.Event) {}
				d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: r.clone})
				switch {
				case want && d == nil:
					t.Fatalf("Check(%q) = allow, want deny", tt.command)
				case !want && d != nil:
					t.Fatalf("Check(%q) = %q, want allow", tt.command, d.Reason)
				case d != nil && !strings.Contains(d.Reason, scriptGitHint):
					t.Fatalf(
						"Check(%q) = %q, want the hint %q",
						tt.command,
						d.Reason,
						scriptGitHint,
					)
				}
			})
		}
	}
}

// TestGitDiscardSuffixSourceReason pins, with real git 2.56, that a denial
// names what a word with a suffix resolves to as the user wrote it, not as
// a branch ref: the tag side tracks x, the branch side does not.
func TestGitDiscardSuffixSourceReason(t *testing.T) {
	for _, command := range []string{
		"git switch -f --detach side^{commit}",
		"git checkout side^{commit}",
	} {
		t.Run(command, func(t *testing.T) {
			r := newIgnoredRepos(t, "side")
			r.git(r.clone, "tag", "side", "other")
			g := NewGitDiscard(config.Config{})
			g.emit = func(notify.Event) {}
			d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone})
			const want = "git writes side^{commit} over the ignored file `x`"
			if d == nil || !strings.Contains(d.Reason, want) {
				t.Fatalf("Check(%q) = %v, want a denial that says %q", command, d, want)
			}
		})
	}
}

// TestGitDiscardIgnoredSequencerMove pins, with real git 2.56, that a pull,
// rebase, cherry-pick and revert overwrite an ignored file x their source
// tracks with no -f, and that belt denies each (moveOverwrites), while one
// whose source tracks no x passes. In the tree newIgnoredRepos builds the
// upstream origin/main tracks no x and the branch other does; setup, when
// set, changes the tree first.
func TestGitDiscardIgnoredSequencerMove(t *testing.T) {
	// pickFromOther gives other a tip commit that adds y.txt alone, so a
	// cherry-pick of it writes no x though other tracks x.
	pickFromOther := func(r discardRepos) {
		r.git(r.clone, "checkout", "-q", "other")
		r.local(map[string]string{"y.txt": "y\n"})
		r.git(r.clone, "add", "y.txt")
		r.git(r.clone, "commit", "-q", "-m", "add y")
		r.git(r.clone, "checkout", "-q", "main")
		r.local(map[string]string{"x": "mine\n"})
	}
	// untrackX checks out a branch whose last commit stops tracking x, which
	// a revert of it tracks again.
	untrackX := func(r discardRepos) {
		r.git(r.clone, "checkout", "-q", "-b", "untrack", "other")
		r.git(r.clone, "rm", "-q", "--cached", "x")
		r.git(r.clone, "commit", "-q", "-m", "untrack x")
		r.local(map[string]string{"x": "mine\n"})
	}
	tests := []struct {
		command  string
		setup    func(discardRepos)
		wantDeny bool
	}{
		{command: "git pull . other", wantDeny: true},
		{command: "git pull origin other", wantDeny: true},
		{command: "git pull --rebase . other", wantDeny: true},
		{command: "git pull --no-rebase origin other", wantDeny: true},
		{command: "git rebase other", wantDeny: true},
		{command: "git rebase --onto other main", wantDeny: true},
		{command: "git cherry-pick other", wantDeny: true},
		{command: "git cherry-pick -n other", wantDeny: true},
		{command: "git revert --no-edit HEAD", setup: untrackX, wantDeny: true},
		{command: "git pull"},
		{command: "git pull --rebase"},
		{command: "git pull origin main"},
		{command: "git rebase origin/main"},
		{command: "git rebase side"},
		{command: "git cherry-pick side"},
		{command: "git cherry-pick other", setup: pickFromOther},
		{command: "git revert --no-edit side"},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			r := newIgnoredRepos(t, "side")
			if tt.setup != nil {
				tt.setup(r)
			}
			checkIgnoredRow(t, r, tt.command, tt.wantDeny)
		})
	}
}

// everydayCommands are the moves, sequencer steps and scripts an agent runs
// in a working repository every day, which pass on any tree.
var everydayCommands = []string{
	"git checkout main",
	"git checkout -b topic",
	"git switch feat",
	"git merge origin/main",
	"git pull",
	"git pull --rebase",
	"git fetch && git rebase origin/main",
	"git rebase -i HEAD~3",
	"git rebase --continue",
	"git cherry-pick --continue",
	"git stash list",
	"python3 - <<'EOF'\nimport subprocess, sys\n" +
		"sys.exit(subprocess.run([sys.executable, '-m', 'pytest', '-q']).returncode)\nEOF",
	`python3 -c 'import subprocess; print(subprocess.check_output(["git", "status"]).decode())'`,
	`"$EDITOR" notes.txt`,
}

// newEverydayRepos builds a clone on main, which tracks origin/main, with
// three commits past its first, a branch feat, a .gitignore that ignores
// build/ and *.log, and ignored files on disk; git status reads clean.
func newEverydayRepos(t *testing.T) discardRepos {
	t.Helper()
	r := newDiscardRepos(t)
	r.local(map[string]string{".gitignore": "build/\n*.log\n"})
	r.git(r.clone, "add", ".gitignore")
	r.git(r.clone, "commit", "-q", "-m", "ignore build output")
	for _, name := range []string{"c1.txt", "c2.txt", "c3.txt"} {
		r.local(map[string]string{name: name + "\n"})
		r.git(r.clone, "add", name)
		r.git(r.clone, "commit", "-q", "-m", name)
	}
	r.git(r.clone, "push", "-q", "origin", "main")
	r.git(r.clone, "branch", "feat")
	r.local(map[string]string{"build/out.o": "o\n", "build/cache/x": "x\n", "debug.log": "log\n"})
	if out, ok := gitStatusPorcelain(context.Background(), r.clone); !ok || out != "" {
		t.Fatalf("git status = %q, %v; want a clean tree", out, ok)
	}
	return r
}

// TestGitDiscardEverydayRealRepos pins, against real git, that the
// everydayCommands pass in a tree whose only files outside HEAD are
// ignored, and in one with a changed tracked file and an untracked one
// besides.
func TestGitDiscardEverydayRealRepos(t *testing.T) {
	t.Setenv("EDITOR", "vi")
	trees := map[string]func(r discardRepos){
		"ignored": func(discardRepos) {},
		"dirty": func(r discardRepos) {
			r.local(map[string]string{"a.txt": "mine\n", "new.txt": "new\n"})
		},
	}
	for tree, build := range trees {
		r := newEverydayRepos(t)
		build(r)
		for _, command := range everydayCommands {
			t.Run(tree+"/"+command, func(t *testing.T) {
				g := NewGitDiscard(config.Config{})
				g.emit = func(notify.Event) {}
				if d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.clone}); d != nil {
					t.Fatalf("Check(%q) = %q, want allow", command, d.Reason)
				}
			})
		}
	}
}
