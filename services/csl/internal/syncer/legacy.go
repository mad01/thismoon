package syncer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// legacyWriteGrace is how long a lock file of an older csl with no PID in
// it gets to show one before it counts as stale. That csl creates the file
// empty and writes its PID right after; its own check removed a file read
// in between at once, which let two writers hold the lock.
const legacyWriteGrace = 10 * time.Millisecond

// commMax is the shortest cut a kernel makes to a process name: Linux keeps
// 15 bytes of it, macOS 16.
const commMax = 15

// startSlack is how far past a lock file's mtime a process must have
// started for legacyHolder to conclude it did not write the file. It covers
// a filesystem that keeps mtimes to the second, or to two seconds as FAT
// does, so a csl that wrote the file in the second it started still counts.
const startSlack = 2 * time.Second

// processInfo is what the kernel says of a process: its name, cut to the
// kernel's length, whether it exited and waits to be reaped, and when it
// started, zero where the kernel does not say so in wall-clock time.
type processInfo struct {
	name    string
	zombie  bool
	started time.Time
}

// takeLegacy takes an older csl's lock file at path, for the flock holder,
// the way that csl takes it: it creates the file with O_EXCL and writes this
// process's PID. A file already there that legacyHolder finds live is that
// csl's hold, returned with taken false; a stale one is removed and the
// create tried again.
func takeLegacy(path string) (held holder, taken bool, err error) {
	for range lockAttempts {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			return holder{}, true, writeLegacy(f, path)
		}
		if !errors.Is(err, fs.ErrExist) {
			return holder{}, false, fmt.Errorf("create %s: %w", path, err)
		}
		if pid, live := legacyHolder(path); live {
			return holder{pid: pid, path: path, legacy: true}, false, nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return holder{}, false, fmt.Errorf("remove stale %s: %w", path, err)
		}
	}
	// An older csl took it again after each removal: it holds it.
	return holder{path: path, legacy: true}, false, nil
}

// writeLegacy writes this process's PID into f, the lock file at path it
// just created, and removes the file when that fails.
func writeLegacy(f *os.File, path string) error {
	_, err := fmt.Fprintf(f, "%d\n", os.Getpid())
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// releaseLegacy removes the lock file at path when it still names this
// process, so a release never removes an older csl's hold.
func releaseLegacy(path string) {
	if pid, err := readLegacyPID(path); err == nil && pid == os.Getpid() {
		_ = os.Remove(path)
	}
}

// legacyHolder reports the csl that the lock file at path names as its
// holder. A file that cannot be read counts as held, PID 0, as an older csl
// counts it: removing a lock nobody can inspect is riskier than failing. A
// file is stale, and not held, when it is gone, holds no PID after
// legacyWriteGrace, or names this process (which holds the flock, so no
// hold of its own is left), a dead process, a zombie, a live process that
// is not csl, which got the PID of a holder that died, or a csl that
// started after the file was last written, which therefore did not write it.
func legacyHolder(path string) (pid int, live bool) {
	pid, err := readLegacyPID(path)
	if errors.Is(err, errNoPID) {
		time.Sleep(legacyWriteGrace)
		pid, err = readLegacyPID(path)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errNoPID):
		return 0, false
	case err != nil:
		return 0, true
	}
	return pid, holdsLegacy(pid, path)
}

// errNoPID is readLegacyPID's error for a file that holds no PID.
var errNoPID = errors.New("no PID")

// readLegacyPID reads the PID in the lock file at path.
func readLegacyPID(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, errNoPID
	}
	return pid, nil
}

// holdsLegacy reports whether pid can be a csl holding the lock file at
// path: a live process, not this one, not a zombie, named csl, and not
// started after the file was last written (past startSlack). A process the
// kernel says nothing more of counts, since it is alive; one whose start
// the kernel does not tell counts too.
func holdsLegacy(pid int, path string) bool {
	if pid == os.Getpid() || !processAlive(pid) {
		return false
	}
	info, ok := lookupProcess(pid)
	if !ok {
		return true
	}
	if info.zombie || !isCSLName(info.name) {
		return false
	}
	return !startedAfterWrite(info.started, path)
}

// startedAfterWrite reports whether a process that started at started began
// more than startSlack after the file at path was last written. A zero
// start, or a file that cannot be read, reports false.
func startedAfterWrite(started time.Time, path string) bool {
	if started.IsZero() {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && started.After(fi.ModTime().Add(startSlack))
}

// processAlive reports whether pid names a running process. Signal 0 checks
// existence without delivering anything.
func processAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// isCSLName reports whether a process named name runs csl: csl itself, or
// the binary this process runs, which is a test binary in tests. A name the
// kernel cut short matches the start of either.
func isCSLName(name string) bool {
	wants := []string{"csl"}
	if self, err := os.Executable(); err == nil {
		wants = append(wants, filepath.Base(self))
	}
	for _, want := range wants {
		if name == want || len(name) >= commMax && strings.HasPrefix(want, name) {
			return true
		}
	}
	return false
}
