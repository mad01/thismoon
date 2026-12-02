package indexbuild_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/indexbuild"
	"github.com/mad01/thismoon/services/csl/internal/indexbuild/indexbuildtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/search/gittest"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// TestScope pins the repos a call checks and builds to the zoekt repo:
// filter its search applies: a case-insensitive regex, where an anchored
// name finds the one repo and not the repos that share its prefix.
func TestScope(t *testing.T) {
	repos := []finder.Repo{
		{Name: "mad01/thismoon"},
		{Name: "mad01/thismoon-arcade"},
		{Name: "mad01/dotfiles"},
	}
	tests := []struct {
		expr string
		want []string
	}{
		{"", []string{"mad01/thismoon", "mad01/thismoon-arcade", "mad01/dotfiles"}},
		{"^mad01/thismoon$", []string{"mad01/thismoon"}},
		{"thismoon", []string{"mad01/thismoon", "mad01/thismoon-arcade"}},
		{"THISMOON", []string{"mad01/thismoon", "mad01/thismoon-arcade"}},
		{"dotfiles|arcade", []string{"mad01/thismoon-arcade", "mad01/dotfiles"}},
		{"^MAD01/THISMOON$", []string{"mad01/thismoon"}},
		{"^other/", nil},
	}
	for _, tc := range tests {
		got, err := indexbuild.Scope(repos, tc.expr)
		if err != nil {
			t.Fatalf("Scope(%q) error: %v", tc.expr, err)
		}
		if got := names(got); !slices.Equal(got, tc.want) {
			t.Errorf("Scope(%q) = %q, want %q", tc.expr, got, tc.want)
		}
	}
	if _, err := indexbuild.Scope(repos, "("); err == nil {
		t.Error(`Scope("(") = nil error, want the regex error`)
	}
}

