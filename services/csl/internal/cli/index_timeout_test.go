package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/search/gittest"
)

// TestIndexCommand_TimedOutRepoIsLeftAsItWas: `csl index` leaves a repo
// whose git runs past the bound as it was: no build and no record, its
// entry and shards kept, git asked about it once, and one warning line
// naming it and the bound. The stale repo beside it is indexed. `csl index
// --status` then calls it timed-out, never fresh.
func TestIndexCommand_TimedOutRepoIsLeftAsItWas(t *testing.T) {
	slowDir := setupSyncE2ERepo(t, "slow")
	fastDir := setupSyncE2ERepo(t, "fast")
	setupTestConfig(t, "dirs:\n  - "+filepath.Dir(slowDir)+"\n  - "+filepath.Dir(fastDir)+"\n")
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := search.IndexRepo(indexDir, finder.Repo{Name: "org/slow", Path: slowDir}, nil); err != nil {
		t.Fatal(err)
	}
	old := search.RepoState{
		Fingerprint: "indexed-before-git-hung",
		IndexedAt:   time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC),
	}
	state := search.EmptyState()
	state.SetRepo(slowDir, old)
	if err := state.Save(indexDir); err != nil {
		t.Fatal(err)
	}
	before := gittest.ShardTimes(t, indexDir)
	calls := gittest.HangIn(t, slowDir)
	t.Cleanup(search.SetGitTimeout(300 * time.Millisecond))
	search.InvalidateFingerprint(slowDir)

	var out, errOut, reports bytes.Buffer
	err = runIndexWith(indexTestCmd(&out, &errOut), progstatus.NewWriter(&reports, "csl"))
	if err != nil {
		t.Fatalf("csl index: %v\n%s", err, errOut.String())
	}
	if !strings.Contains(out.String(), "indexed 1 repo(s)") {
		t.Errorf("stdout = %q, want one repo indexed", out.String())
	}
	state, err = search.LoadState(indexDir)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := state.GetRepo(slowDir); got.Fingerprint != old.Fingerprint || !got.IndexedAt.Equal(old.IndexedAt) {
		t.Errorf("entry of the timed-out repo = %+v, want it kept as %+v", got, old)
	}
	if _, ok := state.GetRepo(fastDir); !ok {
		t.Error("the repo beside it was not indexed")
	}
	gittest.WantShardsKept(t, before)
	if n := calls.Calls(slowDir); n != 1 {
		t.Errorf("git ran %d times in the timed-out repo, want 1", n)
	}
	gittest.WantWarnedOnce(t, errOut.String(), "org/slow", "300ms")

	indexStatusFlag = true
	t.Cleanup(func() { indexStatusFlag = false })
	out.Reset()
	if err := runIndexWith(indexTestCmd(&out, &errOut), progstatus.NewWriter(&reports, "csl")); err != nil {
		t.Fatalf("csl index --status: %v", err)
	}
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, "org/slow ") && !strings.Contains(line, "timed-out") {
			t.Errorf("status row %q, want the timed-out repo called timed-out", line)
		}
	}
	if !strings.Contains(out.String(), "git did not answer within 300ms") {
		t.Errorf("status = %q, want it to say git did not answer within the bound", out.String())
	}
}
