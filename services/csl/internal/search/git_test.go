package search

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/firstlaunchtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search/gittest"
)

// TestGitOutput_HungGitIsKilledAtTheBound: a git that hangs is killed at the
// bound, and the call returns ErrGitTimeout even while a child of git holds
// the output pipe. git runs in csl's own process group, as before the bound
// came in, so a Ctrl-C in the terminal reaches it.
func TestGitOutput_HungGitIsKilledAtTheBound(t *testing.T) {
	dir := t.TempDir()
	pidLog := filepath.Join(dir, "pids")
	script := filepath.Join(dir, "git")
	body := "#!/bin/sh\n[ \"$1\" = warm ] && exit 0\n" +
		"echo $$ >> '" + pidLog + "'\n" +
		"sleep 60 &\necho $! >> '" + pidLog + "'\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	firstlaunchtest.Warm(t, script, []string{"warm"}, nil)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(SetGitTimeout(time.Second))
	prevDelay := gitWaitDelay
	gitWaitDelay = 100 * time.Millisecond
	t.Cleanup(func() { gitWaitDelay = prevDelay })
	t.Cleanup(func() { killAll(pidsIn(t, pidLog)) })

	done := make(chan error, 1)
	go func() {
		_, err := gitOutput(t.TempDir(), "status", "--porcelain")
		done <- err
	}()
	var git int
	for deadline := time.Now().Add(10 * time.Second); git == 0; {
		if pids := pidsIn(t, pidLog); len(pids) > 0 {
			git = pids[0]
		} else if time.Now().After(deadline) {
			t.Fatal("the stand-in git never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if pgid, err := syscall.Getpgid(git); err != nil {
		t.Errorf("process group of the running git: %v", err)
	} else if pgid != syscall.Getpgrp() {
		t.Errorf("git runs in process group %d, want csl's own %d, so a Ctrl-C reaches it", pgid, syscall.Getpgrp())
	}

	select {
	case err := <-done:
		if !errors.Is(err, ErrGitTimeout) {
			t.Errorf("gitOutput with a hung git = %v, want ErrGitTimeout", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("gitOutput still waits 30s after the bound")
	}
	if err := syscall.Kill(git, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the hung git (PID %d) still runs after the call returned: %v", git, err)
	}
}

// pidsIn reads the PIDs the stand-in git wrote to path.
func pidsIn(t *testing.T, path string) []int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var pids []int
	for field := range strings.FieldsSeq(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatalf("pid log %q: %v", field, err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// killAll ends the stand-in's processes the test left behind: the child the
// bound does not reach.
func killAll(pids []int) {
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// TestCheckStaleness_TimedOutRepoIsListedApart: a repo whose git runs past
// the bound is in TimedOut alone: not fresh, not stale, no fingerprint and
// no refusal, and git is asked about it once. The repo beside it is checked
// as usual.
func TestCheckStaleness_TimedOutRepoIsListedApart(t *testing.T) {
	gitAvailable(t)
	slow, fast := initGitRepo(t, t.TempDir()), initGitRepo(t, t.TempDir())
	fp, err := Fingerprint(fast)
	if err != nil {
		t.Fatal(err)
	}
	state := EmptyState()
	state.SetRepo(fast, fp)
	state.SetRepo(slow, RepoState{Fingerprint: "old"})
	calls := gittest.HangIn(t, slow)
	t.Cleanup(SetGitTimeout(300 * time.Millisecond))
	InvalidateFingerprint(slow)
	InvalidateFingerprint(fast)

	repos := []finder.Repo{{Name: "org/slow", Path: slow}, {Name: "org/fast", Path: fast}}
	res, err := CheckStaleness(repos, state)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.TimedOut) != 1 || res.TimedOut[0].Path != slow {
		t.Errorf("TimedOut = %v, want only org/slow", res.TimedOut)
	}
	if len(res.Stale) != 0 || len(res.Fresh) != 1 || res.Fresh[0].Path != fast {
		t.Errorf("Stale = %v, Fresh = %v; want none stale and org/fast fresh", res.Stale, res.Fresh)
	}
	if _, ok := res.Current[slow]; ok {
		t.Error("Current holds a fingerprint of the timed-out repo")
	}
	if len(res.Refused) != 0 {
		t.Errorf("Refused = %v, want none: a timeout refuses nothing", res.Refused)
	}
	if n := calls.Calls(slow); n != 1 {
		t.Errorf("git ran %d times in the timed-out repo, want 1", n)
	}
	if got := res.WithoutTimedOut(repos); len(got) != 1 || got[0].Path != fast {
		t.Errorf("WithoutTimedOut = %v, want only org/fast", got)
	}
}
