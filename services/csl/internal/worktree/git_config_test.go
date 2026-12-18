package worktree

import (
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd/gitcmdtest"
	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// TestFingerprintStartsNoProgramTheRepoNames: fingerprinting a dirty
// linked worktree, which lists its changed files with a git status of its
// own, starts none of the programs its repo's config names for the
// fsmonitor and the hooks a status may run.
func TestFingerprintStartsNoProgramTheRepoNames(t *testing.T) {
	gitcmdtest.Isolate(t)
	f := worktreetest.New(t, t.TempDir(), "feature")
	ran := gitcmdtest.Plant(t, f.Worktree)
	worktreetest.Write(t, f.Worktree, "new.go", "package main\n")
	gitcmdtest.Restat(t, filepath.Join(f.Worktree, "main.go"))

	fp, err := fingerprint(f.Worktree)
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	if !fp.Dirty {
		t.Fatal("the worktree reads clean, want it dirty so its changed files are listed")
	}
	if got := ran(); len(got) != 0 {
		t.Errorf("fingerprinting the worktree started %v from its repo's config, want nothing", got)
	}
}
