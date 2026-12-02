package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/services/csl/internal/queue"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// indexTestCmd is a bare command whose stdout and stderr land in buffers.
func indexTestCmd(out, errOut *bytes.Buffer) *cobra.Command {
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	cmd.SetErr(errOut)
	return cmd
}

// reportStates lists the state and progress keys of every Program Status
// Protocol report in raw, in order, so a test pins the sequence without the
// app and msg keys. It assumes the reporter was given an app.
func reportStates(raw string) []string {
	var states []string
	for _, report := range strings.Split(raw, "\x1b]7501;")[1:] {
		keys, _, _ := strings.Cut(report, ":app=")
		states = append(states, keys)
	}
	return states
}

// countShards counts the .zoekt shard files in indexDir; a missing directory
// counts as zero.
func countShards(t *testing.T, indexDir string) int {
	t.Helper()
	entries, err := os.ReadDir(indexDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read index dir: %v", err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".zoekt") {
			n++
		}
	}
	return n
}

// holdLock takes the sync lock on indexDir for the test's duration, standing
// in for the csl sync or web refresher that owns the index right now. It
// shortens the commands' wait for the lock, so a refused command fails fast.
func holdLock(t *testing.T, indexDir string) {
	t.Helper()
	unlock, err := syncer.Lock(indexDir)
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	t.Cleanup(unlock)
	shortLockWait(t)
}

// shortLockWait makes the commands' wait for the lock short for the rest of
// the test.
func shortLockWait(t *testing.T) {
	prev := lockWait
	lockWait = 50 * time.Millisecond
	t.Cleanup(func() { lockWait = prev })
}

// wantLockedError checks that err is the error the index commands share
// with csl sync once their wait for the lock ends: it matches ErrLocked,
// names the holder's PID, and says what to do next.
func wantLockedError(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, syncer.ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
	wants := []string{"PID " + strconv.Itoa(os.Getpid()), "wait for it to finish", "csl doctor"}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to mention %q", err, want)
		}
	}
}

// wantNothingWritten checks that a locked run left no shard and no
// state.json behind.
func wantNothingWritten(t *testing.T, indexDir string) {
	t.Helper()
	if got := countShards(t, indexDir); got != 0 {
		t.Errorf("shard count = %d, want 0 while locked", got)
	}
	if _, err := os.Stat(filepath.Join(indexDir, "state.json")); !os.IsNotExist(err) {
		t.Errorf("state.json stat err = %v, want not exist while locked", err)
	}
}

// wantIndexed checks the outcome of a successful index write: at least one
// shard, a state.json entry for repoPath, and a released lock.
func wantIndexed(t *testing.T, indexDir, repoPath string) {
	t.Helper()
	if countShards(t, indexDir) == 0 {
		t.Error("shard count = 0, want at least one shard after the build")
	}
	state, err := search.LoadState(indexDir)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if _, ok := state.GetRepo(repoPath); !ok {
		t.Errorf("state.json has no entry for %s", repoPath)
	}
	if syncer.Locked(indexDir) {
		t.Error("lock still held after the build, want it released")
	}
}

func TestIndexStaleHoldsLock(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write repo file: %v", err)
	}
	repos := []finder.Repo{{Name: "test/repo", Path: repoDir}}
	staleness := &search.StalenessResult{
		Current: map[string]search.RepoState{repoDir: {Fingerprint: "fp-1", Branch: "main"}},
	}

	t.Run("fails without writing while another process holds the lock", func(t *testing.T) {
		indexDir := t.TempDir()
		holdLock(t, indexDir)

		var out, errOut bytes.Buffer
		err := indexStale(indexTestCmd(&out, &errOut), indexDir, repos, nil, staleness, nil)
		wantLockedError(t, err)
		wantNothingWritten(t, indexDir)
	})

	t.Run("writes shards and state and releases the lock when free", func(t *testing.T) {
		indexDir := t.TempDir()

		var out, errOut bytes.Buffer
		err := indexStale(indexTestCmd(&out, &errOut), indexDir, repos, nil, staleness, nil)
		if err != nil {
			t.Fatalf("indexStale: %v", err)
		}
		wantIndexed(t, indexDir, repoDir)
		state, _ := search.LoadState(indexDir)
		if rs, _ := state.GetRepo(repoDir); rs.Fingerprint != "fp-1" {
			t.Errorf("recorded fingerprint = %q, want the staleness check's fp-1", rs.Fingerprint)
		}
	})
}

func TestIndexSingleHoldsLock(t *testing.T) {
	repoDir := setupSyncE2ERepo(t, "single")
	setupTestConfig(t, "dirs:\n  - "+filepath.Dir(repoDir)+"\n")

	t.Run("fails without writing while another process holds the lock", func(t *testing.T) {
		indexDir := t.TempDir()
		holdLock(t, indexDir)

		var out, errOut bytes.Buffer
		err := runIndexSingle(indexTestCmd(&out, &errOut), indexDir, repoDir, nil)
		wantLockedError(t, err)
		wantNothingWritten(t, indexDir)
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want nothing while locked", out.String())
		}
	})

	t.Run("indexes and releases the lock when free", func(t *testing.T) {
		indexDir := t.TempDir()

		var out, errOut, reports bytes.Buffer
		status := progstatus.NewWriter(&reports, "csl")
		if err := runIndexSingle(indexTestCmd(&out, &errOut), indexDir, repoDir, status); err != nil {
			t.Fatalf("runIndexSingle: %v", err)
		}
		wantIndexed(t, indexDir, repoDir)
		if !strings.Contains(out.String(), "indexed org/single") {
			t.Errorf("stdout = %q, want the indexed line", out.String())
		}
		want := []string{"state=working", "state=working:progress=100", "state=done"}
		if got := reportStates(reports.String()); !slices.Equal(got, want) {
			t.Errorf("status reports = %v, want %v", got, want)
		}
	})
}

