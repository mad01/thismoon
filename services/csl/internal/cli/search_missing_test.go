package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/indexbuild/indexbuildtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// fleetMarker is the word the README of every fleet repo holds.
const fleetMarker = indexbuildtest.Marker

// fleetRepos are the fleet's repos by the names csl gives them, sorted.
var fleetRepos = indexbuildtest.Names

// missingFleet lays out the shared fleet (indexbuildtest.New) with an empty
// index and the search and count flags at their defaults. It returns the
// index directory and the directory the repos sit under, by their names.
func missingFleet(t *testing.T) (indexDir, root string) {
	t.Helper()
	keepSearchFlags(t)
	keepCountFlags(t)
	fleet := indexbuildtest.New(t)
	return fleet.IndexDir, fleet.Root
}

// noDaemon keeps runSearch off the daemon, as on a machine where it cannot
// start, so no test forks its own binary as the daemon.
func noDaemon(string, string) error { return daemon.ErrDaemonNotRunning }

// pingDaemon lets runSearch use a daemon the test started, and never start
// one.
func pingDaemon(_, socketPath string) error { return daemon.Ping(socketPath) }

// useDaemon swaps how runSearch reaches the daemon for the rest of the test.
func useDaemon(t *testing.T, ensure func(indexDir, socketPath string) error) {
	t.Helper()
	prev := ensureDaemon
	t.Cleanup(func() { ensureDaemon = prev })
	ensureDaemon = ensure
}

// fleetSearch runs csl search for fleetMarker with the flags as set and
// returns the repos of the files it printed, sorted, and stderr.
func fleetSearch(t *testing.T) ([]string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if err := runSearch(cmd, []string{fleetMarker}); err != nil {
		t.Fatalf("csl search %s: %v\nstderr:\n%s", fleetMarker, err, stderr.String())
	}
	var repos []string
	for _, line := range sortedLines(stdout.String()) {
		if line != "no matches" {
			repos = append(repos, path.Dir(line))
		}
	}
	return repos, stderr.String()
}

// indexedRepos returns the names of the repos state.json records, sorted.
func indexedRepos(t *testing.T, indexDir string) []string {
	t.Helper()
	return indexbuildtest.Indexed(t, indexDir)
}

// TestRunSearch_PlainSearchBuildsWhatANarrowedOneLeftOut: on an empty index
// with no daemon, a first search narrowed by --repo or --docs builds its own
// repo only, and the plain search after it builds the rest before it
// answers, so it covers every repo.
func TestRunSearch_PlainSearchBuildsWhatANarrowedOneLeftOut(t *testing.T) {
	narrowings := map[string]func(){
		"repo": func() { searchRepoFlag = "alpha" },
		"docs": func() { searchDocsFlag = true },
	}
	for name, narrow := range narrowings {
		t.Run(name, func(t *testing.T) {
			indexDir, _ := missingFleet(t)
			useDaemon(t, noDaemon)
			narrowed := []string{"acme/alpha"}

			narrow()
			got, _ := fleetSearch(t)
			if !slices.Equal(got, narrowed) {
				t.Errorf("narrowed search printed %q, want %q", got, narrowed)
			}
			if got := indexedRepos(t, indexDir); !slices.Equal(got, narrowed) {
				t.Errorf("index after the narrowed search holds %q, want only %q", got, narrowed)
			}

			searchRepoFlag, searchDocsFlag = "", false
			got, stderr := fleetSearch(t)
			if !slices.Equal(got, fleetRepos) {
				t.Errorf("plain search printed %q, want %q\nstderr:\n%s", got, fleetRepos, stderr)
			}
			if !strings.Contains(stderr, "Indexing 2 repo(s)") {
				t.Errorf("plain search does not say it builds the 2 missing repos:\n%s", stderr)
			}
			if got := indexedRepos(t, indexDir); !slices.Equal(got, fleetRepos) {
				t.Errorf("index after the plain search holds %q, want %q", got, fleetRepos)
			}
		})
	}
}

