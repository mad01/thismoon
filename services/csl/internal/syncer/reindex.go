package syncer

import (
	"fmt"
	"io"
	"maps"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// indexInput is what the index phase needs from the pull phase.
type indexInput struct {
	indexDir    string
	results     []PullResult  // pull outcome per evaluated repo, sorted by name
	queued      []finder.Repo // repos drained from the reindex queue
	hiddenDirs  []string      // hidden directories the walk may enter
	concurrency int           // parallel fingerprint probes
	errw        io.Writer     // progress lines
}

// indexChanged rebuilds the shards for every repo the sync must refresh and
// records their fingerprints in one state.json write. That set is the repos
// the pull updated, the ok repos the state has never seen, the queued repos,
// and every evaluated repo whose fingerprint no longer matches the state, so
// a commit made outside sync or an index format bump heals on the next run.
// Every repo in it is fingerprinted before any builds. It returns the
// indexed repos in that order, deduplicated, and the repos whose git ran past
// search.GitTimeout: those it names on errw, builds and records nothing for,
// and probes no further, so they stay as they were until the next run. A
// repo with no entry that git refused to fingerprint is remembered as
// refused, so a search leaves it alone; a repo that records drops its
// refusal.
func indexChanged(in indexInput) (indexed, timedOut []finder.Repo, err error) {
	state, err := search.LoadState(in.indexDir)
	if err != nil {
		return nil, nil, err
	}
	check, err := checkRepos(probeSet(in.results, in.queued), state, in.concurrency)
	if err != nil {
		return nil, nil, err
	}
	search.WarnTimedOut(in.errw, check.TimedOut)
	remembered := rememberRefusals(state, check.Refused)
	toIndex := check.WithoutTimedOut(
		unionRepos(reposToIndex(in.results, state, in.queued), fingerprintedStale(check)),
	)
	if len(toIndex) == 0 {
		if !remembered {
			return nil, check.TimedOut, nil
		}
		if err := state.Save(in.indexDir); err != nil {
			return nil, nil, fmt.Errorf("save state: %w", err)
		}
		return nil, check.TimedOut, nil
	}

	fmt.Fprintf(in.errw, "\nIndexing %d repo(s)...\n", len(toIndex))
	progress := func(i, total int, repo finder.Repo) {
		fmt.Fprintf(in.errw, "  [%d/%d] %s\n", i+1, total, repo.Name)
	}
	if err := search.IndexRepos(in.indexDir, toIndex, in.hiddenDirs, progress); err != nil {
		return nil, nil, fmt.Errorf("indexing failed: %w", err)
	}

	recordFingerprints(state, toIndex, check.Current, time.Now())
	if err := state.Save(in.indexDir); err != nil {
		return nil, nil, fmt.Errorf("save state: %w", err)
	}
	return toIndex, check.TimedOut, nil
}

// probeSet is every repo a sync fingerprints: each evaluated repo with a git
// tree (all but notgit, whatever the pull did), then each queued repo the run
// did not evaluate, so none is built before git was asked about it.
func probeSet(results []PullResult, queued []finder.Repo) []finder.Repo {
	var repos []finder.Repo
	for _, r := range results {
		if r.Status != "notgit" {
			repos = append(repos, r.Repo)
		}
	}
	return unionRepos(repos, queued)
}

// checkRepos fingerprints repos in parallel, concurrency at a time, and
// merges the checks into one result. It probes git now rather than trust a
// fingerprint another caller cached seconds ago: sync is the authoritative
// refresh.
func checkRepos(
	repos []finder.Repo,
	state *search.IndexState,
	concurrency int,
) (*search.StalenessResult, error) {
	checks := make([]*search.StalenessResult, len(repos))
	var g errgroup.Group
	g.SetLimit(max(concurrency, 1))
	for i, repo := range repos {
		g.Go(func() error {
			search.InvalidateFingerprint(repo.Path)
			res, err := search.CheckStaleness([]finder.Repo{repo}, state)
			checks[i] = res
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, fmt.Errorf("check index staleness: %w", err)
	}

	merged := &search.StalenessResult{
		Current: make(map[string]search.RepoState, len(repos)),
		Refused: make(map[string]search.Refusal),
	}
	for _, res := range checks {
		merged.Fresh = append(merged.Fresh, res.Fresh...)
		merged.Stale = append(merged.Stale, res.Stale...)
		merged.TimedOut = append(merged.TimedOut, res.TimedOut...)
		maps.Copy(merged.Current, res.Current)
		maps.Copy(merged.Refused, res.Refused)
	}
	return merged, nil
}

// fingerprintedStale returns the stale repos of check whose fingerprint git
// gave and differs from the stored one, in check order. A repo git cannot
// fingerprint is left out: it could never be recorded as fresh, so indexing
// it would repeat every run.
func fingerprintedStale(check *search.StalenessResult) []finder.Repo {
	var stale []finder.Repo
	for _, repo := range check.Stale {
		if _, ok := check.Current[repo.Path]; ok {
			stale = append(stale, repo)
		}
	}
	return stale
}

// rememberRefusals remembers in state each refusal of refused, and reports
// whether any record changed, so state needs saving.
func rememberRefusals(state *search.IndexState, refused map[string]search.Refusal) bool {
	changed := false
	for path, r := range refused {
		c, _ := state.Refuse(path, r)
		changed = changed || c
	}
	return changed
}

// unionRepos returns base followed by the extra repos it lacks, keyed by
// path and kept in first-seen order so the index order is stable.
func unionRepos(base, extra []finder.Repo) []finder.Repo {
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]finder.Repo, 0, len(base)+len(extra))
	for _, list := range [][]finder.Repo{base, extra} {
		for _, r := range list {
			if seen[r.Path] {
				continue
			}
			seen[r.Path] = true
			out = append(out, r)
		}
	}
	return out
}

// recordFingerprints stores in state the fingerprint the check took of
// each indexed repo before the build: if the tree changed while the shards
// were built, the stored value stays older than the shard and the next run
// reindexes, where a fresh probe would mark the change as indexed. A repo
// git could not fingerprint keeps its old entry.
func recordFingerprints(
	state *search.IndexState,
	repos []finder.Repo,
	current map[string]search.RepoState,
	now time.Time,
) {
	for _, repo := range repos {
		fp, ok := current[repo.Path]
		if !ok {
			continue
		}
		fp.IndexedAt = now
		state.SetRepo(repo.Path, fp)
	}
}