// TestMissing_LeavesOutARepoWithNoCommits: the repos of a scope that
// state.json has no entry for are missing, except a repo with no commits,
// which git cannot fingerprint and no build could record. Finding them runs
// no git.
func TestMissing_LeavesOutARepoWithNoCommits(t *testing.T) {
	fleet := indexbuildtest.New(t)
	empty := fleet.EmptyRepo(t)
	fleet.Index(t, "acme/alpha")
	gitCalls := fleet.FakeGit(t)

	state, err := search.LoadState(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	got := names(indexbuild.Missing(state, append(slices.Clone(fleet.Repos), empty)))
	if want := []string{"acme/beta", "acme/gamma"}; !slices.Equal(got, want) {
		t.Errorf("Missing = %q, want %q", got, want)
	}
	if calls := gitCalls(); len(calls) != 0 {
		t.Errorf("Missing ran git %d time(s): %q", len(calls), calls)
	}
}

// TestMissing_FirstCommitMakesARepoMissing: a repo with no commits is not
// missing until its first commit; then it is, and a build records it like
// any other.
func TestMissing_FirstCommitMakesARepoMissing(t *testing.T) {
	fleet := indexbuildtest.New(t)
	fleet.Index(t, indexbuildtest.Names...)
	empty := fleet.EmptyRepo(t)
	scope := []finder.Repo{empty}
	missing := func() []string {
		state, err := search.LoadState(fleet.IndexDir)
		if err != nil {
			t.Fatal(err)
		}
		return names(indexbuild.Missing(state, scope))
	}

	if got := missing(); len(got) != 0 {
		t.Fatalf("Missing before the first commit = %q, want none", got)
	}
	indexbuildtest.FirstCommit(t, empty)
	if got := missing(); !slices.Equal(got, []string{"acme/empty"}) {
		t.Fatalf("Missing after the first commit = %q, want acme/empty", got)
	}
	res, err := indexbuild.Builder{IndexDir: fleet.IndexDir}.Build(scope)
	if err != nil || !slices.Equal(names(res.Built), []string{"acme/empty"}) {
		t.Fatalf("Build = %+v, %v; want acme/empty built", res, err)
	}
	if got := missing(); len(got) != 0 {
		t.Errorf("Missing after the build = %q, want none", got)
	}
}

// TestMissingNote words the note: the count, up to three names in name
// order and how many more, and the command; nothing when none is missing.
func TestMissingNote(t *testing.T) {
	repos := func(names ...string) []finder.Repo {
		var out []finder.Repo
		for _, n := range names {
			out = append(out, finder.Repo{Name: n})
		}
		return out
	}
	tests := []struct {
		missing []finder.Repo
		want    string
	}{
		{nil, ""},
		{repos("acme/gamma", "acme/beta"),
			"2 repo(s) in scope are not in the search index yet and are left out " +
				"(acme/beta, acme/gamma); run 'csl index' to index them"},
		{repos("e/e", "d/d", "c/c", "b/b", "a/a"),
			"5 repo(s) in scope are not in the search index yet and are left out " +
				"(a/a, b/b, c/c and 2 more); run 'csl index' to index them"},
	}
	for _, tc := range tests {
		if got := indexbuild.MissingNote(tc.missing); got != tc.want {
			t.Errorf("MissingNote(%q) = %q, want %q", names(tc.missing), got, tc.want)
		}
	}
}

// TestBuild_LockHeldCostsNoGit: while another writer holds the sync lock,
// Build runs no git, writes no shard and fails with ErrLocked; once it is
// free, Build writes, records, announces, and lets go of the lock.
func TestBuild_LockHeldCostsNoGit(t *testing.T) {
	fleet := indexbuildtest.New(t)
	gitCalls := fleet.FakeGit(t)
	announced := 0
	b := indexbuild.Builder{IndexDir: fleet.IndexDir, Announce: func(n int) { announced = n }}

	unlock, err := syncer.Lock(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Build(fleet.Repos)
	unlock()
	if !errors.Is(err, syncer.ErrLocked) || len(res.Built) != 0 || announced != 0 {
		t.Fatalf("Build under a held lock = %+v, %v, announced %d; want ErrLocked and nothing",
			res, err, announced)
	}
	if calls := gitCalls(); len(calls) != 0 {
		t.Errorf("Build under a held lock ran git %d time(s): %q", len(calls), calls)
	}
	if n := shards(t, fleet.IndexDir); n != 0 {
		t.Errorf("%d shards written under a held lock, want none", n)
	}

	res, err = b.Build(fleet.Repos)
	if err != nil || !slices.Equal(names(res.Built), indexbuildtest.Names) || announced != 3 {
		t.Fatalf("Build = %+v, %v, announced %d; want every fleet repo", res, err, announced)
	}
	if got := indexbuildtest.Indexed(t, fleet.IndexDir); !slices.Equal(got, indexbuildtest.Names) {
		t.Errorf("state records %q, want %q", got, indexbuildtest.Names)
	}
	if syncer.Locked(fleet.IndexDir) {
		t.Error("lock still held after the build")
	}
}

// TestBuild_SkipsWhatAnotherWriterRecorded: two calls that found the same
// repos missing before either built do not build them twice. The second
// takes the lock after the first recorded them, reloads the state under
// it, and finds nothing left to build.
func TestBuild_SkipsWhatAnotherWriterRecorded(t *testing.T) {
	fleet := indexbuildtest.New(t)
	builds := countBuilds()
	b := indexbuild.Builder{IndexDir: fleet.IndexDir, BuildRepo: builds.build}

	if _, err := b.Build(fleet.Repos); err != nil {
		t.Fatal(err)
	}
	res, err := b.Build(fleet.Repos)
	if err != nil || len(res.Built) != 0 {
		t.Errorf("second Build = %+v, %v; want nothing built", res, err)
	}
	builds.wantOnce(t)
}

// recordedDuring builds the fleet with b and returns what state.json
// recorded as each repo began to build: what a process killed at that point
// leaves behind.
func recordedDuring(t *testing.T, fleet indexbuildtest.Fleet, b indexbuild.Builder) map[string][]string {
	t.Helper()
	seen := make(map[string][]string)
	b.IndexDir = fleet.IndexDir
	b.BuildRepo = func(dir string, repo finder.Repo, hidden []string) error {
		seen[repo.Name] = indexbuildtest.Indexed(t, dir)
		return search.IndexRepo(dir, repo, hidden)
	}
	if _, err := b.Build(fleet.Repos); err != nil {
		t.Fatal(err)
	}
	if got := indexbuildtest.Indexed(t, fleet.IndexDir); !slices.Equal(got, indexbuildtest.Names) {
		t.Errorf("state after the build records %q, want %q", got, indexbuildtest.Names)
	}
	return seen
}

// TestBuild_RecordsInBatches: a build saves state.json once per batch, not
// per repo, and a build cut short keeps every batch it saved. With batches
// of two, nothing is saved while acme/beta builds, and acme/alpha and
// acme/beta are while acme/gamma builds.
func TestBuild_RecordsInBatches(t *testing.T) {
	fleet := indexbuildtest.New(t)
	seen := recordedDuring(t, fleet, indexbuild.Builder{RecordEvery: 2, RecordInterval: time.Hour})
	if got := seen["acme/beta"]; len(got) != 0 {
		t.Errorf("state while acme/beta builds records %q, want nothing before the batch is full", got)
	}
	if got, want := seen["acme/gamma"], []string{"acme/alpha", "acme/beta"}; !slices.Equal(got, want) {
		t.Errorf("state while acme/gamma builds records %q, want the saved batch %q", got, want)
	}
}

// TestBuild_SavesABatchOnceItsTimeIsUp: a batch that is not full is saved
// once the interval since the last save ran out.
func TestBuild_SavesABatchOnceItsTimeIsUp(t *testing.T) {
	fleet := indexbuildtest.New(t)
	seen := recordedDuring(t, fleet, indexbuild.Builder{RecordEvery: 100, RecordInterval: time.Nanosecond})
	if got, want := seen["acme/beta"], []string{"acme/alpha"}; !slices.Equal(got, want) {
		t.Errorf("state while acme/beta builds records %q, want %q", got, want)
	}
}

// TestBuild_PanicSavesTheOpenBatch: a build that ends in a panic still
// saves the repos that built before it.
func TestBuild_PanicSavesTheOpenBatch(t *testing.T) {
	fleet := indexbuildtest.New(t)
	b := indexbuild.Builder{
		IndexDir:       fleet.IndexDir,
		RecordEvery:    100,
		RecordInterval: time.Hour,
		BuildRepo: func(dir string, repo finder.Repo, hidden []string) error {
			if repo.Name == "acme/gamma" {
				panic("build of acme/gamma blew up")
			}
			return search.IndexRepo(dir, repo, hidden)
		},
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Build did not panic")
			}
		}()
		_, _ = b.Build(fleet.Repos)
	}()
	if got, want := indexbuildtest.Indexed(t, fleet.IndexDir), []string{"acme/alpha", "acme/beta"}; !slices.Equal(got, want) {
		t.Errorf("state after the panic records %q, want %q", got, want)
	}
}

