package search

import (
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd/gitcmdtest"
)

// TestGitReadsStartNoProgramTheRepoNames: a repo whose own config names a
// program for the fsmonitor and for each hook a status may run, with a
// tracked file whose stat data no longer matches the index, is
// fingerprinted, counted, checked against its upstream and listed with
// none of those programs started.
func TestGitReadsStartNoProgramTheRepoNames(t *testing.T) {
	gitcmdtest.Isolate(t)
	repo := filepath.Join(t.TempDir(), "repo")
	gitcmdtest.Behind(t, repo, "https://example.com/org/repo.git")
	ran := gitcmdtest.Plant(t, repo)
	gitcmdtest.Restat(t, filepath.Join(repo, "a.txt"))

	if _, err := Fingerprint(repo); err != nil {
		t.Fatalf("Fingerprint: %v", err)
	}
	if _, _, err := DirtyInfo(repo); err != nil {
		t.Fatalf("DirtyInfo: %v", err)
	}
	if _, _, _, err := AheadBehind(repo); err != nil {
		t.Fatalf("AheadBehind: %v", err)
	}
	if _, err := TrackedFiles(repo); err != nil {
		t.Fatalf("TrackedFiles: %v", err)
	}
	if got := ran(); len(got) != 0 {
		t.Errorf("reading the repo started %v from its own config, want nothing", got)
	}
}
