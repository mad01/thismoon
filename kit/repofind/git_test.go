package repofind

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestGitCommand_carriesOverrides(t *testing.T) {
	cmd := GitCommand("/some/tree", "ls-files", "-z", "--stage")

	want := []string{
		"git",
		"-c", "core.fsmonitor=false",
		"-c", "core.hooksPath=/dev/null",
		"-c", "hook.post-index-change.enabled=false",
		"ls-files", "-z", "--stage",
	}
	if !slices.Equal(cmd.Args, want) {
		t.Errorf("args = %q, want %q", cmd.Args, want)
	}
	if cmd.Dir != "/some/tree" {
		t.Errorf("dir = %q, want /some/tree", cmd.Dir)
	}
	if !slices.Contains(cmd.Env, "GIT_NO_LAZY_FETCH=1") {
		t.Error("env does not set GIT_NO_LAZY_FETCH=1")
	}
}

// TestGitCommand_runsNoTreeCommand: a tree whose .git/config names a
// core.fsmonitor command and a config-defined post-index-change hook, and
// whose hooks directory holds a post-index-change hook, runs none of them
// through GitCommand. Plain git status runs them, which shows the fixture
// is live.
func TestGitCommand_runsNoTreeCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	tmp := t.TempDir()
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	tree := filepath.Join(tmp, "tree")
	marker := filepath.Join(tmp, "ran")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", tree}, args...)...).
			CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	writeFile(t, filepath.Join(tree, "notes.txt"), "nothing to see\n")
	git("add", "notes.txt")
	script := "#!/bin/sh\ntouch '" + marker + "'\nexit 1\n"
	monitor := filepath.Join(tmp, "monitor.sh")
	hook := filepath.Join(tree, ".git", "hooks", "post-index-change")
	for _, p := range []string{monitor, hook} {
		writeFile(t, p, script)
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git("config", "core.fsmonitor", monitor)
	// git 2.54 and later run this one even with core.hooksPath moved away.
	git("config", "hook.probe.event", "post-index-change")
	git("config", "hook.probe.command", monitor)

	ran := func(t *testing.T, cmd *exec.Cmd) bool {
		t.Helper()
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		// A fresh mtime makes git refresh the index entry, which asks the
		// monitor and rewrites the index.
		if err := os.WriteFile(filepath.Join(tree, "notes.txt"),
			[]byte("nothing to see\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Run() // the command's own result does not matter here
		_, err := os.Stat(marker)
		return err == nil
	}

	if !ran(t, exec.Command("git", "-C", tree, "status", "--porcelain")) {
		t.Fatal("plain git status ran no tree command; the fixture is not live")
	}
	for _, args := range [][]string{
		{"status", "--porcelain"},
		{"ls-files", "-z", "--stage"},
		{"diff", "--cached", "--raw"},
	} {
		if ran(t, GitCommand(tree, args...)) {
			t.Errorf("GitCommand(%q) ran the tree's command", args)
		}
	}
}
