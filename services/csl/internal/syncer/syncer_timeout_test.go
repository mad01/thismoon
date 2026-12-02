package syncer

import (
	"bytes"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/search/gittest"
)

// TestIndexChanged_TimedOutRepoIsLeftAsItWas: a repo whose git runs past
// the bound while the sync fingerprints it is neither built nor recorded,
// though the pull updated it and it is queued: its entry and its shards stay
// as they were, git is asked about it once, and the run names it and the
// bound in one warning line. The repo beside it is indexed as usual.
func TestIndexChanged_TimedOutRepoIsLeftAsItWas(t *testing.T) {
	slowDir := setupSyncRepo(t, "slow", "main", false)
	fastDir := setupSyncRepo(t, "fast", "main", false)
	slow := finder.Repo{Name: "org/slow", Path: slowDir}
	fast := finder.Repo{Name: "org/fast", Path: fastDir}
	indexDir := t.TempDir()
	if err := search.IndexRepo(indexDir, slow, nil); err != nil {
		t.Fatal(err)
	}
	old := search.RepoState{
		Fingerprint: "indexed-before-git-hung",
		IndexedAt:   time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC),
	}
	seedState(t, indexDir, map[string]search.RepoState{slowDir: old})
	before := gittest.ShardTimes(t, indexDir)
	calls := gittest.HangIn(t, slowDir)
	t.Cleanup(search.SetGitTimeout(300 * time.Millisecond))

	var errw bytes.Buffer
	indexed, timedOut, err := indexChanged(indexInput{
		indexDir:    indexDir,
		results:     []PullResult{{Repo: slow, Status: "updated"}, {Repo: fast, Status: "ok"}},
		queued:      []finder.Repo{slow},
		concurrency: 2,
		errw:        &errw,
	})
	if err != nil {
		t.Fatalf("indexChanged: %v", err)
	}

	if paths := indexedPaths(indexed); len(paths) != 1 || paths[0] != fastDir {
		t.Errorf("indexed = %v, want only %s", paths, fastDir)
	}
	if paths := indexedPaths(timedOut); len(paths) != 1 || paths[0] != slowDir {
		t.Errorf("timed out = %v, want only %s", paths, slowDir)
	}
	if got := storedRepo(t, indexDir, slowDir); got.Fingerprint != old.Fingerprint ||
		!got.IndexedAt.Equal(old.IndexedAt) {
		t.Errorf("entry of the timed-out repo = %+v, want it kept as %+v", got, old)
	}
	storedRepo(t, indexDir, fastDir)
	gittest.WantShardsKept(t, before)
	if n := calls.Calls(slowDir); n != 1 {
		t.Errorf("git ran %d times in the timed-out repo, want 1", n)
	}
	gittest.WantWarnedOnce(t, errw.String(), "org/slow", "300ms")
}
