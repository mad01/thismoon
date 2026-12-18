package mcpserver

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd/gitcmdtest"
)

// TestHandleRepoPullStartsNoProgramTheRepoNames: csl_repo_pull on a clone
// whose own config names a program for the fsmonitor and for each hook a
// status or a pull runs lands the pull with none of those programs
// started.
func TestHandleRepoPullStartsNoProgramTheRepoNames(t *testing.T) {
	gitcmdtest.Isolate(t)
	reposRoot := setupRepoEnv(t, nil)
	clone := filepath.Join(reposRoot, "org", "behind")
	gitcmdtest.Behind(t, clone, "https://github.com/org/behind.git")
	ran := gitcmdtest.Plant(t, clone)
	gitcmdtest.Restat(t, filepath.Join(clone, "a.txt"))

	_, out, err := handleRepoPull(context.Background(), nil, repoPullInput{Name: "org/behind"})
	if err != nil {
		t.Fatalf("handleRepoPull: %v", err)
	}
	if !out.Updated || out.Warning != "" {
		t.Errorf(
			"updated %v warning %q, want the pull landed with no warning",
			out.Updated,
			out.Warning,
		)
	}
	if got := ran(); len(got) != 0 {
		t.Errorf("csl_repo_pull started %v from the clone's config, want nothing", got)
	}
}
