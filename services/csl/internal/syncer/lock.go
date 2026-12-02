package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The sync lock keeps every index writer apart: one holder at a time, across
// processes and across goroutines of one process. It is an exclusive flock
// on flockFile in the index dir. The kernel grants it to one open file at a
// time, a second open in the same process included, and drops it when the
// holder's process exits, however it exits, so a crash never leaves it
// stuck. The file is never removed: a waiter that opened a removed file
// would lock a file no later taker sees. The holder writes its PID into it,
// for the error a refused taker returns, and empties it on release.
//
// A csl from before the flock lock takes syncLockFile instead: it creates
// it with O_EXCL, writes its PID, removes it on release, and removes it as
// stale when the PID is dead or missing. The flock holder takes that file
// too, by the same rules (legacy.go), so an older csl still running beside
// this one sees a holder and steps aside, and this one steps aside for it.
// Two limits stay. An older csl reads the file as stale in the gap between
// its creation and the PID written into it (takeLegacy), so in the hours
// after an upgrade it and a newer csl can still get in together; closing
// that gap would take a hard link, which some filesystems lack. And deleting
// both files while a writer holds the lock, by hand or by an older csl's
// `csl index --clean`, lets a second writer in.
const (
	flockFile    = ".csl-sync.flock"
	syncLockFile = ".csl-sync.lock"
)

// CommandWait is how long a command a person types, csl sync or csl index,
// waits for another index writer before it fails naming that writer. A docs
// search holds the lock for tens of milliseconds and csl_repo_reindex of one
// repo for about a second, so a short wait spares the person a retry; a sync
// or a full index holds it for minutes, and waiting that out without a word
// would look like a hang.
const CommandWait = 2 * time.Second

// lockPoll is how often a waiting LockWait tries again.
const lockPoll = 20 * time.Millisecond

// lockAttempts bounds how often one try starts over when the file it locked
// is no longer the one at its path, and how often it removes a stale lock
// file of an older csl.
const lockAttempts = 3

// ErrLocked reports that another index writer already holds the sync lock: a
// `csl sync` in a terminal, the background refresher in `csl web`, a `csl
// index` run, or a csl_repo_reindex call. Callers match it with errors.Is and
// fail or step aside instead of proceeding unsynchronized.
var ErrLocked = errors.New("syncer: another sync is running")

// ErrNoFileLocks reports that the filesystem holding the index refuses file
// locks (flock), as some network and FUSE mounts do. No index writer runs
// there: writing without the lock is what the lock exists to prevent.
var ErrNoFileLocks = errors.New("syncer: the filesystem holding the index refuses file locks")

// flock is syscall.Flock; a test swaps it for one that fails the way a
// filesystem without file locks does.
var flock = syscall.Flock

// Lock takes the sync lock in indexDir without waiting and returns the func
// that releases it. Every writer of shards, state.json or the docs index
// holds it: Run for the whole pull and index phase, and the ad-hoc writers
// (`csl index` in all its forms, the search-time builds, csl_repo_reindex,
// a docs search's merge) around their writes. A held lock fails Lock with an
// error matching ErrLocked that names the holder's PID. Releasing twice, or
// after another caller took the lock, frees nothing.
func Lock(indexDir string) (unlock func(), err error) {
	return LockWait(context.Background(), indexDir, 0)
}