// TestBuild_FailedRepoStaysUnrecorded: a repo whose build fails does not
// stop the others; they are recorded and it is not, so the next build tries
// it again.
func TestBuild_FailedRepoStaysUnrecorded(t *testing.T) {
	fleet := indexbuildtest.New(t)
	b := indexbuild.Builder{
		IndexDir: fleet.IndexDir,
		BuildRepo: func(dir string, repo finder.Repo, hidden []string) error {
			if repo.Name == "acme/beta" {
				return errors.New("finish index for acme/beta: disk full")
			}
			return search.IndexRepo(dir, repo, hidden)
		},
	}
	res, err := b.Build(fleet.Repos)
	if err != nil || len(res.Failed) != 1 || len(res.Built) != 2 {
		t.Fatalf("Build = %+v, %v; want acme/beta failed and the others built", res, err)
	}
	if got, want := indexbuildtest.Indexed(t, fleet.IndexDir), []string{"acme/alpha", "acme/gamma"}; !slices.Equal(got, want) {
		t.Errorf("state records %q, want %q", got, want)
	}
}

// TestBuild_CountsOnlyWhatGitCanFingerprint: a missing repo git cannot
// fingerprint is not built, since no build could record it, and the count
// the build announces and its progress totals leave it out.
func TestBuild_CountsOnlyWhatGitCanFingerprint(t *testing.T) {
	fleet := indexbuildtest.New(t)
	dangling := danglingRepo(t, fleet)
	builds := countBuilds()
	announced := 0
	var totals []int
	b := indexbuild.Builder{
		IndexDir:  fleet.IndexDir,
		BuildRepo: builds.build,
		Announce:  func(n int) { announced = n },
		Progress:  func(_, total int, _ finder.Repo) { totals = append(totals, total) },
	}
	res, err := b.Build(append(slices.Clone(fleet.Repos), dangling))
	if err != nil || !slices.Equal(names(res.Built), indexbuildtest.Names) || len(res.Failed) != 0 {
		t.Fatalf("Build = %+v, %v; want the three fleet repos built and nothing failed", res, err)
	}
	if announced != 3 || !slices.Equal(totals, []int{3, 3, 3}) {
		t.Errorf("announced %d with progress totals %v, want 3 and [3 3 3]", announced, totals)
	}
	builds.wantOnce(t)
	if n := builds.total(); n != 3 {
		t.Errorf("%d builds, want 3: acme/dangling built", n)
	}
}

