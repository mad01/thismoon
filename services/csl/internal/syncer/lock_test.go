package syncer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The environment TestSyncLockHelperProcess reads: what to do, and in which
// index dir.
const (
	lockHelperMode = "CSL_TEST_SYNC_LOCK_MODE"
	lockHelperDir  = "CSL_TEST_SYNC_LOCK_DIR"
)

// What the helper process does.
const (
	helperHold    = "hold"    // take the lock, say "held", hold it until stdin closes
	helperOlder   = "older"   // the same, taking the lock as a csl before the flock lock (oldLock)
	helperIdle    = "idle"    // take no lock, say "held", run until stdin closes
	helperContend = "contend" // take and release the lock contendRounds times
	helperExit    = "exit"    // exit at once
)

// contendRounds is how often each contender takes the lock.
const contendRounds = 40

// TestSyncLockHelperProcess is not a test of its own: the cross-process
// tests run the test binary again with only it selected, as a second csl
// process.
func TestSyncLockHelperProcess(t *testing.T) {
	dir := os.Getenv(lockHelperDir)
	switch os.Getenv(lockHelperMode) {
	case "":
		t.Skip("run by the cross-process lock tests")
	case helperHold:
		holdUntilStdinCloses(t, Lock, dir)
	case helperOlder:
		holdUntilStdinCloses(t, oldLock, dir)
	case helperIdle:
		holdUntilStdinCloses(t, func(string) (func(), error) { return func() {}, nil }, dir)
	case helperContend:
		contend(t, dir)
	case helperExit:
	}
}

// holdUntilStdinCloses takes the lock in dir with lock, says "held" on
// stdout, and holds it until stdin closes.
func holdUntilStdinCloses(t *testing.T, lock func(string) (func(), error), dir string) {
	unlock, err := lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	fmt.Println("held")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// contend takes the lock in dir contendRounds times and enters a section
// that fails on a second holder each time. It tries again at once while the
// lock is held, rather than at LockWait's pace, so contenders meet in every
// gap a take or a release leaves.
func contend(t testing.TB, dir string) {
	deadline := time.Now().Add(time.Minute)
	for range contendRounds {
		unlock, err := Lock(dir)
		for errors.Is(err, ErrLocked) && time.Now().Before(deadline) {
			unlock, err = Lock(dir)
		}
		if err != nil {
			t.Fatal(err)
		}
		enterAlone(t, dir)
		unlock()
	}
}

// enterAlone is a section that sees a second holder, in any process: it
// creates a marker with O_EXCL, which fails while another holder is in the
// section, stays a moment and removes it.
func enterAlone(t testing.TB, dir string) {
	path := filepath.Join(dir, "inside")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("two holders at once: %v", err)
	}
	_ = f.Close()
	time.Sleep(200 * time.Microsecond)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// helperCmd is the helper process in mode on dir, not started.
func helperCmd(mode, dir string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestSyncLockHelperProcess$")
	cmd.Env = append(os.Environ(), lockHelperMode+"="+mode, lockHelperDir+"="+dir)
	return cmd
}

// heldHelper is a helper process that holds the lock until its stdin
// closes or it is killed.
type heldHelper struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
}

