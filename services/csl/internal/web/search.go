// Package web serves a localhost code-search UI and JSON API over the same
// search backend used by the CLI and MCP server. It is an imperative shell:
// search and read logic live in the search/daemon/finder packages, and this
// package only wires them to HTTP.
package web

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/indexbuild"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/repo/repopath"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// Service runs searches and file reads against the local index. It mirrors the
// CLI's daemon-first-with-in-process-fallback behaviour (see
// internal/cli/search.go) so the web UI shares the same warm index and results.
type Service struct {
	cfg        *config.Config
	indexDir   string
	socketPath string
	health     healthCache
}

// healthCache coalesces background git-health refreshes so only one sweep runs
// at a time within this process. The sweep result is persisted to disk by the
// search package (search.SaveHealthSnapshot); this guard only prevents piling
// up concurrent sweeps when many requests arrive while the snapshot is stale.
type healthCache struct {
	mu      sync.Mutex
	running bool
	// err is the last refresh's failure until GitHealth reports it. A failed
	// refresh lands no snapshot, so without it the page would poll
	// "computing" for good and each poll would start a new sweep.
	err error
}

// takeErr returns the last refresh failure and clears it, so it is reported
// once.
func (h *healthCache) takeErr() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	err := h.err
	h.err = nil
	return err
}

func NewService(cfg *config.Config) (*Service, error) {
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		return nil, err
	}
	return &Service{
		cfg:        cfg,
		indexDir:   indexDir,
		socketPath: daemon.DefaultSocketPath(),
	}, nil
}

// Repos returns the discovered repositories, filtered by the configured host
// allowlist and exclude list.
func (s *Service) Repos() ([]finder.Repo, error) {
	return s.cfg.DiscoverRepos()
}

// SemanticEnabled reports whether semantic (and therefore hybrid) search is
// turned on in config; the web UI disables those modes when it is off.
func (s *Service) SemanticEnabled() bool {
	return s.cfg.SemanticEnabled()
}

// Search runs a query and returns flat matches, through the daemon first
// (auto-starting it) and in-process when it fails, and a note naming the
// repos of the query's scope the index never held; it is "" when none is
// missing. It never builds them: the background refresh, csl sync and csl
// index do.
func (s *Service) Search(ctx context.Context, opts search.SearchOptions) ([]search.Match, string, error) {
	repos, err := s.Repos()
	if err != nil {
		return nil, "", err
	}
	if len(repos) == 0 {
		return nil, "", fmt.Errorf("no repos found in configured directories")
	}
	note := s.missingNote(repos, opts.RepoFilter)

	repoNames := make(map[string]string, len(repos))
	for _, r := range repos {
		repoNames[r.Name] = r.Path
	}

	if err := daemon.EnsureDaemon(s.indexDir, s.socketPath); err == nil {
		matches, err := daemon.SearchVia(ctx, s.socketPath, opts, repoNames)
		if err == nil {
			return matches, note, nil
		}
		// Daemon failed — fall through to in-process search.
	}

	matches, err := search.Search(ctx, s.indexDir, opts, repoNames)
	return matches, note, err
}

// missingNote is the note a search over repos, narrowed by the repo filter,
// carries for the repos the index never held, or "" when none is missing.
// It reads state.json and runs no git, takes no lock and builds nothing. A
// filter that does not compile covers no repo, and the search reports it.
func (s *Service) missingNote(repos []finder.Repo, repoFilter string) string {
	scope, err := indexbuild.Scope(repos, repoFilter)
	if err != nil || len(scope) == 0 {
		return ""
	}
	state, err := search.LoadState(s.indexDir)
	if err != nil {
		return "could not check the search index for repos it never held: " + err.Error()
	}
	return indexbuild.MissingNote(indexbuild.Missing(state, scope))
}

// FileLine is a single numbered line of a file.
type FileLine struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
}

// ReadResult holds a slice of file lines for inline expansion and the file
// view page.
type ReadResult struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	// LocalPath is the absolute on-disk path with the home directory collapsed
	// to "~" (see collapseHome); it powers the copy-path action.
	LocalPath string     `json:"localPath,omitempty"`
	FileURL   string     `json:"fileURL,omitempty"`
	Lines     []FileLine `json:"lines"`
	// TotalLines is the file's full line count, so a capped read can say
	// "showing X of Y lines".
	TotalLines int  `json:"totalLines"`
	Truncated  bool `json:"truncated"`
}

// maxReadLines caps how many lines a single read returns, protecting the server
// from a request for a huge range.
const maxReadLines = 2000

