package mcpserver

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/indexbuild/indexbuildtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// TestDiscoveryCache_ReusesOneWalkForTheTTL: calls within discoveryTTL of a
// walk get its repos, so a repo cloned meanwhile shows up only once the TTL
// runs out; a config with other dirs walks again at once; and a caller that
// changes its copy does not change the next caller's.
func TestDiscoveryCache_ReusesOneWalkForTheTTL(t *testing.T) {
	fleet := indexbuildtest.New(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var c discoveryCache
	start := time.Now()
	count := func(cfg *config.Config, at time.Time) int {
		t.Helper()
		repos, _, err := c.discover(cfg, at)
		if err != nil {
			t.Fatal(err)
		}
		n := len(repos)
		if n > 0 {
			repos[0].Name = "changed/by-caller"
		}
		return n
	}

	if n := count(cfg, start); n != 3 {
		t.Fatalf("first walk found %d repos, want 3", n)
	}
	delta := filepath.Join(fleet.Root, "acme", "delta")
	worktreetest.Write(t, delta, "README.md", indexbuildtest.Marker+"\n")
	worktreetest.Git(t, delta, "init", "-q", "-b", "main")

	if n := count(cfg, start.Add(discoveryTTL-time.Millisecond)); n != 3 {
		t.Errorf("walk within the TTL found %d repos, want the cached 3", n)
	}
	repos, _, err := c.discover(cfg, start.Add(discoveryTTL-time.Millisecond))
	if err != nil || repos[0].Name == "changed/by-caller" {
		t.Errorf("cached repos = %v, %v; want them untouched by an earlier caller", repos, err)
	}
	if n := count(cfg, start.Add(discoveryTTL)); n != 4 {
		t.Errorf("walk once the TTL ran out found %d repos, want 4 with acme/delta", n)
	}

	other := *cfg
	other.Dirs = []string{t.TempDir()}
	if n := count(&other, start.Add(discoveryTTL)); n != 0 {
		t.Errorf("walk of other dirs found %d repos, want 0", n)
	}
}

// TestDiscoveryCache_KeysOnTheExpandedDirs: a "~" dir names another
// directory once HOME changes, so the walk runs again at once instead of
// serving the old HOME's repos until the TTL runs out.
func TestDiscoveryCache_KeysOnTheExpandedDirs(t *testing.T) {
	fleet := indexbuildtest.New(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	tilde := *cfg
	tilde.Dirs = []string{"~/" + filepath.Base(fleet.Root)}
	var c discoveryCache
	now := time.Now()

	repos, _, err := c.discover(&tilde, now)
	if err != nil || len(repos) != 3 {
		t.Fatalf("walk of %s found %d repos (%v), want the fleet's 3", tilde.Dirs[0], len(repos), err)
	}
	t.Setenv("HOME", t.TempDir())
	repos, _, err = c.discover(&tilde, now)
	if err != nil || len(repos) != 0 {
		t.Errorf("walk of %s under a new HOME found %d repos (%v), want 0", tilde.Dirs[0], len(repos), err)
	}
}
