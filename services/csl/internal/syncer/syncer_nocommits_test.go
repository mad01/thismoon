package syncer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/indexbuild/indexbuildtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// TestIndexChanged_RecordsARepoAtItsFirstCommit: a sync leaves a repo with
// no commits unrecorded, since git cannot fingerprint it, and the first sync
// after its first commit indexes and records it, with nothing done to it in
// between.
func TestIndexChanged_RecordsARepoAtItsFirstCommit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "empty")
	worktreetest.Write(t, dir, "README.md", "# empty\n")
	worktreetest.Git(t, dir, "init", "-q", "-b", "main")
	repo := finder.Repo{Name: "org/empty", Path: dir}
	indexDir := t.TempDir()
	sync := func() []finder.Repo {
		t.Helper()
		search.InvalidateFingerprint(dir)
		res := pullRepo(context.Background(), repo, false)
		return runIndexChanged(t, indexDir, []PullResult{res}, nil)
	}

	sync()
	state, err := search.LoadState(indexDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.GetRepo(dir); ok {
		t.Fatal("a sync recorded a repo with no commits")
	}

	worktreetest.Git(t, dir, "add", "README.md")
	worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
	if paths := indexedPaths(sync()); len(paths) != 1 || paths[0] != dir {
		t.Fatalf("sync after the first commit indexed %v, want %s", paths, dir)
	}
	if stored, want := storedRepo(t, indexDir, dir), currentFingerprint(t, dir); stored.Fingerprint != want.Fingerprint {
		t.Errorf("stored fingerprint = %q, want current %q", stored.Fingerprint, want.Fingerprint)
	}
}

// TestIndexChanged_RemembersWhatGitRefusesUntilItReads: a sync remembers a
// repo with no entry that git refuses to fingerprint, with git's reason, so
// a search leaves it alone. The first sync after git reads it, with none of
// its HEAD files moved, records it and drops the refusal.
func TestIndexChanged_RemembersWhatGitRefusesUntilItReads(t *testing.T) {
	root := t.TempDir()
	donor := filepath.Join(root, "donor")
	worktreetest.Write(t, donor, "README.md", "# donor\n")
	worktreetest.Git(t, donor, "init", "-q", "-b", "main")
	worktreetest.Git(t, donor, "add", "README.md")
	worktreetest.Git(t, donor, "commit", "-q", "-m", "initial")
	dir := filepath.Join(root, "unread")
	worktreetest.Write(t, dir, "README.md", "# unread\n")
	fix := indexbuildtest.Unreadable(t, dir, donor)
	repo := finder.Repo{Name: "org/unread", Path: dir}
	indexDir := t.TempDir()
	sync := func() []finder.Repo {
		t.Helper()
		search.InvalidateFingerprint(dir)
		res := pullRepo(context.Background(), repo, false)
		return runIndexChanged(t, indexDir, []PullResult{res}, nil)
	}
	load := func() *search.IndexState {
		t.Helper()
		state, err := search.LoadState(indexDir)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	sync()
	if _, ok := load().GetRepo(dir); ok {
		t.Fatal("a sync recorded a repo git refuses")
	}
	if r, ok := load().Refusal(dir); !ok || r.Reason != "fatal: bad object HEAD" {
		t.Fatalf("refusal = %+v, %v; want one with git's reason", r, ok)
	}

	fix()
	if paths := indexedPaths(sync()); len(paths) != 1 || paths[0] != dir {
		t.Fatalf("sync after git reads it indexed %v, want %s", paths, dir)
	}
	if r, ok := load().Refusal(dir); ok {
		t.Errorf("refusal %+v kept after the sync recorded the repo", r)
	}
	if stored, want := storedRepo(t, indexDir, dir), currentFingerprint(t, dir); stored.Fingerprint != want.Fingerprint {
		t.Errorf("stored fingerprint = %q, want current %q", stored.Fingerprint, want.Fingerprint)
	}
}