// TestRunSearch_DaemonPlainSearchBuildsMissingRepos: with the daemon up, the
// plain search after a narrowed first one still builds the repos the index
// never held, in-process, and once its watcher loads the new shards the
// daemon serves the search after that over every repo.
func TestRunSearch_DaemonPlainSearchBuildsMissingRepos(t *testing.T) {
	indexDir, _ := missingFleet(t)
	useDaemon(t, noDaemon)
	searchRepoFlag = "alpha"
	if got, _ := fleetSearch(t); !slices.Equal(got, []string{"acme/alpha"}) {
		t.Fatalf("narrowed search printed %q, want acme/alpha", got)
	}

	logPath := indexbuildtest.StartDaemon(t, indexDir)
	useDaemon(t, pingDaemon)
	searchRepoFlag = ""
	got, stderr := fleetSearch(t)
	if !slices.Equal(got, fleetRepos) {
		t.Errorf("plain search printed %q, want %q\nstderr:\n%s", got, fleetRepos, stderr)
	}
	if got := indexedRepos(t, indexDir); !slices.Equal(got, fleetRepos) {
		t.Errorf("index after the plain search holds %q, want %q", got, fleetRepos)
	}

	const want = "matches=3"
	for deadline := time.Now().Add(10 * time.Second); ; {
		got, stderr = fleetSearch(t)
		if strings.Contains(stderr, "Indexing") || strings.Contains(stderr, "falling back") {
			t.Fatalf("search with every repo indexed did not go to the daemon:\n%s", stderr)
		}
		if slices.Equal(got, fleetRepos) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon still serves %q after 10s, want %q", got, fleetRepos)
		}
		time.Sleep(50 * time.Millisecond)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), want) {
		t.Errorf("daemon log has no search with %s:\n%s", want, logged)
	}
}

// swapBuildRepo swaps how a search-time build writes one repo's shards for
// the rest of the test.
func swapBuildRepo(t *testing.T, build func(indexDir string, repo finder.Repo, hiddenDirs []string) error) {
	t.Helper()
	prev := buildRepo
	t.Cleanup(func() { buildRepo = prev })
	buildRepo = build
}

// TestRunSearch_HeldLockAnswersThroughTheDaemon: while another writer holds
// the sync lock, a search with repos the index never held builds nothing,
// says in one line how many it leaves out, and the daemon answers from the
// repos the index holds.
func TestRunSearch_HeldLockAnswersThroughTheDaemon(t *testing.T) {
	indexDir, _ := missingFleet(t)
	useDaemon(t, noDaemon)
	alpha := []string{"acme/alpha"}
	searchRepoFlag = "alpha"
	if got, _ := fleetSearch(t); !slices.Equal(got, alpha) {
		t.Fatalf("narrowed search printed %q, want %q", got, alpha)
	}

	logPath := indexbuildtest.StartDaemon(t, indexDir)
	useDaemon(t, pingDaemon)
	unlock, err := syncer.Lock(indexDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)

	searchRepoFlag = ""
	got, stderr := fleetSearch(t)
	if !slices.Equal(got, alpha) {
		t.Errorf("search printed %q, want %q\nstderr:\n%s", got, alpha, stderr)
	}
	if lines := sortedLines(stderr); len(lines) != 1 ||
		!strings.HasPrefix(lines[0], "2 repo(s) not indexed yet") {
		t.Errorf("stderr = %q, want one line saying 2 repos are not indexed yet", stderr)
	}
	if got := indexedRepos(t, indexDir); !slices.Equal(got, alpha) {
		t.Errorf("index after the search holds %q, want only %q", got, alpha)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "matches=1") {
		t.Errorf("daemon log has no search with matches=1:\n%s", logged)
	}
}

