// Package indexbuildtest is the fleet the tests of the never-indexed build
// share across the cli, mcpserver, web and indexbuild packages: three repos
// with one commit each under a fake HOME, csl's config, state and cache
// dirs inside it, an empty index, and a search daemon served from the test
// process.
package indexbuildtest

import (
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// Marker is the word the README of every fleet repo holds.
const Marker = "needle"

// Names are the fleet's repos by the names csl gives them, sorted.
var Names = []string{"acme/alpha", "acme/beta", "acme/gamma"}

// Fleet is the laid-out fleet and the index csl resolves for it.
type Fleet struct {
	IndexDir string
	Root     string        // the directory the repos sit under
	Repos    []finder.Repo // in Names order
}

// New lays out the fleet and points csl at it with an empty index, for the
// rest of the test. HOME and the XDG config, state and cache dirs all sit in
// temp dirs, so nothing reaches the user's own index. acme/alpha is the one
// docs source, with the docs index off; an Ollama call fails the test. The
// state dir sits under the system temp dir rather than the test's, so the
// daemon's socket path stays inside the Unix socket length limit.
func New(t *testing.T) Fleet {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(home, "repos")
	f := Fleet{Root: root}
	for _, name := range Names {
		dir := filepath.Join(root, filepath.FromSlash(name))
		worktreetest.Write(t, dir, "README.md", "# "+name+"\n\n"+Marker+"\n")
		worktreetest.Git(t, dir, "init", "-q", "-b", "main")
		worktreetest.Git(t, dir, "remote", "add", "origin", "https://github.com/"+name+".git")
		worktreetest.Git(t, dir, "add", "README.md")
		worktreetest.Git(t, dir, "commit", "-q", "-m", "initial")
		f.Repos = append(f.Repos, finder.Repo{Name: name, Path: dir})
	}
	worktreetest.Write(t, filepath.Join(home, ".config", "csl"), "config.yaml",
		"dirs:\n  - "+root+"\nsemantic:\n  enabled: false\n  ollama_url: "+refusingOllama(t)+
			"\n  docs:\n    enabled: false\n    sources:\n"+
			"      - repo: acme/alpha\n        paths: [\".\"]\n")

	stateDir, err := os.MkdirTemp("", "csl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("CSL_CONFIG", "")
	config.SetPath("")
	t.Cleanup(func() { config.SetPath("") })

	if f.IndexDir, err = search.DefaultIndexDir(); err != nil {
		t.Fatal(err)
	}
	return f
}

// refusingOllama is an Ollama stand-in that fails the test on any call: the
// fleet's config keeps every model off.
func refusingOllama(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("models are off, yet Ollama got %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected call", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Repo returns the fleet repo with name.
func (f Fleet) Repo(t *testing.T, name string) finder.Repo {
	t.Helper()
	i := slices.IndexFunc(f.Repos, func(r finder.Repo) bool { return r.Name == name })
	if i < 0 {
		t.Fatalf("no fleet repo %s", name)
	}
	return f.Repos[i]
}

// EmptyRepo adds acme/empty under the fleet's root and returns it: a fresh
// git init with no commits, whose README holds Marker. Discovery finds it,
// git cannot fingerprint it, and it is not in Repos.
func (f Fleet) EmptyRepo(t *testing.T) finder.Repo {
	t.Helper()
	const name = "acme/empty"
	dir := filepath.Join(f.Root, filepath.FromSlash(name))
	worktreetest.Write(t, dir, "README.md", "# "+name+"\n\n"+Marker+"\n")
	worktreetest.Git(t, dir, "init", "-q", "-b", "main")
	worktreetest.Git(t, dir, "remote", "add", "origin", "https://github.com/"+name+".git")
	return finder.Repo{Name: name, Path: dir}
}

// RefusedRepo adds acme/staged under the fleet's root and returns it: a
// reftable repo with its README, which holds Marker, staged and no commit.
// The staged file puts an object in its store, so its git files show a
// commit and it is missing, yet git rev-parse HEAD fails on it: git refuses
// to fingerprint it. Its first commit (FirstCommit) moves its HEAD files,
// and git reads it from then on. It skips the test when this git has no
// reftable format.
func (f Fleet) RefusedRepo(t *testing.T) finder.Repo {
	t.Helper()
	const name = "acme/staged"
	dir := filepath.Join(f.Root, filepath.FromSlash(name))
	worktreetest.Write(t, dir, "README.md", "# "+name+"\n\n"+Marker+"\n")
	cmd := exec.Command("git", "init", "-q", "-b", "main", "--ref-format=reftable", dir)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("this git has no reftable format: %v\n%s", err, out)
	}
	worktreetest.Git(t, dir, "remote", "add", "origin", "https://github.com/"+name+".git")
	worktreetest.Git(t, dir, "add", "README.md")
	repo := finder.Repo{Name: name, Path: dir}
	wantRefused(t, repo)
	return repo
}

// UnreadableRepo adds acme/unread under the fleet's root, an Unreadable
// repo that borrows acme/alpha's commit and holds Marker in its README, and
// returns it with the fix that lets git read it.
func (f Fleet) UnreadableRepo(t *testing.T) (finder.Repo, func()) {
	t.Helper()
	const name = "acme/unread"
	dir := filepath.Join(f.Root, filepath.FromSlash(name))
	worktreetest.Write(t, dir, "README.md", "# "+name+"\n\n"+Marker+"\n")
	fix := Unreadable(t, dir, f.Repo(t, "acme/alpha").Path)
	worktreetest.Git(t, dir, "remote", "add", "origin", "https://github.com/"+name+".git")
	return finder.Repo{Name: name, Path: dir}, fix
}

// Unreadable makes dir a repo whose branch names the commit on donor's main
// branch, which dir's own object store lacks: its git files show a commit,
// yet git status fails on it ("fatal: bad object HEAD"), so git refuses to
// fingerprint it. The returned fix lends it donor's objects through an
// alternates file. git reads it then, and no file its HEAD resolves through
// has changed, as when a fixed owner is all that changed.
func Unreadable(t *testing.T, dir, donor string) (fix func()) {
	t.Helper()
	commit, err := os.ReadFile(filepath.Join(donor, ".git", "refs", "heads", "main"))
	if err != nil {
		t.Fatal(err)
	}
	worktreetest.Git(t, dir, "init", "-q", "-b", "main")
	worktreetest.Write(t, dir, filepath.Join(".git", "refs", "heads", "main"), string(commit))
	wantRefused(t, finder.Repo{Name: dir, Path: dir})
	return func() {
		t.Helper()
		worktreetest.Write(t, dir, filepath.Join(".git", "objects", "info", "alternates"),
			filepath.Join(donor, ".git", "objects")+"\n")
		if _, err := search.Fingerprint(dir); err != nil {
			t.Fatalf("git still refuses %s after the fix: %v", dir, err)
		}
	}
}

// wantRefused fails the test unless repo's git files show a commit and git
// refuses to fingerprint it, as a fixture of a refused repo needs.
func wantRefused(t *testing.T, repo finder.Repo) {
	t.Helper()
	if !finder.HasCommit(repo.Path) {
		t.Fatalf("%s shows no commit; the test needs one", repo.Name)
	}
	if _, err := search.Fingerprint(repo.Path); err == nil {
		t.Fatalf("git fingerprints %s; the test needs git to refuse it", repo.Name)
	}
}

// FirstCommit commits the README of a repo EmptyRepo or RefusedRepo added:
// its first commit.
func FirstCommit(t *testing.T, repo finder.Repo) {
	t.Helper()
	worktreetest.Git(t, repo.Path, "add", "README.md")
	worktreetest.Git(t, repo.Path, "commit", "-q", "-m", "initial")
}

// Index builds the named repos and records them in state.json, as csl index
// would, without the code under test.
func (f Fleet) Index(t *testing.T, names ...string) {
	t.Helper()
	state, err := search.LoadState(f.IndexDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		repo := f.Repo(t, name)
		if err := search.IndexRepo(f.IndexDir, repo, nil); err != nil {
			t.Fatal(err)
		}
		fp, err := search.Fingerprint(repo.Path)
		if err != nil {
			t.Fatal(err)
		}
		fp.IndexedAt = time.Now()
		state.SetRepo(repo.Path, fp)
	}
	if err := state.Save(f.IndexDir); err != nil {
		t.Fatal(err)
	}
}

// Indexed returns the names of the repos state.json records, sorted.
func Indexed(t *testing.T, indexDir string) []string {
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

// Eventually calls check every 20 ms until it returns true, and fails the
// test naming what when it has not within 10 seconds.
func Eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !check(); {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 10s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// StartDaemon serves indexDir from a search daemon running in the test
// process on csl's default socket, and stops it when the test ends. It
// returns the daemon's log path. With it up, no caller starts a daemon of
// its own, which from a test would run the test binary.
func StartDaemon(t *testing.T, indexDir string) string {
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

// FakeGit puts a git first on PATH for the rest of the test that logs each
// call and runs the real git, and forgets every fleet fingerprint csl has
// cached, so a fingerprint the code asks for from here on reaches git. It
// returns a func that reads the calls logged so far, one line of arguments
// each.
func (f Fleet) FakeGit(t *testing.T) func() []string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	worktreetest.Write(t, dir, "git",
		"#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+logPath+"'\nexec '"+realGit+"' \"$@\"\n")
	if err := os.Chmod(filepath.Join(dir, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, r := range f.Repos {
		search.InvalidateFingerprint(r.Path)
	}
	return func() []string {
		data, err := os.ReadFile(logPath)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(strings.Split(string(data), "\n"),
			func(line string) bool { return line == "" })
	}
}
