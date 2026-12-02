// Package indexbuild is the one place the query surfaces share for the repos
// a call's scope covers that the main index never held, the ones with a
// commit that state.json has no entry for: the scope (Scope), the rule that
// finds them (Missing, Absence), the note an answer without them carries
// (MissingNote), and the foreground build csl search and csl count run
// before they answer (Builder.Build).
//
// csl mcp and csl web never build here. They answer from what the index
// holds and name the missing repos in a note, since a build in a process
// that answers many calls holds the sync lock, runs git per repo and dies
// with its session.
//
// The build keeps these rules: git runs on the missing repos only; the sync
// lock is taken before any git and without waiting, so a held lock builds
// nothing and costs no git; each git under it is bounded by
// search.GitTimeout (5 minutes); the state is reloaded under the lock, a
// repo another writer recorded meanwhile is not built again, and only the
// built repos are merged; the
// built repos are recorded in batches as the build goes, so a build cut
// short keeps every batch it saved; a repo that fails to build stays
// unrecorded; a repo git refuses to fingerprint is remembered as refused
// (Remember), so it is not missing again until its HEAD files move.
package indexbuild

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// Scope narrows repos to the ones filter matches, by the case-insensitive
// regex finder.CompileMatcher builds: the match a search's repo filter
// applies to repo names. An empty filter keeps every repo.
func Scope(repos []finder.Repo, filter string) ([]finder.Repo, error) {
	if filter == "" {
		return repos, nil
	}
	re, err := finder.CompileMatcher(filter)
	if err != nil {
		return nil, err
	}
	var matched []finder.Repo
	for _, r := range repos {
		if re.MatchString(r.Name) {
			matched = append(matched, r)
		}
	}
	return matched, nil
}

// The statuses of a repo state.json holds no entry for, the words csl index
// --status prints.
const (
	// StatusMissing is a repo with a commit that a build would record.
	StatusMissing = "missing"
	// StatusNoCommits is a repo with no commits, which git cannot
	// fingerprint, so no build could record it until its first commit.
	StatusNoCommits = "no-commits"
	// StatusRefused is a repo with a commit that git refused to fingerprint
	// and whose HEAD files have not moved since.
	StatusRefused = "git-refused"
)

// Absent is a repo state.json holds no entry for, and why.
type Absent struct {
	Repo   finder.Repo
	Status string // StatusMissing, StatusNoCommits or StatusRefused
	Reason string // git's words, for StatusRefused
}

// Absence says why state holds no entry for repo, or false when it holds
// one. It runs no git: the entry is a map lookup, and only a repo with no
// entry has its git files read (finder.ReadHead). A repo with no commits,
// or one git refused whose HEAD files have not moved since, is not missing,
// since no build could record it and a note naming it could never clear. A
// first commit, or any move of HEAD, makes it missing again, so a build
// tries it.
func Absence(state *search.IndexState, repo finder.Repo) (Absent, bool) {
	if _, ok := state.GetRepo(repo.Path); ok {
		return Absent{}, false
	}
	head := finder.ReadHead(repo.Path)
	if !head.Commit {
		return Absent{Repo: repo, Status: StatusNoCommits}, true
	}
	if r, ok := state.Refusal(repo.Path); ok && r.Signal == head.Signal {
		return Absent{Repo: repo, Status: StatusRefused, Reason: r.Reason}, true
	}
	return Absent{Repo: repo, Status: StatusMissing}, true
}

// Missing returns the repos of scope that Absence finds missing, in scope
// order. It runs no git.
func Missing(state *search.IndexState, scope []finder.Repo) []finder.Repo {
	var missing []finder.Repo
	for _, r := range scope {
		if a, ok := Absence(state, r); ok && a.Status == StatusMissing {
			missing = append(missing, r)
		}
	}
	return missing
}

// maxNoteNames caps the repo names a note lists; a first run on an empty
// index misses every repo.
const maxNoteNames = 3

// MissingNote words what an answer that leaves out the missing repos says
// about them: how many, which, and the command that indexes them. It is ""
// when none is missing.
func MissingNote(missing []finder.Repo) string {
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("%d repo(s) in scope are not in the search index yet and are left out (%s); "+
		"run 'csl index' to index them", len(missing), NameList(missing))
}

// NameList names the first maxNoteNames repos by name order, since
// discovery order varies from walk to walk, and counts the rest.
func NameList(repos []finder.Repo) string {
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	list := strings.Join(names[:min(len(names), maxNoteNames)], ", ")
	if rest := len(names) - maxNoteNames; rest > 0 {
		list += fmt.Sprintf(" and %d more", rest)
	}
	return list
}

// Result is what one build did.
type Result struct {
	// Built are the repos whose shards were written.
	Built []finder.Repo
	// Failed holds one error per repo that did not build; it stays
	// unrecorded, so the next call tries it again.
	Failed []error
	// Refused are the repos git refused to fingerprint that the build met
	// first: state.json held no refusal of them, or one with another
	// reason. They are remembered, so a later call says nothing of them.
	Refused []Refused
	// Record is the first error saving state.json: the refusals, or the
	// repos that built.
	Record error
}

