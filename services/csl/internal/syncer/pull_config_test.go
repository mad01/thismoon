package syncer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd/gitcmdtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// TestPullRepoStartsNoProgramTheRepoNames: a sync pull of a clone whose
// own config names a program for the fsmonitor and for each hook a status
// or a pull runs lands with none of those programs started.
func TestPullRepoStartsNoProgramTheRepoNames(t *testing.T) {
	gitcmdtest.Isolate(t)
	const url = "https://example.com/org/behind.git"
	dir := filepath.Join(t.TempDir(), "behind")
	gitcmdtest.Behind(t, dir, url)
	ran := gitcmdtest.Plant(t, dir)
	gitcmdtest.Restat(t, filepath.Join(dir, "a.txt"))

	r := pullRepo(
		context.Background(),
		finder.Repo{Name: "org/behind", Path: dir, Remote: url},
		false,
	)
	if r.Status != "updated" {
		t.Fatalf("pull status %q message %q, want updated", r.Status, r.Message)
	}
	if got := ran(); len(got) != 0 {
		t.Errorf("the sync pull started %v from the clone's config, want nothing", got)
	}
}