// holdHelper starts the helper in mode on dir and waits until it holds the
// lock. The test's cleanup kills it if it still runs.
func holdHelper(t *testing.T, mode, dir string) heldHelper {
	t.Helper()
	cmd := helperCmd(mode, dir)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := heldHelper{cmd: cmd, stdin: stdin}
	t.Cleanup(h.kill)
	held := make(chan bool, 1)
	go func() {
		found := false
		sc := bufio.NewScanner(stdout)
		for !found && sc.Scan() {
			found = sc.Text() == "held"
		}
		held <- found
		_, _ = io.Copy(io.Discard, stdout)
	}()
	select {
	case ok := <-held:
		if !ok {
			t.Fatal("the helper process exited without taking the lock")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the helper process never took the lock")
	}
	return h
}

func (h heldHelper) pid() int { return h.cmd.Process.Pid }

// release closes the helper's stdin, so it lets go of the lock and exits,
// and waits for it.
func (h heldHelper) release() error {
	_ = h.stdin.Close()
	return h.cmd.Wait()
}

// kill ends the helper with SIGKILL, with no chance to let go of the lock,
// and waits for it. Once the helper has exited it does nothing.
func (h heldHelper) kill() {
	if h.cmd.ProcessState != nil {
		return
	}
	_ = h.cmd.Process.Kill()
	_ = h.cmd.Wait()
}

// mustLock takes the lock in dir without waiting, or fails the test.
func mustLock(t *testing.T, dir string) func() {
	t.Helper()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	return unlock
}

// wantHeldBy checks that err is a held lock naming pid as its holder.
func wantHeldBy(t *testing.T, err error, pid int) {
	t.Helper()
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
	if want := "held by PID " + strconv.Itoa(pid); !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to say %q", err, want)
	}
}

// countFlocks counts this process's flock calls for the rest of the test.
// One call is one try: a taker that must not wait makes exactly one, and a
// waiting one makes another each lockPoll.
func countFlocks(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	prev := flock
	flock = func(fd, how int) error {
		n.Add(1)
		return prev(fd, how)
	}
	t.Cleanup(func() { flock = prev })
	return &n
}

// wantOneTry checks that tries, counted by countFlocks, is one: the taker
// tried once and did not wait.
func wantOneTry(t *testing.T, tries *atomic.Int32) {
	t.Helper()
	if n := tries.Load(); n != 1 {
		t.Errorf("the taker tried %d times, want once and no wait", n)
	}
}

// legacyPID is the PID in the older csl's lock file in dir, or 0.
func legacyPID(t *testing.T, dir string) int {
	t.Helper()
	pid, _ := readLegacyPID(filepath.Join(dir, syncLockFile))
	return pid
}

// TestLock_OneHolderAmongGoroutines: callers in one process that take the
// lock at the same moment never hold it together, round after round, and
// in each round one of them gets it.
func TestLock_OneHolderAmongGoroutines(t *testing.T) {
	most, empty, _ := holdersAtOnce(t, Lock, t.TempDir(), 50, false)
	if most != 1 {
		t.Errorf("%d holders at once, want 1", most)
	}
	if empty > 0 {
		t.Errorf("in %d of 50 rounds no caller got the lock", empty)
	}
}

// TestHoldersAtOnce_SeesTheOldLockRace: the harness above can see two
// holders. Against the lock csl took before the flock lock it does, within
// oldLockRounds rounds: a goroutine that finds the file in the gap between
// its creation and the PID written into it removes it as stale and creates
// its own.
func TestHoldersAtOnce_SeesTheOldLockRace(t *testing.T) {
	most, _, ran := holdersAtOnce(t, oldLockOrBusy, t.TempDir(), oldLockRounds, true)
	t.Logf("two holders of the old lock after %d round(s)", ran)
	if most < 2 {
		t.Errorf("the harness saw at most %d holder(s) of the old lock in %d rounds, want 2",
			most, oldLockRounds)
	}
}

// oldLockRounds bounds the rounds TestHoldersAtOnce_SeesTheOldLockRace runs
// before it gives up on seeing two holders.
const oldLockRounds = 1000

// holdersAtOnce runs rounds rounds in which 16 goroutines take a lock in
// dir with take at the same moment, each holding it a moment. It returns the
// most holders it saw at once, the rounds in which none got it, and the
// rounds it ran; with stopAtTwo it stops at the first round with two. An
// error other than ErrLocked fails the test.
func holdersAtOnce(
	t *testing.T,
	take func(string) (func(), error),
	dir string,
	rounds int,
	stopAtTwo bool,
) (most int32, empty, ran int) {
	t.Helper()
	var inside, highest atomic.Int32
	for ran < rounds {
		ran++
		start := make(chan struct{})
		var got atomic.Int32
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				<-start
				unlock, err := take(dir)
				if errors.Is(err, ErrLocked) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				defer unlock()
				got.Add(1)
				raise(&highest, inside.Add(1))
				time.Sleep(100 * time.Microsecond)
				inside.Add(-1)
			})
		}
		close(start)
		wg.Wait()
		if got.Load() == 0 {
			empty++
		}
		if stopAtTwo && highest.Load() > 1 {
			break
		}
	}
	return highest.Load(), empty, ran
}