// Refused is a repo with a commit that git refused to fingerprint, and the
// refusal state.json remembers of it.
type Refused struct {
	Repo finder.Repo
	search.Refusal
}

// recordEvery and recordInterval set how often a build saves state.json:
// once this many repos built since the last save, or this long passed,
// whichever comes first, and always when the build ends. Each save rewrites
// the whole file, so batches keep a first build of 1,800 fast repos from
// writing it 1,800 times, and a build cut short loses at most the repos
// since the last save.
const (
	recordEvery    = 50
	recordInterval = time.Second
)

// probeWorkers bounds the git fingerprints Build takes at once before its
// first build, which it needs to say how many repos it builds. A probe of
// at most this many repos is one round of git calls, short enough to run
// unannounced.
const probeWorkers = 8

// Builder writes repos into the main index in IndexDir, in the foreground.
type Builder struct {
	IndexDir   string
	HiddenDirs []string
	// BuildRepo writes one repo's shards; nil is search.IndexRepo. Tests
	// set it to fail, count or interrupt a repo's build.
	BuildRepo func(indexDir string, repo finder.Repo, hiddenDirs []string) error
	// Checking, when set, hears how many missing repos Build fingerprints
	// before its first build, once, when they are more than probeWorkers:
	// on a first run over a large fleet that takes a while.
	Checking func(n int)
	// Announce, when set, hears how many repos the build writes, once,
	// before the first one builds. Build does not write, or count, a repo
	// git cannot fingerprint.
	Announce func(n int)
	// Progress, when set, hears of each repo that built, i of total.
	Progress func(i, total int, repo finder.Repo)
	// RecordEvery and RecordInterval override recordEvery and
	// recordInterval when set; tests set them to see a batch saved.
	RecordEvery    int
	RecordInterval time.Duration
}

// planned is one repo a build writes and the fingerprint it is recorded
// with, when that is known before the build: a tree that changes during the
// build then stays stale.
type planned struct {
	repo  finder.Repo
	fp    search.RepoState
	known bool
}

// Build builds the repos of missing that are still missing once the sync
// lock is held: another writer may have recorded some since the caller
// found them missing. The lock comes first, so while another writer holds
// it Build runs no git, builds nothing and fails with an error matching
// syncer.ErrLocked, without waiting for it. Every repo is fingerprinted
// before the first one builds; a repo git cannot fingerprint is skipped, as
// csl sync skips it, since no build could record it. One git refused is
// remembered before the build starts (Remember), so the next call finds it
// not missing. A git killed at search.GitTimeout (5 minutes) refused
// nothing: its repo is not built, recorded or probed again, and stays
// missing, so the next call tries it again.
func (b Builder) Build(missing []finder.Repo) (Result, error) {
	if len(missing) == 0 {
		return Result{}, nil
	}
	unlock, err := syncer.Lock(b.IndexDir)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	state, err := search.LoadState(b.IndexDir)
	if err != nil {
		return Result{}, err
	}
	todo := Missing(state, missing)
	if b.Checking != nil && len(todo) > probeWorkers {
		b.Checking(len(todo))
	}
	plan, refused := probe(todo)
	news, rememberErr := Remember(b.IndexDir, refused)
	res := b.each(plan)
	res.Refused = news
	if rememberErr != nil && res.Record == nil {
		res.Record = rememberErr
	}
	return res, nil
}

// Rebuild builds every repo in repos, recorded or not, under the sync lock,
// as csl search --reindex and the reindex of stale repos after an
// in-process search do. Each repo is recorded with its fingerprint from
// current, or one probed after it built when current has none; a repo git
// cannot describe keeps its old entry. A held lock builds nothing and fails
// with an error matching syncer.ErrLocked.
func (b Builder) Rebuild(repos []finder.Repo, current map[string]search.RepoState) (Result, error) {
	if len(repos) == 0 {
		return Result{}, nil
	}
	unlock, err := syncer.Lock(b.IndexDir)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	plan := make([]planned, len(repos))
	for i, repo := range repos {
		fp, ok := current[repo.Path]
		plan[i] = planned{repo: repo, fp: fp, known: ok}
	}
	return b.each(plan), nil
}

// probe fingerprints repos, probeWorkers at a time, and plans the ones git
// can fingerprint, in repos order. Beside them it returns the ones git
// refused (search.RefusalOf), each with its HEAD files read before git ran.
func probe(repos []finder.Repo) ([]planned, []Refused) {
	probed := make([]planned, len(repos))
	refused := make([]Refused, len(repos))
	var g errgroup.Group
	g.SetLimit(probeWorkers)
	for i, repo := range repos {
		g.Go(func() error {
			head := finder.ReadHead(repo.Path)
			fp, err := search.Fingerprint(repo.Path)
			probed[i] = planned{repo: repo, fp: fp, known: err == nil}
			if r, ok := search.RefusalOf(head, err); ok {
				refused[i] = Refused{Repo: repo, Refusal: r}
			}
			return nil
		})
	}
	_ = g.Wait() // no probe returns an error
	return slices.DeleteFunc(probed, func(p planned) bool { return !p.known }),
		slices.DeleteFunc(refused, func(r Refused) bool { return r.Repo.Path == "" })
}