// TestBuild_RemembersWhatGitRefuses: a missing repo git refuses to
// fingerprint is not built; the build remembers the refusal in git's own
// words and reports it once. From then on the repo is not missing, so a
// later build has nothing to check and reports nothing.
func TestBuild_RemembersWhatGitRefuses(t *testing.T) {
	fleet := indexbuildtest.New(t)
	staged := fleet.RefusedRepo(t)
	scope := append(slices.Clone(fleet.Repos), staged)
	b := indexbuild.Builder{IndexDir: fleet.IndexDir}

	res, err := b.Build(scope)
	if err != nil || !slices.Equal(names(res.Built), indexbuildtest.Names) {
		t.Fatalf("Build = %+v, %v; want the three fleet repos built", res, err)
	}
	if len(res.Refused) != 1 || res.Refused[0].Repo.Name != "acme/staged" ||
		!strings.HasPrefix(res.Refused[0].Reason, "fatal: ") ||
		!strings.Contains(res.Refused[0].Reason, "unknown revision") {
		t.Fatalf("Refused = %+v, want acme/staged with git's first line", res.Refused)
	}
	state, err := search.LoadState(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := indexbuild.Missing(state, scope); len(got) != 0 {
		t.Errorf("Missing after the build = %q, want none", names(got))
	}
	a, ok := indexbuild.Absence(state, staged)
	if !ok || a.Status != indexbuild.StatusRefused || a.Reason != res.Refused[0].Reason {
		t.Errorf("Absence = %+v, %v; want git-refused with the reason reported", a, ok)
	}

	res, err = b.Build(scope)
	if err != nil || len(res.Built) != 0 || len(res.Refused) != 0 {
		t.Errorf("second Build = %+v, %v; want nothing built or reported", res, err)
	}
}

// TestMissing_RefusedRepoIsMissingOnceHEADMoves: a repo git refused stays
// out of Missing until its HEAD files move. Its first commit moves them, and
// the next build records it and drops the refusal.
func TestMissing_RefusedRepoIsMissingOnceHEADMoves(t *testing.T) {
	fleet := indexbuildtest.New(t)
	fleet.Index(t, indexbuildtest.Names...)
	staged := fleet.RefusedRepo(t)
	scope := []finder.Repo{staged}
	b := indexbuild.Builder{IndexDir: fleet.IndexDir}
	load := func() *search.IndexState {
		state, err := search.LoadState(fleet.IndexDir)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	if _, err := b.Build(scope); err != nil {
		t.Fatal(err)
	}
	if got := indexbuild.Missing(load(), scope); len(got) != 0 {
		t.Fatalf("Missing after git refused = %q, want none", names(got))
	}
	indexbuildtest.FirstCommit(t, staged)
	if got := names(indexbuild.Missing(load(), scope)); !slices.Equal(got, []string{"acme/staged"}) {
		t.Fatalf("Missing after the first commit = %q, want acme/staged", got)
	}
	res, err := b.Build(scope)
	if err != nil || !slices.Equal(names(res.Built), []string{"acme/staged"}) {
		t.Fatalf("Build = %+v, %v; want acme/staged built", res, err)
	}
	if r, ok := load().Refusal(staged.Path); ok {
		t.Errorf("refusal %+v kept after acme/staged recorded, want it dropped", r)
	}
}

// TestBuild_SaysWhenItChecksManyRepos: a build with more missing repos than
// one round of probes says how many it checks, once, before it says how
// many it builds; a build of a few says nothing before that.
func TestBuild_SaysWhenItChecksManyRepos(t *testing.T) {
	fleet := indexbuildtest.New(t)
	var heard []string
	b := indexbuild.Builder{
		IndexDir: fleet.IndexDir,
		Checking: func(n int) { heard = append(heard, fmt.Sprintf("checking %d", n)) },
		Announce: func(n int) { heard = append(heard, fmt.Sprintf("indexing %d", n)) },
	}
	if _, err := b.Build(fleet.Repos); err != nil {
		t.Fatal(err)
	}
	if want := []string{"indexing 3"}; !slices.Equal(heard, want) {
		t.Errorf("a build of 3 said %q, want %q", heard, want)
	}

	heard = nil
	scope := slices.Clone(fleet.Repos)
	for i := range 9 {
		dir := filepath.Join(fleet.Root, "acme", fmt.Sprintf("extra%d", i))
		worktreetest.Write(t, dir, "README.md", indexbuildtest.Marker+"\n")
		worktreetest.Git(t, dir, "init", "-q", "-b", "main")
		worktreetest.Git(t, dir, "add", "README.md")
		worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
		scope = append(scope, finder.Repo{Name: fmt.Sprintf("acme/extra%d", i), Path: dir})
	}
	if _, err := b.Build(scope); err != nil {
		t.Fatal(err)
	}
	if want := []string{"checking 9", "indexing 9"}; !slices.Equal(heard, want) {
		t.Errorf("a build of 9 said %q, want %q", heard, want)
	}
}

// danglingRepo adds acme/dangling under the fleet's root and returns it:
// its branch names an object it does not hold, so its git files show a
// commit and it is missing, but git status fails on it, so git cannot
// fingerprint it.
func danglingRepo(t *testing.T, fleet indexbuildtest.Fleet) finder.Repo {
	t.Helper()
	dir := filepath.Join(fleet.Root, "acme", "dangling")
	worktreetest.Write(t, dir, "README.md", indexbuildtest.Marker+"\n")
	worktreetest.Git(t, dir, "init", "-q", "-b", "main")
	worktreetest.Write(t, dir, filepath.Join(".git", "refs", "heads", "main"),
		"0123456789abcdef0123456789abcdef01234567\n")
	repo := finder.Repo{Name: "acme/dangling", Path: dir}
	if !finder.HasCommit(dir) {
		t.Fatal("acme/dangling shows no commit; the test needs one")
	}
	if _, err := search.Fingerprint(dir); err == nil {
		t.Fatal("git fingerprints acme/dangling; the test needs it not to")
	}
	return repo
}

// buildCounter counts the builds of each repo.
type buildCounter struct {
	mu sync.Mutex
	n  map[string]int
}

func countBuilds() *buildCounter { return &buildCounter{n: map[string]int{}} }

func (c *buildCounter) build(dir string, repo finder.Repo, hidden []string) error {
	c.mu.Lock()
	c.n[repo.Name]++
	c.mu.Unlock()
	return search.IndexRepo(dir, repo, hidden)
}

// total counts every build.
func (c *buildCounter) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.n {
		n += v
	}
	return n
}

// wantOnce fails the test unless every fleet repo built exactly once.
func (c *buildCounter) wantOnce(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range indexbuildtest.Names {
		if c.n[name] != 1 {
			t.Errorf("%s built %d times, want once", name, c.n[name])
		}
	}
}

func names(repos []finder.Repo) []string {
	var out []string
	for _, r := range repos {
		out = append(out, r.Name)
	}
	return out
}

// shards counts the .zoekt files in indexDir.
func shards(t *testing.T, indexDir string) int {
	t.Helper()
	entries, err := os.ReadDir(indexDir)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".zoekt") {
			n++
		}
	}
	return n
}