// raise sets v to n when n is higher.
func raise(v *atomic.Int32, n int32) {
	for {
		h := v.Load()
		if n <= h || v.CompareAndSwap(h, n) {
			return
		}
	}
}

// oldLockOrBusy is oldLock, with the error it gives when another goroutine
// created the file again between its stale removal and its own create read
// as the lock being held.
func oldLockOrBusy(dir string) (func(), error) {
	unlock, err := oldLock(dir)
	if errors.Is(err, fs.ErrExist) {
		return nil, ErrLocked
	}
	return unlock, err
}

// TestLockWait_WaitersTakeTurns: callers that wait for the lock all get it,
// one after another, never two at once.
func TestLockWait_WaitersTakeTurns(t *testing.T) {
	dir := t.TempDir()
	var inside, got atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			unlock, err := LockWait(context.Background(), dir, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			defer unlock()
			got.Add(1)
			if n := inside.Add(1); n != 1 {
				t.Errorf("%d holders at once", n)
			}
			time.Sleep(time.Millisecond)
			inside.Add(-1)
		})
	}
	wg.Wait()
	if n := got.Load(); n != 16 {
		t.Errorf("%d of 16 waiting callers got the lock", n)
	}
}

// TestLock_AcrossProcesses: while another process holds the lock, Lock
// fails at once naming that process's PID, and once it lets go the lock is
// free.
func TestLock_AcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	h := holdHelper(t, helperHold, dir)

	tries := countFlocks(t)
	_, err := Lock(dir)
	wantHeldBy(t, err, h.pid())
	wantOneTry(t, tries)
	if !Locked(dir) {
		t.Error("Locked = false while another process holds the lock")
	}
	if err := h.release(); err != nil {
		t.Fatalf("helper: %v", err)
	}
	mustLock(t, dir)()
}

// TestLock_ProcessesNeverOverlap: two processes and this one take and
// release the lock in a loop, waiting for each other, and no two are ever
// inside at once.
func TestLock_ProcessesNeverOverlap(t *testing.T) {
	dir := t.TempDir()
	var outs [2]bytes.Buffer
	var cmds [2]*exec.Cmd
	for i := range cmds {
		cmds[i] = helperCmd(helperContend, dir)
		cmds[i].Stdout, cmds[i].Stderr = &outs[i], &outs[i]
		if err := cmds[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	contend(t, dir)
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Errorf("contender %d: %v\n%s", i, err, &outs[i])
		}
	}
}

// TestLock_KilledHolderFreesIt: a holder killed with SIGKILL, with no chance
// to let go, leaves the lock free for the next taker at once, and the PID
// it left in the older csl's lock file is replaced.
func TestLock_KilledHolderFreesIt(t *testing.T) {
	dir := t.TempDir()
	h := holdHelper(t, helperHold, dir)
	h.kill()

	tries := countFlocks(t)
	unlock := mustLock(t, dir)
	defer unlock()
	wantOneTry(t, tries)
	if pid := legacyPID(t, dir); pid != os.Getpid() {
		t.Errorf("the older csl's lock file names PID %d, want this process", pid)
	}
}