func TestIndexDrainHoldsLock(t *testing.T) {
	repoDir := setupSyncE2ERepo(t, "drain")
	setupTestConfig(t, "dirs:\n  - "+filepath.Dir(repoDir)+"\n")
	queuePath, err := queue.DefaultPath()
	if err != nil {
		t.Fatalf("queue path: %v", err)
	}

	t.Run(
		"fails and leaves the queue while another process holds the lock",
		func(t *testing.T) {
			indexDir := t.TempDir()
			holdLock(t, indexDir)
			if err := queue.Enqueue(queuePath, repoDir); err != nil {
				t.Fatalf("enqueue: %v", err)
			}

			var out, errOut bytes.Buffer
			err := runIndexDrain(indexTestCmd(&out, &errOut), indexDir, nil)
			wantLockedError(t, err)
			wantNothingWritten(t, indexDir)
			if _, err := os.Stat(queuePath); err != nil {
				t.Errorf("queue stat err = %v, want the queue left unclaimed while locked", err)
			}
		},
	)

	t.Run("drains the queue and releases the lock when free", func(t *testing.T) {
		indexDir := t.TempDir()
		if err := queue.Enqueue(queuePath, repoDir); err != nil {
			t.Fatalf("enqueue: %v", err)
		}

		var out, errOut bytes.Buffer
		if err := runIndexDrain(indexTestCmd(&out, &errOut), indexDir, nil); err != nil {
			t.Fatalf("runIndexDrain: %v", err)
		}
		wantIndexed(t, indexDir, repoDir)
		if _, err := os.Stat(queuePath); !os.IsNotExist(err) {
			t.Errorf("queue stat err = %v, want the queue consumed", err)
		}
		if !strings.Contains(out.String(), "indexed 1 repo(s)") {
			t.Errorf("stdout = %q, want the indexed line", out.String())
		}
	})
}

// TestIndexWaitsOutAShortHold: an index command waits for a writer that
// lets go of the lock within the command's wait, then writes.
func TestIndexWaitsOutAShortHold(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write repo file: %v", err)
	}
	repos := []finder.Repo{{Name: "test/repo", Path: repoDir}}
	staleness := &search.StalenessResult{
		Current: map[string]search.RepoState{repoDir: {Fingerprint: "fp-1", Branch: "main"}},
	}
	indexDir := t.TempDir()
	unlock, err := syncer.Lock(indexDir)
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	time.AfterFunc(100*time.Millisecond, unlock)

	var out, errOut bytes.Buffer
	if err := indexStale(indexTestCmd(&out, &errOut), indexDir, repos, nil, staleness, nil); err != nil {
		t.Fatalf("indexStale over a 100ms hold: %v", err)
	}
	wantIndexed(t, indexDir, repoDir)
}

// TestIndexCommandFailsWhenLocked drives the real `csl index` command so
// the lock is exercised through cobra, the flags, and the resolved index dir.
func TestIndexCommandFailsWhenLocked(t *testing.T) {
	repoDir := setupSyncE2ERepo(t, "e2e")
	setupTestConfig(t, "dirs:\n  - "+filepath.Dir(repoDir)+"\n")
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		t.Fatalf("index dir: %v", err)
	}
	holdLock(t, indexDir)

	_, err = runCLI(t, "index")
	wantLockedError(t, err)
	wantNothingWritten(t, indexDir)

	// The same failure through runIndexWith ends the terminal's status as an
	// error, with no working report first: the lock is refused before any
	// write starts.
	var out, errOut, reports bytes.Buffer
	err = runIndexWith(indexTestCmd(&out, &errOut), progstatus.NewWriter(&reports, "csl"))
	wantLockedError(t, err)
	want := []string{"state=error"}
	if got := reportStates(reports.String()); !slices.Equal(got, want) {
		t.Errorf("status reports = %v, want %v", got, want)
	}
}

// TestIndexCleanHoldsLock: csl index --clean deletes nothing while another
// writer holds the lock, and once it is free deletes the index but not the
// lock's own file, which a writer waiting for the lock may have open.
func TestIndexCleanHoldsLock(t *testing.T) {
	indexDir := t.TempDir()
	shard := filepath.Join(indexDir, "org%2Frepo_v16.00000.zoekt")
	for _, f := range []string{shard, filepath.Join(indexDir, "state.json")} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("fails and deletes nothing while another process holds the lock", func(t *testing.T) {
		unlock, err := syncer.Lock(indexDir)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		shortLockWait(t)
		var out, errOut bytes.Buffer
		wantLockedError(t, cleanIndex(indexTestCmd(&out, &errOut), indexDir))
		if _, err := os.Stat(shard); err != nil {
			t.Errorf("shard stat err = %v, want it kept while locked", err)
		}
	})

	t.Run("deletes the index and keeps the lock file when free", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := cleanIndex(indexTestCmd(&out, &errOut), indexDir); err != nil {
			t.Fatalf("cleanIndex: %v", err)
		}
		entries, err := os.ReadDir(indexDir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if len(names) != 1 || !syncer.IsLockFile(names[0]) {
			t.Errorf("index dir after clean holds %q, want only the lock file", names)
		}
		if syncer.Locked(indexDir) {
			t.Error("lock still held after the clean")
		}
	})
}