// TestRunSearch_BuildKeepsStateAnotherWriterSaved: a search records the
// repos it built in the state.json on disk, not the copy it loaded before
// the build, so an entry another writer saved in between survives. The
// build of acme/alpha stands in for that window and saves an entry for
// acme/beta as csl index --repo would.
func TestRunSearch_BuildKeepsStateAnotherWriterSaved(t *testing.T) {
	indexDir, root := missingFleet(t)
	useDaemon(t, noDaemon)
	betaPath := filepath.Join(root, "acme", "beta")
	swapBuildRepo(t, func(dir string, repo finder.Repo, hiddenDirs []string) error {
		state, err := search.LoadState(dir)
		if err != nil {
			return err
		}
		state.SetRepo(betaPath, search.RepoState{Fingerprint: "saved by another writer"})
		if err := state.Save(dir); err != nil {
			return err
		}
		return search.IndexRepo(dir, repo, hiddenDirs)
	})

	searchRepoFlag = "alpha"
	if got, _ := fleetSearch(t); !slices.Equal(got, []string{"acme/alpha"}) {
		t.Fatalf("narrowed search printed %q, want acme/alpha", got)
	}
	want := []string{"acme/alpha", "acme/beta"}
	if got := indexedRepos(t, indexDir); !slices.Equal(got, want) {
		t.Errorf("index after the search holds %q, want %q", got, want)
	}
}

