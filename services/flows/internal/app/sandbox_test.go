package app_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/app/apptest"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// standInLauncher is a stand-in for srt-run that starts no sandbox: it
// appends its first argument, the settings file, to calls beside itself
// and runs the rest as srt would, as its child.
const standInLauncher = `#!/bin/sh
echo "$1" >>"$(dirname "$0")/calls"
shift
"$@"
exit $?
`

// launcherOnPath makes serve's PATH a new directory and the system's, and
// returns the directory. With mode set, it holds standInLauncher as
// srt-run, with that mode; the real srt-run is never on this PATH.
func launcherOnPath(t *testing.T, mode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	if mode != 0 {
		if err := os.WriteFile(filepath.Join(dir, "srt-run"), []byte(standInLauncher), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return dir
}

// sandboxed returns a workflow of steps whose sandbox is on, with
// settings as config.Load would set them.
func sandboxed(name, settings string, steps ...config.Step) config.Workflow {
	def := flowDef(name, 1, steps...)
	def.SandboxOff = false
	def.Settings = []byte(settings)
	return def
}

// sandboxOff returns a workflow of steps with sandbox = "off".
func sandboxOff(name string, steps ...config.Step) config.Workflow {
	def := flowDef(name, 1, steps...)
	def.SandboxOff = true
	return def
}

// writeState writes data to the file rel under stateDir.
func writeState(t *testing.T, stateDir, rel, data string) {
	t.Helper()
	path := filepath.Join(stateDir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSandboxWritesSettings: New writes each sandboxed workflow's settings
// to sandbox/flows.<workflow>.json, byte for byte and owner-only, and
// removes the files there no sandboxed workflow declares: one of a
// workflow since removed, one of a workflow now off, a temp file.
func TestSandboxWritesSettings(t *testing.T) {
	launcherOnPath(t, 0o700)
	stateDir := t.TempDir()
	for _, stale := range []string{"flows.gone.json", "flows.open.json", ".flows.demo.json.123"} {
		writeState(t, stateDir, filepath.Join("sandbox", stale), "{}\n")
	}
	settings := "{\n  \"network\": {\"allowedDomains\": []}\n}\n"
	newApp(t, config.Config{Workflows: []config.Workflow{
		sandboxed("demo", settings, sh("s", "true")), sandboxOff("open", sh("s", "true")),
	}}, stateDir, apptest.NewClock(t0))

	dir := filepath.Join(stateDir, "sandbox")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ent := range entries {
		names = append(names, ent.Name())
	}
	if strings.Join(names, ",") != "flows.demo.json" {
		t.Errorf("sandbox dir holds %v, want only flows.demo.json", names)
	}
	path := filepath.Join(dir, "flows.demo.json")
	if got, err := os.ReadFile(path); err != nil || string(got) != settings {
		t.Errorf("settings file = %q, %v; want the workflow's settings %q", got, err, settings)
	}
	wantMode(t, path, 0o600)
}

// wantMode fails the test unless path has the permissions want.
func wantMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("mode of %s = %v, want %v", path, got, want)
	}
}

// TestSandboxedStepStartsThroughTheLauncher: a sandboxed workflow's step
// starts through the srt-run on serve's PATH, with the absolute path of
// its settings file; a workflow with sandbox = "off" runs its step bare.
func TestSandboxedStepStartsThroughTheLauncher(t *testing.T) {
	path := launcherOnPath(t, 0o700)
	stateDir := t.TempDir()
	a := newApp(t, config.Config{Workflows: []config.Workflow{
		sandboxed(
			"demo",
			"{}\n",
			sh("s", `echo '"in"'`),
		), sandboxOff("open", sh("s", `echo '"out"'`)),
	}}, stateDir, apptest.NewClock(t0))
	run(t, a)
	for _, name := range []string{"demo", "open"} {
		in := runWhen(t, a, start(t, a, name, "k1"), hasStatus(workflow.StatusCompleted))
		if !strings.Contains(string(in.Output), `"s":`) {
			t.Errorf("run of %s output %s, want the step's result", name, in.Output)
		}
	}
	calls, err := os.ReadFile(filepath.Join(path, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(filepath.Join(stateDir, "sandbox", "flows.demo.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(calls) != abs+"\n" {
		t.Errorf("the launcher started %q, want one start, under %s", calls, abs)
	}
	wantMode(t, filepath.Dir(abs), 0o700)
}

// TestSandboxRefusals: New refuses to start, and writes no settings, when
// serve runs under srt, when a sandboxed workflow has no settings, and
// when srt-run is missing from serve's PATH or is not executable there.
func TestSandboxRefusals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     os.FileMode // of the srt-run on PATH; 0 for none
		srtRun   bool        // SRT_RUN in serve's env
		settings string
		want     string
	}{
		{"serve under srt", 0o700, true, "{}\n", "serve runs under srt (SRT_RUN=flows)"},
		{"no settings", 0o700, false, "", "workflow demo is sandboxed but has no srt settings"},
		{"no launcher", 0, false, "{}\n", "srt-run is not an executable on serve's PATH"},
		{"launcher not executable", 0o600, false, "{}\n", "srt-run is not an executable on serve's PATH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcherOnPath(t, tc.mode)
			if tc.srtRun {
				t.Setenv("SRT_RUN", "flows")
			}
			stateDir := t.TempDir()
			cfg := config.Config{
				Workflows: []config.Workflow{sandboxed("demo", tc.settings, sh("s", "true"))},
			}
			_, err := app.New(cfg, stateDir, apptest.NewClock(t0))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New = %v, want an error that says %q", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(stateDir, "sandbox")); !errors.Is(
				err,
				os.ErrNotExist,
			) {
				t.Errorf("sandbox dir: %v, want none written", err)
			}
		})
	}
}

// TestSandboxSettingsNotWritten: New refuses to start when it cannot write
// a settings file.
func TestSandboxSettingsNotWritten(t *testing.T) {
	launcherOnPath(t, 0o700)
	stateDir := t.TempDir()
	dir := filepath.Join(stateDir, "sandbox")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	cfg := config.Config{Workflows: []config.Workflow{sandboxed("demo", "{}\n", sh("s", "true"))}}
	_, err := app.New(cfg, stateDir, apptest.NewClock(t0))
	if err == nil || !strings.Contains(err.Error(), "workflow demo: write its sandbox settings") {
		t.Errorf("New = %v, want an error that says the settings were not written", err)
	}
}

// TestSandboxDirNotLinked: New refuses to start, and writes no settings,
// when the settings dir is a link or not a directory: serve would write
// the settings its steps launch under wherever the link leads.
func TestSandboxDirNotLinked(t *testing.T) {
	for _, tc := range []struct {
		name string
		// make puts something at path and returns a dir that must stay
		// empty, or "".
		make func(t *testing.T, path string) string
		want string
	}{
		{"a link", func(t *testing.T, path string) string {
			target := t.TempDir()
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return target
		}, "is a link"},
		{"a file", func(t *testing.T, path string) string {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		}, "is not a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcherOnPath(t, 0o700)
			stateDir := t.TempDir()
			dir := filepath.Join(stateDir, "sandbox")
			empty := tc.make(t, dir)
			cfg := config.Config{
				Workflows: []config.Workflow{sandboxed("demo", "{}\n", sh("s", "true"))},
			}
			_, err := app.New(cfg, stateDir, apptest.NewClock(t0))
			want := "sandbox dir " + dir + " " + tc.want
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("New = %v, want an error that says %q", err, want)
			}
			if empty == "" {
				return
			}
			if entries, err := os.ReadDir(empty); err != nil || len(entries) > 0 {
				t.Errorf("link target holds %v (%v), want nothing written there", entries, err)
			}
		})
	}
}

// TestSandboxOffNeedsNoLauncher: with every workflow off, New needs no
// srt-run, and removes the settings files left from before.
func TestSandboxOffNeedsNoLauncher(t *testing.T) {
	launcherOnPath(t, 0)
	stateDir := t.TempDir()
	writeState(t, stateDir, "sandbox/flows.demo.json", "{}\n")
	newApp(t, config.Config{Workflows: []config.Workflow{sandboxOff("demo", sh("s", "true"))}},
		stateDir, apptest.NewClock(t0))
	if _, err := os.Stat(filepath.Join(stateDir, "sandbox", "flows.demo.json")); !errors.Is(
		err,
		os.ErrNotExist,
	) {
		t.Errorf("stale settings file: %v, want it removed", err)
	}
}