// LockWait is Lock for a caller that may wait: while another writer holds
// the lock it tries again every lockPoll, for up to wait, then fails as Lock
// does. It stops early when ctx ends. Zero wait never waits.
func LockWait(ctx context.Context, indexDir string, wait time.Duration) (unlock func(), err error) {
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		unlock, held, err := tryLock(indexDir)
		if unlock != nil || err != nil {
			return unlock, err
		}
		if !time.Now().Before(deadline) {
			return nil, held.err(wait)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w; stopped waiting: %w", held.err(0), ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}

// Locked reports whether a writer holds the sync lock in indexDir: the flock
// or, for an older csl, its lock file. It takes the flock for an instant to
// find out, so a taker at that instant finds the lock held: it is for tests
// and diagnostics, and Lock stays the gate every writer goes through.
func Locked(indexDir string) bool {
	path := filepath.Join(indexDir, flockFile)
	if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
		got, err := lockFile(f, path)
		_ = f.Close()
		if err == nil && !got {
			return true
		}
	}
	_, live := legacyHolder(filepath.Join(indexDir, syncLockFile))
	return live
}

// IsLockFile reports whether name, a file in the index dir, belongs to the
// sync lock. Removing it while a writer holds the lock would let a second
// writer lock a new file beside it, so a clear of the index keeps it.
func IsLockFile(name string) bool {
	return name == flockFile || name == syncLockFile
}

// holder is who holds the lock when a try finds it taken: the PID its file
// names, 0 when the holder has not written it yet, and that file.
type holder struct {
	pid  int
	path string
	// legacy marks a hold of syncLockFile alone, found by a taker that
	// holds the flock. A csl of this version that holds the lock holds the
	// flock too, so the named process is an older csl, or a csl whose hold
	// is long over and that still runs under the PID the file names.
	legacy bool
}

// err is the ErrLocked error naming h, after waiting waited when it is not
// zero. A legacy hold is named by its file only: the taker cannot tell an
// older csl indexing from a leftover file, so it says how to tell and what
// to do.
func (h holder) err(waited time.Duration) error {
	after := ""
	if waited > 0 {
		after = " after waiting " + waited.String()
	}
	switch {
	case h.legacy && h.pid > 0:
		return fmt.Errorf(
			"%w%s: the older lock file %s names csl process PID %d; if that process is not indexing, remove the file",
			ErrLocked, after, h.path, h.pid)
	case h.legacy:
		return fmt.Errorf(
			"%w%s: the older lock file %s is held and names no PID csl can read; if no csl is indexing, remove the file",
			ErrLocked, after, h.path)
	}
	who := "another csl (its PID not written yet)"
	if h.pid > 0 {
		who = "PID " + strconv.Itoa(h.pid)
	}
	return fmt.Errorf("%w: held by %s%s (see %s)", ErrLocked, who, after, h.path)
}

// tryLock takes the lock once, without waiting. It returns the release, or
// who holds the lock, or an error when the lock cannot be taken at all.
func tryLock(indexDir string) (func(), holder, error) {
	path := filepath.Join(indexDir, flockFile)
	for range lockAttempts {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, holder{}, fmt.Errorf("open sync lock %s: %w", path, err)
		}
		got, err := lockFile(f, path)
		if err != nil || !got {
			held := holder{pid: readPID(f), path: path}
			_ = f.Close()
			return nil, held, err
		}
		if stillAt(f, path) {
			return hold(f, indexDir)
		}
		_ = f.Close() // removed or replaced since the open: lock the new one
	}
	return nil, holder{}, fmt.Errorf(
		"sync lock %s: replaced %d times while taking it", path, lockAttempts)
}

// lockFile takes an exclusive flock on f, the file at path, without waiting.
// It reports false while another open file holds it, and an error matching
// ErrNoFileLocks when the filesystem refuses file locks.
func lockFile(f *os.File, path string) (bool, error) {
	for {
		err := flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case refusesLocks(err):
			return false, fmt.Errorf(
				"%w (flock on %s: %w); move csl's state directory (XDG_STATE_HOME) to a local disk",
				ErrNoFileLocks, path, err)
		default:
			return false, fmt.Errorf("lock %s: %w", path, err)
		}
	}
}

// refusesLocks reports whether err is how a filesystem says it has no file
// locks.
func refusesLocks(err error) bool {
	for _, errno := range []syscall.Errno{syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOLCK, syscall.ENOSYS} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// hold finishes taking the lock once f, at flockFile in indexDir, holds the
// flock: it writes this process's PID into f and takes an older csl's lock
// file. When an older csl holds that, it lets go of f and returns that csl.
func hold(f *os.File, indexDir string) (func(), holder, error) {
	if err := writePID(f); err != nil {
		_ = f.Close()
		return nil, holder{}, fmt.Errorf("write sync lock %s: %w", f.Name(), err)
	}
	legacy := filepath.Join(indexDir, syncLockFile)
	held, taken, err := takeLegacy(legacy)
	if err != nil || !taken {
		_ = f.Truncate(0)
		_ = f.Close()
		return nil, held, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			releaseLegacy(legacy)
			_ = f.Truncate(0)
			_ = f.Close()
		})
	}, holder{}, nil
}

// writePID replaces f's content with this process's PID.
func writePID(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return err
}

// readPID is the PID in f, or 0 when it holds none.
func readPID(f *os.File) int {
	buf := make([]byte, 32)
	n, _ := f.ReadAt(buf, 0) // a short read ends in io.EOF; n is what counts
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// stillAt reports whether path still names the file f has open.
func stillAt(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(path)
	return err == nil && os.SameFile(held, current)
}
