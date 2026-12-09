package search

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mad01/thismoon/services/csl"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

const stateFileName = "state.json"

// indexDirName is the lexical index's directory inside csl's state
// directory, holding stateFileName and the zoekt shards.
const indexDirName = "search-index"

// indexFormatVersion is mixed into every repo fingerprint so a change in what
// IndexRepo writes for the same tree marks every shard stale once, and the
// next sync or search rebuilds it. Git state alone can never notice a format
// change. Bump it on ANY change to the shard contents produced from an
// unchanged working tree.
//
// History: 1 = tree-sitter symbol sections (sym: queries and definition
// ranking). 2 = allowed hidden directories (.github, .claude) in the walk.
const indexFormatVersion = 2

// RepoState tracks the indexed state of a single repository.
type RepoState struct {
	Fingerprint string    `json:"fingerprint"`
	HEAD        string    `json:"head"`
	Branch      string    `json:"branch"`
	Dirty       bool      `json:"dirty"`
	IndexedAt   time.Time `json:"indexed_at"`
}

// IndexState holds the indexed state of all repositories.
type IndexState struct {
	mu    sync.RWMutex
	Repos map[string]RepoState `json:"repos"` // key: absolute repo path
	// Refused holds the repos with no entry in Repos that git refused to
	// fingerprint, keyed the same way. A csl that predates it ignores the
	// key and drops it on its next save; the repos are then met afresh.
	Refused map[string]Refusal `json:"refused,omitempty"`
}

// EmptyState returns a new IndexState with an empty repos map.
func EmptyState() *IndexState {
	return &IndexState{Repos: make(map[string]RepoState)}
}

// LoadState reads the index state from disk.
// Returns an empty state if the file does not exist.
// If the file contains corrupt JSON, it is renamed to state.json.corrupt and
// an error is returned, so the next load starts empty and the caller can
// rebuild. When the rename fails, the file stays and the error says so.
func LoadState(indexDir string) (*IndexState, error) {
	path := filepath.Join(indexDir, stateFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &IndexState{Repos: make(map[string]RepoState)}, nil
		}
		return nil, fmt.Errorf("read index state %s: %w", path, err)
	}

	var state IndexState
	if err := json.Unmarshal(data, &state); err != nil {
		backup := path + ".corrupt"
		if renameErr := os.Rename(path, backup); renameErr != nil {
			return nil, fmt.Errorf("parse index state %s (backup to %s failed: %w): %w",
				path, backup, renameErr, err)
		}
		return nil, fmt.Errorf("parse index state %s (backed up to %s): %w", path, backup, err)
	}
	if state.Repos == nil {
		state.Repos = make(map[string]RepoState)
	}
	return &state, nil
}

// Save writes the index state to disk atomically.
// Uses a unique temp file per call so concurrent writers (CLI + daemon)
// cannot clobber each other's staging file.
func (s *IndexState) Save(indexDir string) error {
	s.mu.RLock()
	data, err := json.MarshalIndent(s, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("marshal index state: %w", err)
	}

	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		return fmt.Errorf("create index dir %s: %w", indexDir, err)
	}

	target := filepath.Join(indexDir, stateFileName)
	tmp, err := os.CreateTemp(indexDir, stateFileName+".tmp.*")
	if err != nil {
		return fmt.Errorf("create temp state file in %s: %w", indexDir, err)
	}
	tmpPath := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write index state %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close index state %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename index state %s -> %s: %w", tmpPath, target, err)
	}
	return nil
}

// SetRepo updates the state for a single repo (thread-safe). A repo with an
// entry has no refusal, so the one state remembered for it is dropped.
func (s *IndexState) SetRepo(repoPath string, state RepoState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Repos[repoPath] = state
	delete(s.Refused, repoPath)
}

// GetRepo returns the state for a single repo (thread-safe).
func (s *IndexState) GetRepo(repoPath string) (RepoState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rs, ok := s.Repos[repoPath]
	return rs, ok
}

// fingerprintTTL bounds how long a cached fingerprint is trusted. Staleness
// checks run on every search; without the cache each check spawns three git
// subprocesses per repo.
const fingerprintTTL = 15 * time.Second

type fingerprintEntry struct {
	state RepoState
	at    time.Time
}

var fingerprintCache sync.Map // repo path -> fingerprintEntry

// cachedFingerprint returns the repo fingerprint, reusing a value computed
// within the last fingerprintTTL.
func cachedFingerprint(repoPath string) (RepoState, error) {
	if v, ok := fingerprintCache.Load(repoPath); ok {
		entry := v.(fingerprintEntry)
		if time.Since(entry.at) < fingerprintTTL {
			return entry.state, nil
		}
	}
	fp, err := Fingerprint(repoPath)
	if err != nil {
		return RepoState{}, err
	}
	fingerprintCache.Store(repoPath, fingerprintEntry{state: fp, at: time.Now()})
	return fp, nil
}

// InvalidateFingerprint drops the cached fingerprint for a repo. Call after
// operations that change git state (pull, checkout, branch switch) so the
// next staleness check re-reads it immediately instead of waiting out the TTL.
func InvalidateFingerprint(repoPath string) {
	fingerprintCache.Delete(repoPath)
}

