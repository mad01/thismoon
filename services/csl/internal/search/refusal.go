package search

import (
	"errors"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// Refusal is what state.json remembers of a repo with a commit that git
// refused to fingerprint, such as a clone another user owns, which git
// calls dubious ownership. No build can record such a repo, so without the
// record every call would find it missing and try again. A search leaves a
// remembered repo alone until its HEAD files move (Signal); csl index and
// csl sync try it on every run, and recording it drops the refusal
// (SetRepo).
type Refusal struct {
	// Reason is the first line git printed on stderr, in its own words.
	Reason string `json:"reason"`
	// Signal is the repo's finder.Head signal, read before git ran.
	Signal string `json:"signal"`
	// At is when git first refused it with this reason and signal.
	At time.Time `json:"at"`
}

// maxReasonLen caps a refusal's reason, in bytes: one line of git's, with
// room for the repo path it names.
const maxReasonLen = 300

// RefusalOf is the refusal to remember for a repo whose HEAD files show a
// commit when Fingerprint failed on it with err; head is read before git
// ran, so a repo that moves while git runs reads as changed. It is false
// when head shows no commit, which the files alone tell, and when git did
// not run to an exit (not on PATH, killed by a signal such as Ctrl-C, or
// killed at gitTimeout), which says nothing of the repo.
func RefusalOf(head finder.Head, err error) (Refusal, bool) {
	var exit *exec.ExitError
	if !head.Commit || errors.Is(err, ErrGitTimeout) || !errors.As(err, &exit) || !exit.Exited() {
		return Refusal{}, false
	}
	return Refusal{Reason: gitReason(exit, err), Signal: head.Signal, At: time.Now()}, true
}

// gitReason is the first non-empty line git printed on stderr, or err's
// own text when git printed nothing there, cut to maxReasonLen bytes.
func gitReason(exit *exec.ExitError, err error) string {
	for _, text := range []string{string(exit.Stderr), err.Error()} {
		for line := range strings.Lines(text) {
			if line = strings.TrimSpace(line); line != "" {
				return clip(line, maxReasonLen)
			}
		}
	}
	return ""
}

// clip cuts s to at most n bytes on a rune boundary, marking the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// Refuse remembers r for the repo at repoPath, which state holds no entry
// for. A record with the same reason and signal stays as it is, its time
// included, so a refusal that repeats changes nothing. It reports whether
// the record changed, and whether it is news: there was no record, or one
// with another reason.
func (s *IndexState) Refuse(repoPath string, r Refusal) (changed, news bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, had := s.Refused[repoPath]
	if had && prev.Reason == r.Reason && prev.Signal == r.Signal {
		return false, false
	}
	if s.Refused == nil {
		s.Refused = make(map[string]Refusal)
	}
	s.Refused[repoPath] = r
	return true, !had || prev.Reason != r.Reason
}

// Refusal returns what state remembers of git refusing the repo at
// repoPath.
func (s *IndexState) Refusal(repoPath string) (Refusal, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.Refused[repoPath]
	return r, ok
}
