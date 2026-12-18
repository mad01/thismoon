package search

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// GitTimeout bounds each git call that reads a repo's state: Fingerprint,
// DirtyInfo and AheadBehind. The index writers make these calls under the
// sync lock, and the bound is there so that a git that hangs, on a stuck
// filesystem or behind a hook-run fsmonitor, cannot hold the lock forever;
// it is not there to cap a slow repo. It equals the bound on one pull of a
// sync (pullTimeout in internal/syncer), so a slow but healthy git reading a
// large repo with a cold cache gets as long as a pull of it does.
const GitTimeout = 5 * time.Minute

// gitWaitDelay caps how long a git killed at its timeout may keep its output
// pipe open through a child that outlived it, so such a child cannot keep
// gitOutput waiting. A var so a test can shorten it.
var gitWaitDelay = 3 * time.Second

// ErrGitTimeout is the error of a git call that ran past its timeout and was
// killed. It says nothing of the repo: RefusalOf never reads it as git
// refusing the repo, and every caller leaves the repo as it was for this run
// (StalenessResult.TimedOut) and tries it again on its next one.
var ErrGitTimeout = errors.New("git timed out")

// gitTimeoutOverride, when above zero, replaces GitTimeout (SetGitTimeout).
var gitTimeoutOverride atomic.Int64

// SetGitTimeout makes d the bound of each git call until the returned func
// restores GitTimeout. Tests use it to see a hung git killed quickly.
func SetGitTimeout(d time.Duration) (restore func()) {
	gitTimeoutOverride.Store(int64(d))
	return func() { gitTimeoutOverride.Store(0) }
}

// gitTimeout is the bound of each git call now.
func gitTimeout() time.Duration {
	if d := time.Duration(gitTimeoutOverride.Load()); d > 0 {
		return d
	}
	return GitTimeout
}

// gitOutput runs git with args in dir and returns its trimmed stdout. git
// runs through gitcmd, so the repo's own config starts no program. It
// kills git after gitTimeout. git stays in csl's process group, so a Ctrl-C
// in the terminal reaches it as it reaches csl. A child git started that
// outlives the kill may hold the output pipe; gitWaitDelay bounds how long
// that delays the return. A killed git fails with ErrGitTimeout and nothing
// of git's own error, so no caller reads the kill as git's verdict on the
// repo.
func gitOutput(dir string, args ...string) (string, error) {
	timeout := gitTimeout()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := gitcmd.Command(ctx, dir, args...)
	cmd.WaitDelay = gitWaitDelay
	out, err := cmd.Output()
	switch {
	case err != nil && ctx.Err() != nil:
		return "", fmt.Errorf("%w after %s", ErrGitTimeout, timeout)
	case err != nil:
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// TimedOutReason says why a repo was left as it was: git did not answer
// within its bound.
func TimedOutReason() string {
	return fmt.Sprintf("git did not answer within %s", gitTimeout())
}

// TimedOutWarning is the line a writer prints for a repo it left as it was
// because git ran past its bound reading it: no build, no record, and its
// entry and shards kept.
func TimedOutWarning(repo finder.Repo) string {
	return fmt.Sprintf(
		"warning: skipped %s: %s; it is left as it was and tried again on the next run",
		repo.Name,
		TimedOutReason(),
	)
}

// WarnTimedOut prints TimedOutWarning on w for each of repos.
func WarnTimedOut(w io.Writer, repos []finder.Repo) {
	for _, r := range repos {
		fmt.Fprintln(w, TimedOutWarning(r))
	}
}
