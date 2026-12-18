package mcpserver

import (
	"context"
	"path/filepath"
	"strings"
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

// TestHandleRepoPullRefusesProgramInOwnConfig: csl_repo_pull on a clone
// whose own config names a program for the pull to start fails with an
// error that names the key, and fetches nothing and starts nothing.
func TestHandleRepoPullRefusesProgramInOwnConfig(t *testing.T) {
	gitcmdtest.Isolate(t)
	reposRoot := setupRepoEnv(t, nil)
	clone := filepath.Join(reposRoot, "org", "behind")
	gitcmdtest.Behind(t, clone, "https://github.com/org/behind.git")
	marker, runs := gitcmdtest.Marker(t)
	gitcmdtest.Git(t, clone, "config", "remote.origin.uploadpack", marker)
	heads := gitcmdtest.Git(t, clone, "rev-parse", "HEAD", "origin/main")

	_, _, err := handleRepoPull(context.Background(), nil, repoPullInput{Name: "org/behind"})
	if err == nil || !strings.Contains(err.Error(), "remote.origin.uploadpack") {
		t.Errorf("handleRepoPull: %v, want a refusal naming remote.origin.uploadpack", err)
	}
	if n := runs(); n != 0 {
		t.Errorf("csl_repo_pull ran the program remote.origin.uploadpack names %d times", n)
	}
	if after := gitcmdtest.Git(t, clone, "rev-parse", "HEAD", "origin/main"); after != heads {
		t.Errorf("the refused pull moved HEAD and origin/main from %q to %q", heads, after)
	}
}
