package finder

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// missingObject is an object ID no test repo holds.
const missingObject = "0123456789abcdef0123456789abcdef01234567"

// TestHasCommit: HEAD resolves for a repo with a commit however git keeps
// the ref (loose, packed, detached, through a .git pointer), and not for the
// repos git rev-parse HEAD fails on: no commits, files staged but not
// committed, an orphan branch, a broken ref.
func TestHasCommit(t *testing.T) {
	root := t.TempDir()
	newRepo := func(name string, commit bool, then ...[]string) string {
		dir := filepath.Join(root, name)
		worktreetest.Write(t, dir, "README.md", "# "+name+"\n")
		worktreetest.Git(t, dir, "init", "-q", "-b", "main")
		if commit {
			worktreetest.Git(t, dir, "add", "README.md")
			worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
		}
		for _, args := range then {
			worktreetest.Git(t, dir, args...)
		}
		return dir
	}
	separate := func(name string, commit bool) string {
		dir := filepath.Join(root, name)
		worktreetest.Write(t, dir, "README.md", "# "+name+"\n")
		worktreetest.Git(t, dir, "init", "-q", "-b", "main",
			"--separate-git-dir", filepath.Join(root, name+".git"))
		if commit {
			worktreetest.Git(t, dir, "add", "README.md")
			worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
		}
		return dir
	}
	withRef := func(name, content string) string {
		dir := newRepo(name, false)
		worktreetest.Write(t, dir, filepath.Join(".git", "refs", "heads", "main"), content)
		return dir
	}
	linked := worktreetest.New(t, t.TempDir(), "feat")

	tests := []struct {
		name string
		dir  string
		want bool
	}{
		{"commit", newRepo("commit", true), true},
		{"no commits", newRepo("fresh", false), false},
		{"staged, no commit", newRepo("staged", false, []string{"add", "README.md"}), false},
		{"packed ref", newRepo("packed", true, []string{"pack-refs", "--all"}), true},
		{"detached HEAD", newRepo("detached", true, []string{"checkout", "-q", "--detach"}), true},
		{"orphan branch", newRepo("orphan", true, []string{"checkout", "-q", "--orphan", "other"}), false},
		{"linked worktree", linked.Worktree, true},
		{"separate git dir", separate("sep", true), true},
		{"separate git dir, no commits", separate("sep-fresh", false), false},
		{"broken ref", withRef("broken", "not an object id\n"), false},
		{"ref to a missing object", withRef("dangling", missingObject+"\n"), true},
		{"no .git", t.TempDir(), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasCommit(tc.dir); got != tc.want {
				t.Errorf("HasCommit = %v, want %v", got, tc.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, "packed", ".git", "refs", "heads", "main")); !os.IsNotExist(err) {
		t.Errorf("packed ref case still has a loose ref (stat: %v); it tests nothing", err)
	}
}

// TestHasCommit_Reftable: under the reftable ref format, whose HEAD file
// names no branch, a fresh git init has no commit and a repo with one does.
func TestHasCommit_Reftable(t *testing.T) {
	root := t.TempDir()
	fresh, committed := filepath.Join(root, "fresh"), filepath.Join(root, "committed")
	for _, dir := range []string{fresh, committed} {
		worktreetest.Write(t, dir, "README.md", "# reftable\n")
		cmd := exec.Command("git", "init", "-q", "-b", "main", "--ref-format=reftable", dir)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("this git has no reftable format: %v\n%s", err, out)
		}
	}
	worktreetest.Git(t, committed, "add", "README.md")
	worktreetest.Git(t, committed, "commit", "-q", "-m", "initial")
	head, err := os.ReadFile(filepath.Join(fresh, ".git", "HEAD"))
	if err != nil || !strings.Contains(string(head), reftableHead) {
		t.Fatalf("reftable HEAD = %q, %v; want it to name %s", head, err, reftableHead)
	}

	if HasCommit(fresh) {
		t.Error("HasCommit(fresh reftable repo) = true, want false")
	}
	if !HasCommit(committed) {
		t.Error("HasCommit(reftable repo with a commit) = false, want true")
	}
}

// TestReadHead_SignalMovesWithHEAD: the signal changes when HEAD or the ref
// it names moves (a commit, a checkout), and not when git's view changes
// without them (a staged file, a config change). Under reftable, where a
// staged file in the object store counts as a commit, the first commit
// moves it.
func TestReadHead_SignalMovesWithHEAD(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	worktreetest.Write(t, dir, "README.md", "# repo\n")
	worktreetest.Git(t, dir, "init", "-q", "-b", "main")
	worktreetest.Git(t, dir, "add", "README.md")
	worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
	signal := func() string { return ReadHead(dir).Signal }
	start := signal()
	if start == "" {
		t.Fatal("ReadHead of a repo with a commit has no signal")
	}

	worktreetest.Write(t, dir, "b.txt", "b\n")
	worktreetest.Git(t, dir, "add", "b.txt")
	worktreetest.Git(t, dir, "config", "user.name", "Someone Else")
	if got := signal(); got != start {
		t.Errorf("signal after a staged file and a config change = %q, want %q", got, start)
	}
	worktreetest.Git(t, dir, "commit", "-q", "-m", "second")
	committed := signal()
	if committed == start {
		t.Error("signal did not move with a commit")
	}
	worktreetest.Git(t, dir, "checkout", "-q", "-b", "other")
	if signal() == committed {
		t.Error("signal did not move with a checkout")
	}

	reftable := filepath.Join(t.TempDir(), "reftable")
	worktreetest.Write(t, reftable, "README.md", "# reftable\n")
	cmd := exec.Command("git", "init", "-q", "-b", "main", "--ref-format=reftable", reftable)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("this git has no reftable format: %v\n%s", err, out)
	}
	worktreetest.Git(t, reftable, "add", "README.md")
	staged := ReadHead(reftable)
	if !staged.Commit {
		t.Error("ReadHead(reftable repo with a staged file).Commit = false, want true: objects are stored")
	}
	worktreetest.Git(t, reftable, "commit", "-q", "-m", "initial")
	if ReadHead(reftable).Signal == staged.Signal {
		t.Error("reftable signal did not move with the first commit")
	}
}

// BenchmarkHasCommit_Missing prices the check a call makes for each repo
// state.json has no entry for: on a first run, every configured repo.
func BenchmarkHasCommit_Missing(b *testing.B) {
	root := b.TempDir()
	dir := filepath.Join(root, "repo")
	worktreetest.Write(b, dir, "README.md", "# bench\n")
	worktreetest.Git(b, dir, "init", "-q", "-b", "main")
	worktreetest.Git(b, dir, "add", "README.md")
	worktreetest.Git(b, dir, "commit", "-q", "-m", "initial")
	for b.Loop() {
		if !HasCommit(dir) {
			b.Fatal("HasCommit = false")
		}
	}
}