// TestBuild_HungGitIsKilledAndNotRemembered: a git that hangs while Build
// fingerprints under the sync lock is killed at the git timeout, and asked
// nothing more of that repo. Build then lets go of the lock without an
// error, and neither builds nor remembers those repos: they stay missing,
// not refused, so the next call with a git that answers builds them.
func TestBuild_HungGitIsKilledAndNotRemembered(t *testing.T) {
	fleet := indexbuildtest.New(t)
	answering := os.Getenv("PATH")
	var dirs []string
	for _, repo := range fleet.Repos {
		dirs = append(dirs, repo.Path)
	}
	calls := gittest.HangIn(t, dirs...)
	t.Cleanup(search.SetGitTimeout(300 * time.Millisecond))
	b := indexbuild.Builder{IndexDir: fleet.IndexDir}

	type outcome struct {
		res indexbuild.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := b.Build(fleet.Repos)
		done <- outcome{res, err}
	}()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Build still runs 30s after the git timeout")
	}
	if got.err != nil || len(got.res.Built)+len(got.res.Failed)+len(got.res.Refused) != 0 {
		t.Fatalf(
			"Build with a hung git = %+v, %v; want nothing built, failed or refused",
			got.res,
			got.err,
		)
	}
	if syncer.Locked(fleet.IndexDir) {
		t.Error("the sync lock is still held after the build")
	}
	state, err := search.LoadState(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range fleet.Repos {
		if a, ok := indexbuild.Absence(state, repo); !ok || a.Status != indexbuild.StatusMissing {
			t.Errorf("%s after the timeout: %+v, %v; want missing", repo.Name, a, ok)
		}
		pids := calls.PIDs(repo.Path)
		if len(pids) != 1 {
			t.Errorf("git ran %d times in %s, want once", len(pids), repo.Name)
		}
		for _, pid := range pids {
			indexbuildtest.Eventually(t, "git "+strconv.Itoa(pid)+" killed", func() bool {
				return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
			})
		}
	}

	t.Setenv("PATH", answering)
	res, err := b.Build(fleet.Repos)
	if err != nil || !slices.Equal(names(res.Built), indexbuildtest.Names) {
		t.Errorf("Build once git answers = %+v, %v; want every fleet repo", res, err)
	}
}
