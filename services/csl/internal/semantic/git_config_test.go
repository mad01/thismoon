package semantic

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd/gitcmdtest"
)

// TestRawGitFilesStartsNoProgramTheRepoNames: listing a repo's tracked
// files starts none of the programs its own config names for the
// fsmonitor and the hooks, and still lists them.
func TestRawGitFilesStartsNoProgramTheRepoNames(t *testing.T) {
	gitcmdtest.Isolate(t)
	repo := gitcmdtest.Repo(t, filepath.Join(t.TempDir(), "repo"))
	ran := gitcmdtest.Plant(t, repo)
	gitcmdtest.Restat(t, filepath.Join(repo, "a.txt"))

	files, err := rawGitFiles(repo)
	if err != nil {
		t.Fatalf("rawGitFiles: %v", err)
	}
	if !slices.Equal(files, []string{"a.txt"}) {
		t.Errorf("rawGitFiles = %v, want [a.txt]", files)
	}
	if got := ran(); len(got) != 0 {
		t.Errorf("listing the repo started %v from its own config, want nothing", got)
	}
}
