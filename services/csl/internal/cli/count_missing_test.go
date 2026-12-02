package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/indexbuild/indexbuildtest"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// fleetCount runs csl count for fleetMarker with the flags as set and
// returns stdout and stderr.
func fleetCount(t *testing.T) (string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if err := runCount(cmd, []string{fleetMarker}); err != nil {
		t.Fatalf("csl count %s: %v\nstderr:\n%s", fleetMarker, err, stderr.String())
	}
	return stdout.String(), stderr.String()
}

// countFleet lays out the shared fleet with only acme/alpha indexed and the
// count kept in-process, and returns it.
func countFleet(t *testing.T) indexbuildtest.Fleet {
	t.Helper()
	keepSearchFlags(t)
	keepCountFlags(t)
	keepCountInProcess(t)
	fleet := indexbuildtest.New(t)
	fleet.Index(t, "acme/alpha")
	return fleet
}

// TestRunCount_BuildsWhatTheIndexNeverHeld: a count whose scope holds repos
// the index never held builds them before it answers, as csl search does,
// so it counts every repo.
func TestRunCount_BuildsWhatTheIndexNeverHeld(t *testing.T) {
	fleet := countFleet(t)
	countGroupByFlag = "repo"
	countNamesFlag = true

	stdout, stderr := fleetCount(t)
	if got := sortedLines(stdout); !slices.Equal(got, fleetRepos) {
		t.Errorf("count names %q, want %q\nstderr:\n%s", got, fleetRepos, stderr)
	}
	if !strings.Contains(stderr, "Indexing 2 repo(s)") {
		t.Errorf("count does not say it builds the 2 missing repos:\n%s", stderr)
	}
	if got := indexbuildtest.Indexed(t, fleet.IndexDir); !slices.Equal(got, fleetRepos) {
		t.Errorf("index after the count holds %q, want %q", got, fleetRepos)
	}
}

// TestRunCount_NothingMissingRunsNoGit: with every repo of the scope
// recorded, a count runs no git at all: the check for repos the index never
// held fingerprints only the repos it finds missing.
func TestRunCount_NothingMissingRunsNoGit(t *testing.T) {
	fleet := countFleet(t)
	fleet.Index(t, "acme/beta", "acme/gamma")
	gitCalls := fleet.FakeGit(t)

	stdout, stderr := fleetCount(t)
	if stdout != "3\n" || stderr != "" {
		t.Errorf("count = %q, stderr %q; want 3 and nothing on stderr", stdout, stderr)
	}
	if calls := gitCalls(); len(calls) != 0 {
		t.Errorf("count with nothing missing ran git %d time(s): %q", len(calls), calls)
	}
}

// TestRunCount_HeldLockCountsWithoutThem: while another writer holds the
// sync lock, a count runs no git, builds nothing, says in one line how many
// repos it goes on without, and counts the repos the index holds.
func TestRunCount_HeldLockCountsWithoutThem(t *testing.T) {
	fleet := countFleet(t)
	unlock, err := syncer.Lock(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	gitCalls := fleet.FakeGit(t)

	stdout, stderr := fleetCount(t)
	if calls := gitCalls(); len(calls) != 0 {
		t.Errorf("count under a held lock ran git %d time(s): %q", len(calls), calls)
	}
	if stdout != "1\n" {
		t.Errorf("count = %q, want 1\nstderr:\n%s", stdout, stderr)
	}
	if lines := sortedLines(stderr); len(lines) != 1 ||
		!strings.HasPrefix(lines[0], "2 repo(s) not indexed yet, counting without them") {
		t.Errorf("stderr = %q, want one line saying 2 repos are not indexed yet", stderr)
	}
	if got := indexbuildtest.Indexed(t, fleet.IndexDir); !slices.Equal(got, []string{"acme/alpha"}) {
		t.Errorf("index after the count holds %q, want only acme/alpha", got)
	}
}