// TestLock_ReleaseFreesOnlyItsOwnHold: a second release after another
// caller took the lock, and an older csl's release, which removes its lock
// file, free nothing that caller holds.
func TestLock_ReleaseFreesOnlyItsOwnHold(t *testing.T) {
	dir := t.TempDir()
	first := mustLock(t, dir)
	first()
	second := mustLock(t, dir)

	first()
	if _, err := Lock(dir); !errors.Is(err, ErrLocked) {
		t.Errorf("Lock after the first holder released twice = %v, want ErrLocked", err)
	}
	if err := os.Remove(filepath.Join(dir, syncLockFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); !errors.Is(err, ErrLocked) {
		t.Errorf("Lock after an older csl's release = %v, want ErrLocked", err)
	}
	second()
	mustLock(t, dir)()
}

// TestLock_LeftoverOlderLockFile: a lock file a csl from before the flock
// lock left behind, holding a dead PID, nothing, garbage, the PID of a live
// process that is not csl, this process's own PID, or the PID of a csl that
// exited and was not reaped, does not keep the lock: Lock takes it at once,
// writes its own PID there and removes the file on release.
func TestLock_LeftoverOlderLockFile(t *testing.T) {
	tests := []struct {
		name    string
		content func(t *testing.T) string
	}{
		{"dead PID", func(*testing.T) string { return "99999999\n" }},
		{"no PID", func(*testing.T) string { return "" }},
		{"garbage", func(*testing.T) string { return "not-a-pid\n" }},
		{"live process that is not csl", livePIDNotCSL},
		{"this process", func(*testing.T) string { return strconv.Itoa(os.Getpid()) + "\n" }},
		{"csl that exited and was not reaped", unreapedCSLPID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			legacy := filepath.Join(dir, syncLockFile)
			if err := os.WriteFile(legacy, []byte(tt.content(t)), 0o600); err != nil {
				t.Fatal(err)
			}
			tries := countFlocks(t)
			unlock := mustLock(t, dir)
			wantOneTry(t, tries)
			if pid := legacyPID(t, dir); pid != os.Getpid() {
				t.Errorf(
					"the older csl's lock file names PID %d while held, want this process",
					pid,
				)
			}
			unlock()
			if _, err := os.Stat(legacy); !os.IsNotExist(err) {
				t.Errorf("the older csl's lock file outlived the release (stat err %v)", err)
			}
		})
	}
}

// livePIDNotCSL starts a process that is not csl for the rest of the test
// and returns its PID.
func livePIDNotCSL(t *testing.T) string {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return strconv.Itoa(cmd.Process.Pid) + "\n"
}