// ReadFile returns a line range of a file in the named repo. start/end are
// 1-based and inclusive; 0 means start/end of file. It resolves the repo by
// substring match, matching the `csl read` command.
func (s *Service) ReadFile(repoName, relPath string, start, end int) (*ReadResult, error) {
	repos, err := s.Repos()
	if err != nil {
		return nil, err
	}

	// An exact name wins before the substring fallback: csl_show_file puts the
	// canonical org/repo name in its deep links, and a bare substring pick
	// would send "mad01/thismoon" to "mad01/thismoon-arcade" when the walk
	// returns the latter first.
	var matched *finder.Repo
	for i := range repos {
		if repos[i].Name == repoName {
			matched = &repos[i]
			break
		}
	}
	if matched == nil {
		for i := range repos {
			if strings.Contains(repos[i].Name, repoName) {
				matched = &repos[i]
				break
			}
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("no repo matching %q found", repoName)
	}

	// Resolve and confine the path to the repo root to avoid traversal.
	absPath, err := repopath.Resolve(matched.Path, "file", relPath)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %w", relPath, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var lines []FileLine
	lineNum := 0
	truncated := false
	for scanner.Scan() {
		lineNum++
		if start > 0 && lineNum < start {
			continue
		}
		// Past the range or the cap: keep counting for TotalLines but stop
		// collecting.
		if end > 0 && lineNum > end {
			continue
		}
		if len(lines) >= maxReadLines {
			truncated = true
			continue
		}
		lines = append(lines, FileLine{Number: lineNum, Text: scanner.Text()})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading %s: %w", relPath, err)
	}

	res := &ReadResult{
		Repo:       matched.Name,
		Path:       relPath,
		LocalPath:  absPath,
		FileURL:    finder.FileURL(*matched, filepath.ToSlash(filepath.Clean(relPath)), 0),
		Lines:      lines,
		TotalLines: lineNum,
		Truncated:  truncated,
	}
	if home, err := os.UserHomeDir(); err == nil {
		res.LocalPath = collapseHome(res.LocalPath, home)
	}
	return res, nil
}

// healthTTL is how long a persisted git-health snapshot is served before the
// web layer triggers a background refresh.
const healthTTL = 5 * time.Minute

// GitHealthResult is a git-health sweep plus its freshness for the caller.
// Computing is true when a background refresh is in flight, meaning Entries is
// a stale snapshot (or empty on a cold start) that the UI should re-poll.
type GitHealthResult struct {
	Entries    []search.GitHealth
	ComputedAt time.Time
	Computing  bool
}

// GitHealth returns the fleet git-health sweep without blocking on git. It
// serves the persisted snapshot and, when that snapshot is missing or older
// than healthTTL, kicks off a single background refresh (stale-while-
// revalidate). A full sweep spawns git subprocesses per repo, so on a large
// fleet it is far too slow to run inside a request; callers that must have a
// fresh, blocking sweep use search.CachedGitHealthSweep directly. A refresh
// that failed is returned as the error of the next call that would start one,
// and the call after that starts a new refresh.
func (s *Service) GitHealth(_ context.Context) (GitHealthResult, error) {
	// Taken first: a fresh snapshot, saved by any csl process, makes an
	// earlier failure moot.
	refreshErr := s.health.takeErr()
	snap, ok := search.LoadHealthSnapshot()
	if ok && time.Since(snap.ComputedAt) < healthTTL {
		return GitHealthResult{Entries: snap.Entries, ComputedAt: snap.ComputedAt}, nil
	}
	if refreshErr != nil {
		return GitHealthResult{}, refreshErr
	}
	s.refreshHealthAsync()
	if ok {
		return GitHealthResult{
			Entries:    snap.Entries,
			ComputedAt: snap.ComputedAt,
			Computing:  true,
		}, nil
	}
	return GitHealthResult{Entries: []search.GitHealth{}, Computing: true}, nil
}

// refreshHealthAsync recomputes the git-health snapshot in the background,
// coalescing concurrent callers so only one sweep runs. It detaches from any
// request context so a client disconnect cannot cancel a sweep others depend
// on, and persists the result for every csl surface to share. A failure is
// kept for GitHealth to report.
func (s *Service) refreshHealthAsync() {
	s.health.mu.Lock()
	if s.health.running {
		s.health.mu.Unlock()
		return
	}
	s.health.running = true
	s.health.mu.Unlock()

	go func() {
		err := s.sweepHealth()
		s.health.mu.Lock()
		s.health.running = false
		s.health.err = err
		s.health.mu.Unlock()
	}()
}

// sweepHealth runs one git-health sweep over the discovered repos and saves it
// as the shared snapshot.
func (s *Service) sweepHealth() error {
	repos, err := s.Repos()
	if err != nil {
		return fmt.Errorf("git health: discover repos: %w", err)
	}
	snap := search.HealthSnapshot{
		ComputedAt: time.Now(),
		Entries:    search.GitHealthSweep(context.Background(), repos),
	}
	if err := search.SaveHealthSnapshot(snap); err != nil {
		return fmt.Errorf("git health: save snapshot: %w", err)
	}
	return nil
}
