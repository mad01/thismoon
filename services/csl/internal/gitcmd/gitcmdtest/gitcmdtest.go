// Package gitcmdtest holds the fixtures the tests of csl's git call sites
// share: git sealed off from the user's own config, a checkout whose own
// config names a program for each hook and monitor a read or a pull may
// start, a clone one commit behind its origin, and a marker program that
// counts its runs.
package gitcmdtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Isolate moves HOME into a temp folder and shuts the user's global and
// system git config out of every git the test runs, csl's own included,
// for the rest of the test. It fixes the author and committer so commits
// need no config. A test calls it before any other setup that moves HOME.
func Isolate(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

// Git runs git in dir and returns its trimmed output, failing the test on
// an error. It runs the git first on PATH with the test's environment, so
// call Isolate first.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Repo creates a repo at dir on branch main with one commit holding
// a.txt, and returns dir.
func Repo(t testing.TB, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	Git(t, dir, "init", "-q", "-b", "main")
	write(t, filepath.Join(dir, "a.txt"), "a\n", 0o644)
	Git(t, dir, "add", "a.txt")
	Git(t, dir, "commit", "-q", "-m", "first")
	return dir
}

// Behind makes a clone at dir, on main and one commit behind its origin,
// a bare repo in a temp folder. The clone's origin URL is url, which the
// clone's own config rewrites to the bare repo, so csl names the clone
// from url while a pull reads the bare repo.
func Behind(t *testing.T, dir, url string) {
	t.Helper()
	seed := Repo(t, filepath.Join(t.TempDir(), "seed"))
	bare := filepath.Join(t.TempDir(), "origin.git")
	Git(t, seed, "clone", "-q", "--bare", seed, bare)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	Git(t, filepath.Dir(dir), "clone", "-q", bare, dir)
	Git(t, dir, "remote", "set-url", "origin", url)
	Git(t, dir, "config", "url."+bare+".insteadOf", url)
	write(t, filepath.Join(seed, "b.txt"), "b\n", 0o644)
	Git(t, seed, "add", "b.txt")
	Git(t, seed, "commit", "-q", "-m", "second")
	Git(t, seed, "push", "-q", bare, "main")
}

// Plant makes the checkout at dir name a program for each hook and monitor
// a read or a pull may start: core.fsmonitor, and the post-index-change,
// post-merge, post-checkout and reference-transaction hooks in its hooks
// directory. Each program appends its name to a log. Plant returns a func
// that reads the names logged so far, one per run.
func Plant(t *testing.T, dir string) (ran func() []string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "ran.log")
	script := func(path, name, exit string) {
		write(t, path, "#!/bin/sh\necho "+name+" >> '"+log+"'\nexit "+exit+"\n", 0o755)
	}
	// A monitor that fails makes git fall back to a full scan, so the
	// status a test reads is the true one whether or not it ran.
	monitor := filepath.Join(bin, "fsmonitor")
	script(monitor, "fsmonitor", "1")
	Git(t, dir, "config", "core.fsmonitor", monitor)

	hooks := Git(t, dir, "rev-parse", "--git-path", "hooks")
	if !filepath.IsAbs(hooks) {
		hooks = filepath.Join(dir, hooks)
	}
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"post-index-change", "post-merge", "post-checkout", "reference-transaction"} {
		script(filepath.Join(hooks, name), name, "0")
	}
	return func() []string {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(data))
	}
}

// Marker writes a program that logs one line per run and exits 1, for a
// test to point a config key at. It returns the program's path and a func
// that counts the runs so far.
func Marker(t testing.TB) (path string, runs func() int) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "ran.log")
	path = filepath.Join(bin, "marker")
	write(t, path, "#!/bin/sh\necho ran >> '"+log+"'\nexit 1\n", 0o755)
	return path, func() int {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "\n")
	}
}

// Restat moves the modification time of the tracked file at path an hour
// back, so the stat data in the index no longer matches it and the next
// status refreshes the entry and writes the index.
func Restat(t testing.TB, path string) {
	t.Helper()
	back := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, back, back); err != nil {
		t.Fatal(err)
	}
}

// write writes content to path with mode perm, failing the test on an
// error.
func write(t testing.TB, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}