// unreapedCSLPID starts a helper process, which runs this test binary and so
// counts as csl, lets it exit without reaping it, and returns its PID.
func unreapedCSLPID(t *testing.T) string {
	cmd := helperCmd(helperExit, t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	pid := cmd.Process.Pid
	deadline := time.Now().Add(30 * time.Second)
	for {
		info, ok := lookupProcess(pid)
		if !ok {
			t.Skip("this system says nothing of a process's state")
		}
		if info.zombie {
			return strconv.Itoa(pid) + "\n"
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper process never exited")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestLock_OlderCSLHolds: while a csl from before the flock lock holds the
// lock, Lock steps aside naming its lock file and PID, and a waiting
// LockWait gets the lock once that csl lets go.
func TestLock_OlderCSLHolds(t *testing.T) {
	dir := t.TempDir()
	older := holdHelper(t, helperOlder, dir)

	_, err := Lock(dir)
	wantOlderFileNames(t, err, dir, older.pid())
	if !Locked(dir) {
		t.Error("Locked = false while an older csl holds the lock")
	}

	released := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { released <- older.release() })
	unlock, err := LockWait(context.Background(), dir, time.Minute)
	if err != nil {
		t.Fatalf("LockWait while the older csl let go: %v", err)
	}
	unlock()
	if err := <-released; err != nil {
		t.Errorf("older csl: %v", err)
	}
}

// wantOlderFileNames checks that err is a held lock that names the older
// lock file in dir and pid, says what to do, and claims nothing of what the
// process is: a csl that holds the flock cannot tell an older csl indexing
// from a leftover file.
func wantOlderFileNames(t *testing.T, err error, dir string, pid int) {
	t.Helper()
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
	want := fmt.Sprintf(
		"the older lock file %s names csl process PID %d; if that process is not indexing, remove the file",
		filepath.Join(dir, syncLockFile), pid)
	if !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to say %q", err, want)
	}
	if strings.Contains(err.Error(), "before the flock lock") {
		t.Errorf("err = %q, want it to claim nothing of what the process is", err)
	}
}

// TestLock_OlderLockFileNamesALiveCSL: an older lock file left behind that
// names a live csl, one started before the file was last written, keeps the
// lock; the error names the file and the PID and says to remove the file if
// that process is not indexing. Removing it frees the lock.
func TestLock_OlderLockFileNamesALiveCSL(t *testing.T) {
	dir := t.TempDir()
	live := holdHelper(t, helperIdle, dir)
	legacy := filepath.Join(dir, syncLockFile)
	if err := os.WriteFile(legacy, []byte(strconv.Itoa(live.pid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := Lock(dir)
	wantOlderFileNames(t, err, dir, live.pid())
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	mustLock(t, dir)()
}

// TestLock_OlderLockFileOlderThanTheCSLItNames: an older lock file last
// written before the csl it names started was not written by that csl: the
// PID went to it after the writer died. Where the kernel tells when a
// process started, Lock takes the lock over at once, and the file names this
// process while it holds the lock.
func TestLock_OlderLockFileOlderThanTheCSLItNames(t *testing.T) {
	dir := t.TempDir()
	later := holdHelper(t, helperIdle, dir)
	if info, ok := lookupProcess(later.pid()); !ok || info.started.IsZero() {
		t.Skip("this system does not tell when a process started")
	}
	legacy := filepath.Join(dir, syncLockFile)
	if err := os.WriteFile(legacy, []byte(strconv.Itoa(later.pid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	written := time.Now().Add(-time.Hour)
	if err := os.Chtimes(legacy, written, written); err != nil {
		t.Fatal(err)
	}

	tries := countFlocks(t)
	unlock := mustLock(t, dir)
	defer unlock()
	wantOneTry(t, tries)
	if pid := legacyPID(t, dir); pid != os.Getpid() {
		t.Errorf("the older lock file names PID %d while held, want this process", pid)
	}
}

// TestOlderCSL_StepsAsideForLock: a csl from before the flock lock, which
// knows only its lock file, finds a holder there and steps aside; once the
// hold ends, by release or by a kill, it takes the lock.
func TestOlderCSL_StepsAsideForLock(t *testing.T) {
	dir := t.TempDir()
	unlock := mustLock(t, dir)
	_, err := oldLock(dir)
	wantHeldBy(t, err, os.Getpid())
	unlock()
	oldUnlock, err := oldLock(dir)
	if err != nil {
		t.Fatalf("older csl after the release: %v", err)
	}
	oldUnlock()

	h := holdHelper(t, helperHold, dir)
	_, err = oldLock(dir)
	wantHeldBy(t, err, h.pid())
	h.kill()
	oldUnlock, err = oldLock(dir)
	if err != nil {
		t.Fatalf("older csl after the holder was killed: %v", err)
	}
	oldUnlock()
}

// TestLockWait: a command a person types waits out a short hold and fails
// after its wait on a long one, naming the holder; a taker that may not
// wait fails at once; a cancelled wait stops early.
func TestLockWait(t *testing.T) {
	t.Run("a short hold is waited out", func(t *testing.T) {
		dir := t.TempDir()
		time.AfterFunc(100*time.Millisecond, mustLock(t, dir))
		unlock, err := LockWait(context.Background(), dir, CommandWait)
		if err != nil {
			t.Fatalf("LockWait over a 100ms hold: %v", err)
		}
		unlock()
	})

	t.Run("a long hold fails after the wait, naming the holder", func(t *testing.T) {
		dir := t.TempDir()
		defer mustLock(t, dir)()
		const wait = 300 * time.Millisecond
		start := time.Now()
		_, err := LockWait(context.Background(), dir, wait)
		elapsed := time.Since(start)
		wantHeldBy(t, err, os.Getpid())
		if !strings.Contains(err.Error(), "after waiting "+wait.String()) {
			t.Errorf("err = %q, want it to say how long it waited", err)
		}
		if elapsed < wait || elapsed > wait+CommandWait {
			t.Errorf("LockWait failed after %s, want about %s", elapsed, wait)
		}
	})

	t.Run("a taker that may not wait fails at once", func(t *testing.T) {
		dir := t.TempDir()
		defer mustLock(t, dir)()
		tries := countFlocks(t)
		_, err := Lock(dir)
		wantHeldBy(t, err, os.Getpid())
		wantOneTry(t, tries)
	})

	t.Run("a cancelled wait stops early", func(t *testing.T) {
		dir := t.TempDir()
		defer mustLock(t, dir)()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		_, err := LockWait(ctx, dir, time.Minute)
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrLocked) {
			t.Errorf("err = %v, want the held lock and the cancel", err)
		}
	})
}

// TestLock_FilesystemWithoutFileLocks: where the filesystem refuses file
// locks, Lock fails at once saying so and naming the file, and takes no
// lock of another kind in its place.
func TestLock_FilesystemWithoutFileLocks(t *testing.T) {
	prev := flock
	var tries atomic.Int32
	flock = func(int, int) error {
		tries.Add(1)
		return syscall.ENOTSUP
	}
	t.Cleanup(func() { flock = prev })
	dir := t.TempDir()

	_, err := LockWait(context.Background(), dir, CommandWait)
	if !errors.Is(err, ErrNoFileLocks) || errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want ErrNoFileLocks", err)
	}
	wantOneTry(t, &tries)
	for _, want := range []string{filepath.Join(dir, flockFile), "local disk"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to name %q", err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, syncLockFile)); !os.IsNotExist(err) {
		t.Errorf("an older csl's lock file was taken without the flock (stat err %v)", err)
	}
}

// TestLocked: Locked reports a hold while it lasts and none before or after
// it, and its look leaves the lock free.
func TestLocked(t *testing.T) {
	dir := t.TempDir()
	if Locked(dir) {
		t.Error("Locked before any lock = true")
	}
	unlock := mustLock(t, dir)
	if !Locked(dir) {
		t.Error("Locked while held = false")
	}
	unlock()
	if Locked(dir) {
		t.Error("Locked after the release = true")
	}
	mustLock(t, dir)()
}

// oldLock is Lock as csl took it before the flock lock, kept as it was so
// the tests can run an older csl beside this one.
func oldLock(indexDir string) (unlock func(), err error) {
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(indexDir, syncLockFile)
	f, err := oldCreateLockFile(lockPath)
	if os.IsExist(err) {
		if pid, live := oldLiveHolder(lockPath); live {
			return nil, fmt.Errorf("%w: held by PID %d (see %s)", ErrLocked, pid, lockPath)
		}
		if f, err = oldCreateLockFile(lockPath); err != nil {
			return nil, fmt.Errorf("acquire sync lock after stale removal: %w", err)
		}
	} else if err != nil {
		return nil, err
	}
	fmt.Fprintf(f, "%d\n", os.Getpid())
	_ = f.Close()
	return func() { _ = os.Remove(lockPath) }, nil
}

func oldCreateLockFile(lockPath string) (*os.File, error) {
	return os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

func oldLiveHolder(lockPath string) (pid int, live bool) {
	data, err := os.ReadFile(lockPath)
	if os.IsNotExist(err) {
		return 0, false
	}
	if err != nil {
		return 0, true
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
	if err == nil && processAlive(pid) {
		return pid, true
	}
	_ = os.Remove(lockPath)
	return 0, false
}