// Remember records in state.json the refusals of repos git refused to
// fingerprint, and returns the ones that are news: state held no refusal of
// the repo, or one with another reason. A repo another writer recorded
// meanwhile is left alone. The caller holds the sync lock, and the state is
// reloaded under it, so only these repos' refusals change; it is saved only
// when one did. No refusals writes nothing.
func Remember(indexDir string, refused []Refused) ([]Refused, error) {
	if len(refused) == 0 {
		return nil, nil
	}
	state, err := search.LoadState(indexDir)
	if err != nil {
		return nil, err
	}
	var news []Refused
	changed := false
	for _, r := range refused {
		if _, ok := state.GetRepo(r.Repo.Path); ok {
			continue
		}
		c, n := state.Refuse(r.Repo.Path, r.Refusal)
		changed = changed || c
		if n {
			news = append(news, r)
		}
	}
	if !changed {
		return news, nil
	}
	if err := state.Save(indexDir); err != nil {
		return news, fmt.Errorf("failed to save index state: %w", err)
	}
	return news, nil
}

// each builds the planned repos one at a time, going on past a repo that
// fails, and records the built ones in state.json in batches, so a build
// cut short keeps every batch it saved. The last batch is saved when each
// returns, a panic included. A repo whose fingerprint was not known before
// is recorded with one probed right after it built. The caller holds the
// sync lock.
func (b Builder) each(plan []planned) (res Result) {
	if len(plan) == 0 {
		return res
	}
	build := b.BuildRepo
	if build == nil {
		build = search.IndexRepo
	}
	if b.Announce != nil {
		b.Announce(len(plan))
	}
	rec := b.recorder()
	defer func() {
		if err := rec.flush(); err != nil && res.Record == nil {
			res.Record = err
		}
	}()
	for i, p := range plan {
		if err := build(b.IndexDir, p.repo, b.HiddenDirs); err != nil {
			res.Failed = append(res.Failed, err)
			continue
		}
		res.Built = append(res.Built, p.repo)
		if b.Progress != nil {
			b.Progress(i, len(plan), p.repo)
		}
		fp, ok := p.fp, p.known
		if !ok {
			probed, err := search.Fingerprint(p.repo.Path)
			fp, ok = probed, err == nil
		}
		if !ok {
			continue
		}
		if err := rec.add(p.repo, fp); err != nil && res.Record == nil {
			res.Record = err
		}
	}
	return res
}

// recorder holds the fingerprints of repos that built until it saves them
// to state.json, as one batch.
type recorder struct {
	indexDir string
	every    int
	interval time.Duration
	last     time.Time
	repos    []finder.Repo
	fps      map[string]search.RepoState
}

// recorder starts the batches of one build.
func (b Builder) recorder() *recorder {
	return &recorder{
		indexDir: b.IndexDir,
		every:    cmp.Or(b.RecordEvery, recordEvery),
		interval: cmp.Or(b.RecordInterval, recordInterval),
		last:     time.Now(),
		fps:      make(map[string]search.RepoState),
	}
}

// add holds repo's fingerprint and saves the batch once it is due.
func (r *recorder) add(repo finder.Repo, fp search.RepoState) error {
	r.repos = append(r.repos, repo)
	r.fps[repo.Path] = fp
	if len(r.repos) < r.every && time.Since(r.last) < r.interval {
		return nil
	}
	return r.flush()
}

// flush saves the batch. A batch that fails to save is kept, so the next
// flush tries it again.
func (r *recorder) flush() error {
	if len(r.repos) == 0 {
		return nil
	}
	r.last = time.Now()
	err := Record(r.indexDir, r.repos, func(repo finder.Repo) (search.RepoState, bool) {
		fp, ok := r.fps[repo.Path]
		return fp, ok
	})
	if err != nil {
		return err
	}
	r.repos = r.repos[:0]
	clear(r.fps)
	return nil
}

// Record records in state.json the fingerprints of repos, whose shards were
// just written; a repo fingerprint has no value for keeps its old entry.
// The caller holds the sync lock, and the state is reloaded under it:
// another writer may have saved state.json since the caller loaded it, and
// only these repos' entries may change. No repos writes nothing.
func Record(
	indexDir string,
	repos []finder.Repo,
	fingerprint func(finder.Repo) (search.RepoState, bool),
) error {
	if len(repos) == 0 {
		return nil
	}
	state, err := search.LoadState(indexDir)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, repo := range repos {
		fp, ok := fingerprint(repo)
		if !ok {
			continue
		}
		fp.IndexedAt = now
		state.SetRepo(repo.Path, fp)
	}
	if err := state.Save(indexDir); err != nil {
		return fmt.Errorf("failed to save index state: %w", err)
	}
	return nil
}