// TestRunSearchAndCount_RepoWithNoCommitsCostsNothing: a repo with no
// commits under the configured dirs, which git cannot fingerprint, is not
// built, counted as missing or announced. The first search on an empty
// index builds and announces the three fleet repos only. The search and
// the count after it find nothing missing, so while another writer holds
// the sync lock they run no git and say nothing about indexing.
func TestRunSearchAndCount_RepoWithNoCommitsCostsNothing(t *testing.T) {
	keepSearchFlags(t)
	keepCountFlags(t)
	keepCountInProcess(t)
	fleet := indexbuildtest.New(t)
	fleet.EmptyRepo(t)
	useDaemon(t, noDaemon)

	got, stderr := fleetSearch(t)
	if !slices.Equal(got, fleetRepos) || !strings.Contains(stderr, "Indexing 3 repo(s)") {
		t.Errorf("first search printed %q, want %q built and announced as 3\nstderr:\n%s", got, fleetRepos, stderr)
	}
	if got := indexedRepos(t, fleet.IndexDir); !slices.Equal(got, fleetRepos) {
		t.Errorf("index after the first search holds %q, want %q", got, fleetRepos)
	}

	indexbuildtest.StartDaemon(t, fleet.IndexDir)
	useDaemon(t, pingDaemon)
	unlock, err := syncer.Lock(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	gitCalls := fleet.FakeGit(t)

	got, stderr = fleetSearch(t)
	if !slices.Equal(got, fleetRepos) || stderr != "" {
		t.Errorf("second search printed %q with stderr %q, want %q and nothing on stderr", got, stderr, fleetRepos)
	}
	stdout, stderr := fleetCount(t)
	if stdout != "3\n" || stderr != "" {
		t.Errorf("count = %q with stderr %q, want 3 and nothing on stderr", stdout, stderr)
	}
	if calls := gitCalls(); len(calls) != 0 {
		t.Errorf("search and count ran git %d time(s): %q", len(calls), calls)
	}
}

// TestFirstCommit_PickedUpByCSLSearchAndIndex: a repo with no commits shows
// as no-commits in csl index --status and is left alone. After its first
// commit it is missing, and the next csl search builds and records it before
// it answers; csl index, run instead, records it too.
func TestFirstCommit_PickedUpByCSLSearchAndIndex(t *testing.T) {
	for _, path := range []string{"search", "index"} {
		t.Run(path, func(t *testing.T) {
			keepSearchFlags(t)
			keepCountFlags(t)
			fleet := indexbuildtest.New(t)
			fleet.Index(t, fleetRepos...)
			empty := fleet.EmptyRepo(t)
			useDaemon(t, noDaemon)

			if got := indexStatuses(t)["acme/empty"]; got != "no-commits" {
				t.Errorf("status before the first commit = %q, want no-commits", got)
			}
			indexbuildtest.FirstCommit(t, empty)
			if got := indexStatuses(t)["acme/empty"]; got != "missing" {
				t.Errorf("status after the first commit = %q, want missing", got)
			}

			withEmpty := []string{"acme/alpha", "acme/beta", "acme/empty", "acme/gamma"}
			if path == "search" {
				got, stderr := fleetSearch(t)
				if !slices.Equal(got, withEmpty) || !strings.Contains(stderr, "Indexing 1 repo(s)") {
					t.Errorf("search printed %q, want %q with acme/empty built\nstderr:\n%s", got, withEmpty, stderr)
				}
			} else if _, err := runCLI(t, "index"); err != nil {
				t.Fatalf("csl index: %v", err)
			}
			if got := indexedRepos(t, fleet.IndexDir); !slices.Equal(got, withEmpty) {
				t.Errorf("index after csl %s holds %q, want %q", path, got, withEmpty)
			}
			if got := indexStatuses(t)["acme/empty"]; got != "fresh" {
				t.Errorf("status after csl %s = %q, want fresh", path, got)
			}
		})
	}
}

// indexStatuses runs csl index --status --json and returns each repo's
// status by name.
func indexStatuses(t *testing.T) map[string]string {
	t.Helper()
	statuses := make(map[string]string)
	for name, it := range indexStatusItems(t) {
		statuses[name] = it.Status
	}
	return statuses
}

// indexStatusItems runs csl index --status --json and returns each repo's
// item by name.
func indexStatusItems(t *testing.T) map[string]indexStatusJSON {
	t.Helper()
	out := indexStatusOut(t, "--json")
	var items []indexStatusJSON
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	byName := make(map[string]indexStatusJSON, len(items))
	for _, it := range items {
		byName[it.Repo] = it
	}
	return byName
}

// indexStatusOut runs csl index --status with args and returns its stdout.
func indexStatusOut(t *testing.T, args ...string) string {
	t.Helper()
	t.Cleanup(func() { indexStatusFlag, indexJSONFlag = false, false })
	out, err := runCLI(t, append([]string{"index", "--status"}, args...)...)
	indexStatusFlag, indexJSONFlag = false, false
	if err != nil {
		t.Fatalf("csl index --status %q: %v", args, err)
	}
	return out
}

// TestRunSearchAndCount_GitRefusedRepoIsNamedOnce: a repo git refuses to
// fingerprint is named on stderr once, by the first search that meets it,
// in one line with git's own words and csl index. The search and the count
// after it find nothing missing, so while another writer holds the sync
// lock they run no git and print nothing.
func TestRunSearchAndCount_GitRefusedRepoIsNamedOnce(t *testing.T) {
	keepSearchFlags(t)
	keepCountFlags(t)
	keepCountInProcess(t)
	fleet := indexbuildtest.New(t)
	fleet.RefusedRepo(t)
	useDaemon(t, noDaemon)

	got, stderr := fleetSearch(t)
	if !slices.Equal(got, fleetRepos) || !strings.Contains(stderr, "Indexing 3 repo(s)") {
		t.Errorf("first search printed %q, want %q built and announced as 3\nstderr:\n%s", got, fleetRepos, stderr)
	}
	var named []string
	for _, line := range sortedLines(stderr) {
		if strings.Contains(line, "acme/staged") {
			named = append(named, line)
		}
	}
	if len(named) != 1 || !strings.HasPrefix(named[0], "git refused acme/staged (fatal: ") ||
		!strings.Contains(named[0], "unknown revision") || !strings.Contains(named[0], "'csl index'") {
		t.Errorf("stderr = %q, want one line naming acme/staged, git's words and csl index", stderr)
	}

	indexbuildtest.StartDaemon(t, fleet.IndexDir)
	useDaemon(t, pingDaemon)
	unlock, err := syncer.Lock(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	gitCalls := fleet.FakeGit(t)

	got, stderr = fleetSearch(t)
	if !slices.Equal(got, fleetRepos) || stderr != "" {
		t.Errorf("second search printed %q with stderr %q, want %q and nothing on stderr", got, stderr, fleetRepos)
	}
	stdout, stderr := fleetCount(t)
	if stdout != "3\n" || stderr != "" {
		t.Errorf("count = %q with stderr %q, want 3 and nothing on stderr", stdout, stderr)
	}
	if calls := gitCalls(); len(calls) != 0 {
		t.Errorf("search and count ran git %d time(s): %q", len(calls), calls)
	}
}

// TestIndex_RetriesWhatGitRefusedAndForgetsIt: after a fix that moves none
// of a refused repo's HEAD files, as a fixed owner does, csl search still
// skips it without a word. csl index --status names it git-refused with
// git's reason while git refuses it, and missing once git reads it; csl
// index tries it again, records it and drops the refusal.
func TestIndex_RetriesWhatGitRefusedAndForgetsIt(t *testing.T) {
	keepSearchFlags(t)
	keepCountFlags(t)
	fleet := indexbuildtest.New(t)
	fleet.Index(t, fleetRepos...)
	unread, fix := fleet.UnreadableRepo(t)
	indexbuildtest.StartDaemon(t, fleet.IndexDir)
	useDaemon(t, pingDaemon)
	const reason = "fatal: bad object HEAD"

	if _, stderr := fleetSearch(t); !strings.Contains(stderr, "git refused acme/unread ("+reason+")") {
		t.Fatalf("first search stderr = %q, want a line naming acme/unread and %q", stderr, reason)
	}
	if got := indexStatusItems(t)["acme/unread"]; got.Status != "git-refused" || got.Reason != reason {
		t.Errorf("--status --json = %+v, want git-refused with %q", got, reason)
	}
	table := indexStatusOut(t)
	if !strings.Contains(table, "git-refused") || !strings.Contains(table, "\n  git: "+reason+"\n") {
		t.Errorf("--status table lacks git-refused and the reason line:\n%s", table)
	}

	fix()
	if _, stderr := fleetSearch(t); stderr != "" {
		t.Errorf("search after the fix printed %q, want nothing: no HEAD file moved", stderr)
	}
	if slices.Contains(indexedRepos(t, fleet.IndexDir), "acme/unread") {
		t.Fatal("a search recorded acme/unread, want it left to csl index")
	}
	if got := indexStatuses(t)["acme/unread"]; got != "missing" {
		t.Errorf("status once git reads it = %q, want missing", got)
	}

	if _, err := runCLI(t, "index"); err != nil {
		t.Fatalf("csl index: %v", err)
	}
	if !slices.Contains(indexedRepos(t, fleet.IndexDir), "acme/unread") {
		t.Error("csl index did not record acme/unread")
	}
	state, err := search.LoadState(fleet.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := state.Refusal(unread.Path); ok {
		t.Errorf("refusal %+v kept after csl index recorded acme/unread", r)
	}
	if got := indexStatuses(t)["acme/unread"]; got != "fresh" {
		t.Errorf("status after csl index = %q, want fresh", got)
	}
}

// TestRunSearch_FailedBuildLeavesOutOneRepo: a repo whose build fails is
// left out of the search, named in one stderr line that points at csl
// index, and left unrecorded; the repos after it still build, are recorded,
// and answer. The next search builds the failed repo again.
func TestRunSearch_FailedBuildLeavesOutOneRepo(t *testing.T) {
	indexDir, _ := missingFleet(t)
	useDaemon(t, noDaemon)
	swapBuildRepo(t, func(dir string, repo finder.Repo, hiddenDirs []string) error {
		if repo.Name == "acme/beta" {
			return errors.New("finish index for acme/beta: disk full")
		}
		return search.IndexRepo(dir, repo, hiddenDirs)
	})

	built := []string{"acme/alpha", "acme/gamma"}
	got, stderr := fleetSearch(t)
	if !slices.Equal(got, built) {
		t.Errorf("search printed %q, want %q\nstderr:\n%s", got, built, stderr)
	}
	var failures []string
	for _, line := range sortedLines(stderr) {
		if strings.Contains(line, "acme/beta: disk full") {
			failures = append(failures, line)
		}
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "could not index 1 of 3 repo(s)") ||
		!strings.Contains(failures[0], "csl index") {
		t.Errorf("stderr = %q, want one line naming the failure and csl index", stderr)
	}
	if got := indexedRepos(t, indexDir); !slices.Equal(got, built) {
		t.Errorf("index after the search holds %q, want %q", got, built)
	}

	buildRepo = search.IndexRepo
	got, stderr = fleetSearch(t)
	if !slices.Equal(got, fleetRepos) {
		t.Errorf("next search printed %q, want %q\nstderr:\n%s", got, fleetRepos, stderr)
	}
	if !strings.Contains(stderr, "Indexing 1 repo(s)") {
		t.Errorf("next search does not build the failed repo again:\n%s", stderr)
	}
}