// Fingerprint computes a staleness fingerprint for a repo.
// It combines HEAD hash, branch name, git status output and indexFormatVersion
// into a sha256 hash.
// Any change to committed state, branch, or working tree will produce a new fingerprint.
func Fingerprint(repoPath string) (RepoState, error) {
	head, err := gitOutput(repoPath, "rev-parse", "HEAD")
	if err != nil {
		return RepoState{}, fmt.Errorf("git rev-parse HEAD in %s: %w", repoPath, err)
	}

	branch, err := gitOutput(repoPath, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return RepoState{}, fmt.Errorf("git rev-parse --abbrev-ref HEAD in %s: %w", repoPath, err)
	}

	status, err := gitOutput(repoPath, "status", "--porcelain")
	if err != nil {
		return RepoState{}, fmt.Errorf("git status in %s: %w", repoPath, err)
	}

	return RepoState{
		Fingerprint: fingerprintOf(head, branch, status, indexFormatVersion),
		HEAD:        head,
		Branch:      branch,
		Dirty:       status != "",
	}, nil
}

// fingerprintOf hashes the git state a repo was indexed from together with
// the index format version, so either kind of change reads as stale.
func fingerprintOf(head, branch, status string, formatVersion int) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\nindex-format:%d", head, branch, status, formatVersion)
	return fmt.Sprintf("%x", h.Sum(nil))
}

type StalenessResult struct {
	Fresh []finder.Repo
	Stale []finder.Repo
	// TimedOut are the repos whose git ran past GitTimeout. Each is neither
	// fresh nor stale, has no fingerprint in Current and no refusal: a
	// writer builds and records nothing for it this run, keeps its entry and
	// shards, probes it no further, and tries it again on its next run.
	TimedOut []finder.Repo
	// Current maps repo path to its current fingerprint state.
	Current map[string]RepoState
	// Refused maps the path of each repo state holds no entry for that git
	// refused to fingerprint, though its HEAD files show a commit, to the
	// refusal to remember (RefusalOf). Such a repo is also in Stale.
	Refused map[string]Refusal
}

// WithoutTimedOut returns repos, in order, less the ones whose git timed
// out in the check.
func (r *StalenessResult) WithoutTimedOut(repos []finder.Repo) []finder.Repo {
	if len(r.TimedOut) == 0 {
		return repos
	}
	timedOut := make(map[string]bool, len(r.TimedOut))
	for _, t := range r.TimedOut {
		timedOut[t.Path] = true
	}
	kept := make([]finder.Repo, 0, len(repos))
	for _, repo := range repos {
		if !timedOut[repo.Path] {
			kept = append(kept, repo)
		}
	}
	return kept
}

// CheckStaleness compares current fingerprints against stored state.
// Fingerprints are cached for fingerprintTTL, so back-to-back searches do not
// re-run git for every repo; use InvalidateFingerprint after mutating a repo.
// A repo state holds no entry for has its HEAD files read before git runs,
// for the refusal git may give. A repo whose git runs past GitTimeout goes
// in TimedOut alone.
func CheckStaleness(repos []finder.Repo, state *IndexState) (*StalenessResult, error) {
	result := &StalenessResult{
		Current: make(map[string]RepoState, len(repos)),
		Refused: make(map[string]Refusal),
	}

	for _, repo := range repos {
		stored, ok := state.GetRepo(repo.Path)
		var head finder.Head
		if !ok {
			head = finder.ReadHead(repo.Path)
		}
		fp, err := cachedFingerprint(repo.Path)
		if errors.Is(err, ErrGitTimeout) {
			result.TimedOut = append(result.TimedOut, repo)
			continue
		}
		if err != nil {
			// If we can't fingerprint (e.g. not a git repo), treat as stale.
			if refusal, refused := RefusalOf(head, err); refused {
				result.Refused[repo.Path] = refusal
			}
			result.Stale = append(result.Stale, repo)
			continue
		}
		result.Current[repo.Path] = fp

		if !ok || stored.Fingerprint != fp.Fingerprint {
			result.Stale = append(result.Stale, repo)
		} else {
			result.Fresh = append(result.Fresh, repo)
		}
	}

	return result, nil
}

// DirtyInfo returns the count of modified and untracked files.
func DirtyInfo(repoPath string) (modified, untracked int, err error) {
	status, err := gitOutput(repoPath, "status", "--porcelain")
	if err != nil {
		return 0, 0, err
	}
	for line := range strings.SplitSeq(status, "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "??") {
			untracked++
		} else {
			modified++
		}
	}
	return modified, untracked, nil
}

// DefaultIndexDir returns the lexical index directory under csl's state
// directory.
func DefaultIndexDir() (string, error) {
	return csl.StatePath(indexDirName)
}

// IndexDirSize returns the total size of files in the index directory.
func IndexDirSize(indexDir string) (int64, error) {
	var size int64
	err := filepath.Walk(indexDir, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // best-effort
		}
		if !info.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size, err
}
