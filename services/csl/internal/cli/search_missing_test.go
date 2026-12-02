package cli

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// fleetMarker is the word the README of every fleet repo holds.
const fleetMarker = "needle"

// fleetRepos are the repos missingFleet lays out, by the names csl gives
// them, sorted.
var fleetRepos = []string{"acme/alpha", "acme/beta", "acme/gamma"}

// missingFleet lays out the fleet repos, each with one commit holding a
// README.md with fleetMarker, and points csl at them under a fake HOME, with
// the XDG config, state and cache dirs inside it, and an empty index.
// acme/alpha is the one docs source. The state directory sits under the
// system temp dir rather than the test's, so the daemon's socket path stays
// inside the Unix socket length limit. It returns the index directory and
// the directory the repos sit under, by their names.
func missingFleet(t *testing.T) (indexDir, root string) {
	t.Helper()
	keepSearchFlags(t)
	dirs := t.TempDir()
	for _, name := range fleetRepos {
		dir := filepath.Join(dirs, filepath.FromSlash(name))
		worktreetest.Write(t, dir, "README.md", "# "+name+"\n\n"+fleetMarker+"\n")
		worktreetest.Git(t, dir, "init", "-q", "-b", "main")
		worktreetest.Git(t, dir, "remote", "add", "origin", "https://github.com/"+name+".git")
		worktreetest.Git(t, dir, "add", "README.md")
		worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
	}
	home := setupTestConfig(t, "dirs:\n  - "+dirs+"\nsemantic:\n  enabled: false\n  ollama_url: "+
		refusingOllama(t)+"\n  docs:\n    enabled: false\n    sources:\n"+
		"      - repo: acme/alpha\n        paths: [\".\"]\n")

	stateDir, err := os.MkdirTemp("", "csl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	indexDir, err = search.DefaultIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	return indexDir, dirs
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

// startTestDaemon serves indexDir from a daemon running in the test process
// on csl's default socket, and stops it when the test ends. It returns the
// daemon's log path.
func startTestDaemon(t *testing.T, indexDir string) string {
	t.Helper()
	socketPath := daemon.DefaultSocketPath()
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(indexDir, socketPath, time.Minute, false) }()
	t.Cleanup(func() {
		_ = daemon.Shutdown(socketPath)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("daemon did not stop")
		}
		log.SetOutput(os.Stderr) // Serve points the standard logger at its log file
	})
	for deadline := time.Now().Add(10 * time.Second); daemon.Ping(socketPath) != nil; {
		select {
		case err := <-done:
			t.Fatalf("daemon exited before it answered: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not answer within 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return daemon.DefaultLogPath()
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
	state, err := search.LoadState(indexDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for p := range state.Repos {
		names = append(names, filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p))
	}
	slices.Sort(names)
	return names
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

	logPath := startTestDaemon(t, indexDir)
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

// TestNeverIndexed_LeavesOutReposGitCannotFingerprint: a repo with no state
// entry is missing, unless git cannot fingerprint it, since the build could
// never record it and every search would build it again.
func TestNeverIndexed_LeavesOutReposGitCannotFingerprint(t *testing.T) {
	root := t.TempDir()
	repo := func(name string, commit bool) finder.Repo {
		dir := filepath.Join(root, name)
		worktreetest.Write(t, dir, "README.md", fleetMarker+"\n")
		worktreetest.Git(t, dir, "init", "-q", "-b", "main")
		if commit {
			worktreetest.Git(t, dir, "add", "README.md")
			worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
		}
		return finder.Repo{Name: "acme/" + name, Path: dir}
	}
	indexed, fresh, empty := repo("indexed", true), repo("fresh", true), repo("empty", false)
	state := search.EmptyState()
	state.SetRepo(indexed.Path, search.RepoState{Fingerprint: "old"})

	got, current, err := neverIndexed([]finder.Repo{indexed, fresh, empty}, state)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != fresh.Name {
		t.Errorf("neverIndexed = %+v, want only %s", got, fresh.Name)
	}
	if _, ok := current[fresh.Path]; !ok || len(current) != 1 {
		t.Errorf("fingerprints = %+v, want %s's only", current, fresh.Name)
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

	logPath := startTestDaemon(t, indexDir)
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
