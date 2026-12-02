// Package gittest puts a stand-in git first on PATH for the tests that need
// git to hang in some repos and count the git calls each repo gets, and
// holds the checks those tests share: a repo left as it was keeps its
// shards, and the run warns of it once.
package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/firstlaunchtest"
)

// Log is the record of the stand-in git's calls: one line per call with its
// PID and the directory it ran in.
type Log struct {
	t    testing.TB
	path string
}

// HangIn puts a git first on PATH, for the rest of the test, that never
// answers in the repos at hang and runs the real git everywhere else. A hung
// call execs sleep, so a kill of the git it was ends it. It returns the log
// of every call, hung or not.
func HangIn(t *testing.T, hang ...string) *Log {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	log := &Log{t: t, path: filepath.Join(dir, "calls")}
	var cases strings.Builder
	for _, h := range hang {
		cases.WriteString("'" + resolve(t, h) + "') exec sleep 60 ;;\n")
	}
	script := "#!/bin/sh\n" +
		"[ \"$1\" = warm ] && exit 0\n" +
		"dir=$(pwd -P)\n" +
		"echo \"$$ $dir\" >> '" + log.path + "'\n" +
		"case \"$dir\" in\n" + cases.String() + "esac\n" +
		"exec '" + real + "' \"$@\"\n"
	path := filepath.Join(dir, "git")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	firstlaunchtest.Warm(t, path, []string{"warm"}, nil)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// Calls counts the calls the stand-in git took in dir.
func (l *Log) Calls(dir string) int {
	return len(l.PIDs(dir))
}

// PIDs returns the PID of each call the stand-in git took in dir, in order.
func (l *Log) PIDs(dir string) []int {
	l.t.Helper()
	data, err := os.ReadFile(l.path)
	if err != nil && !os.IsNotExist(err) {
		l.t.Fatal(err)
	}
	want := resolve(l.t, dir)
	var pids []int
	for line := range strings.Lines(string(data)) {
		pid, at, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if at != want {
			continue
		}
		n, err := strconv.Atoi(pid)
		if err != nil {
			l.t.Fatalf("call log line %q: %v", line, err)
		}
		pids = append(pids, n)
	}
	return pids
}

// resolve is dir with its symlinks resolved, as `pwd -P` prints it.
func resolve(t testing.TB, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// ShardTimes maps each shard file in indexDir to its modification time, and
// fails the test when there is none to compare against.
func ShardTimes(t *testing.T, indexDir string) map[string]time.Time {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(indexDir, "*.zoekt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no shard to compare against")
	}
	times := make(map[string]time.Time, len(paths))
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		times[p] = fi.ModTime()
	}
	return times
}

// WantShardsKept checks that every shard ShardTimes saw is still there,
// untouched.
func WantShardsKept(t *testing.T, before map[string]time.Time) {
	t.Helper()
	for p, mtime := range before {
		fi, err := os.Stat(p)
		if err != nil {
			t.Errorf("shard %s of the repo left as it was: %v, want it kept", filepath.Base(p), err)
			continue
		}
		if !fi.ModTime().Equal(mtime) {
			t.Errorf("shard %s of the repo left as it was was rewritten", filepath.Base(p))
		}
	}
}

// WantWarnedOnce checks that out holds exactly one line starting
// "warning: ", and that it names repo and the bound.
func WantWarnedOnce(t *testing.T, out, repo, bound string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "warning: ") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], repo) || !strings.Contains(lines[0], bound) {
		t.Errorf("warnings = %q, want one line naming %s and %s", lines, repo, bound)
	}
}
