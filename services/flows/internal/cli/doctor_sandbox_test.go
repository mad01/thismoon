package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/doctor"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// launchesStandIn is a stand-in for srt-run that starts no sandbox: it
// drops the settings file and runs the rest as its child, as srt would.
const launchesStandIn = "#!/bin/sh\nshift\nexec \"$@\"\n"

// refusesStandIn is a stand-in for srt-run that cannot start a sandbox.
const refusesStandIn = "#!/bin/sh\necho \"srt-run: sandbox refused to start\" >&2\nexit 1\n"

// standInLauncher puts script, as srt-run, in a new directory first on
// PATH, so the real srt-run is never the one found, and returns the
// launcher's path.
func standInLauncher(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "srt-run")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return path
}

// sandboxedFlow returns a sandboxed workflow whose render is settings.
func sandboxedFlow(name, settings string) config.Workflow {
	return config.Workflow{Name: name, Settings: []byte(settings)}
}

// writeSettings writes data as the settings file name in the settings dir
// of stateDir.
func writeSettings(t *testing.T, stateDir, name, data string) {
	t.Helper()
	writeFile(t, filepath.Join(stateDir, "sandbox", name), data)
}

// checkResult runs c alone and returns its result.
func checkResult(c doctor.Check) doctor.Result {
	return doctor.Collect(context.Background(), []doctor.Check{c}).Checks[0]
}

// TestGrantsApplied: the settings serve wrote pass when each sandboxed
// workflow's file is its render byte for byte and no other file is there;
// a missing, a changed and a stray file each fail with a line of their own
// and the restart that fixes them.
func TestGrantsApplied(t *testing.T) {
	demo, open := sandboxedFlow(
		"demo",
		"{\"a\":1}\n",
	), config.Workflow{
		Name:       "open",
		SandboxOff: true,
	}
	tests := []struct {
		name   string
		flows  []config.Workflow
		files  map[string]string // name -> content, in the settings dir
		err    error             // the load error
		status string
		want   []string // in the detail
	}{
		{
			name: "no config", err: errors.New("bad"), status: doctor.StatusSkipped,
			want: []string{skipNoConfig},
		},
		{
			name: "none sandboxed", flows: []config.Workflow{open}, status: doctor.StatusSkipped,
			want: []string{skipNoSandbox},
		},
		{
			name: "applied", flows: []config.Workflow{demo, open},
			files: map[string]string{"flows.demo.json": "{\"a\":1}\n"}, status: doctor.StatusOK,
		},
		{
			name: "never written", flows: []config.Workflow{demo}, status: doctor.StatusFail,
			want: []string{"workflow demo has no settings at ", "Restart serve"},
		},
		{
			name: "grant changed", flows: []config.Workflow{demo},
			files:  map[string]string{"flows.demo.json": "{\"a\":2}\n"},
			status: doctor.StatusFail,
			want: []string{
				"workflow demo runs under ", "flows.demo.json, which differs from what its sandbox " +
					"and grant render now", "Restart serve",
			},
		},
		{
			name: "workflow off since", flows: []config.Workflow{open},
			files:  map[string]string{"flows.open.json": "{}\n"},
			status: doctor.StatusFail,
			want: []string{
				"flows.open.json belongs to no sandboxed workflow",
				"removes the rest",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stateDir := t.TempDir()
			for name, data := range tt.files {
				writeSettings(t, stateDir, name, data)
			}
			load := func() (config.Config, error) { return config.Config{Workflows: tt.flows}, tt.err }
			got := checkResult(grantsApplied(load, stateDir))
			if got.Status != tt.status {
				t.Fatalf("grants-applied = %+v, want status %s", got, tt.status)
			}
			for _, w := range tt.want {
				if !strings.Contains(got.Detail, w) {
					t.Errorf("grants-applied = %q, want it to hold %q", got.Detail, w)
				}
			}
		})
	}
}

// TestSandboxLaunches: a launcher that runs the probe passes; one that
// fails, and none on PATH, fail with the fix; with no settings of a loaded
// workflow written it notes the launcher it found, and it steps aside when
// no workflow is sandboxed or the config does not load, settings written
// or not.
func TestSandboxLaunches(t *testing.T) {
	sandboxed := []config.Workflow{sandboxedFlow("demo", "{}\n")}
	tests := []struct {
		name     string
		launcher string // the stand-in's script; empty for none on PATH
		flows    []config.Workflow
		err      error // the load error
		written  bool  // whether serve wrote demo's settings
		stray    bool  // whether the settings dir holds a file of no workflow
		status   string
		want     []string // in the detail
	}{
		{
			name: "launches", launcher: launchesStandIn, flows: sandboxed, written: true,
			status: doctor.StatusOK,
		},
		{
			name: "launch fails", launcher: refusesStandIn, flows: sandboxed, written: true,
			status: doctor.StatusFail, want: []string{
				`flows.demo.json /usr/bin/env PATH="$PATH" /usr/bin/true failed: exit status 1`,
				"srt-run: sandbox refused to start", "from the home directory",
			},
		},
		{
			name: "only a stray file", launcher: launchesStandIn, flows: sandboxed, stray: true,
			status: doctor.StatusSkipped, want: []string{"srt-run found; ", "holds no settings"},
		},
		{
			name: "no launcher", flows: sandboxed, written: true, status: doctor.StatusFail,
			want: []string{"srt-run is not an executable on PATH", "srtspec recipe"},
		},
		{
			name: "nothing written yet", launcher: launchesStandIn, flows: sandboxed,
			status: doctor.StatusSkipped, want: []string{"srt-run found; ", "holds no settings"},
		},
		{
			name: "none sandboxed", flows: []config.Workflow{{Name: "open", SandboxOff: true}},
			status: doctor.StatusSkipped, want: []string{skipNoSandbox},
		},
		{
			name: "no config", err: errors.New("bad"), status: doctor.StatusSkipped,
			want: []string{skipNoConfig},
		},
		{
			name: "no config, settings written", launcher: launchesStandIn, err: errors.New("bad"),
			written: true, status: doctor.StatusSkipped, want: []string{skipNoConfig},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.launcher != "" {
				standInLauncher(t, tt.launcher)
			} else {
				t.Setenv("PATH", t.TempDir())
			}
			stateDir := t.TempDir()
			if tt.written {
				writeSettings(t, stateDir, "flows.demo.json", "{}\n")
			}
			if tt.stray {
				writeSettings(t, stateDir, "flows.stray.json", "{}\n")
			}
			load := func() (config.Config, error) { return config.Config{Workflows: tt.flows}, tt.err }
			got := checkResult(sandboxLaunches(load, stateDir))
			if got.Status != tt.status {
				t.Fatalf("sandbox-launches = %+v, want status %s", got, tt.status)
			}
			for _, w := range tt.want {
				if !strings.Contains(got.Detail, w) {
					t.Errorf("sandbox-launches = %q, want it to hold %q", got.Detail, w)
				}
			}
		})
	}
}

// recordsStandIn is a stand-in for srt-run that writes, beside itself, its
// argv, the directory it runs in, and two variables of its env, then runs
// the rest as launchesStandIn does.
const recordsStandIn = `#!/bin/sh
dir=$(dirname "$0")
printf '%s\n' "$@" > "$dir/argv"
pwd -P > "$dir/pwd"
printf '%s|%s\n' "${SRT_RUN_ALLOW_DOMAINS-unset}" "${FLOWS_TRY-unset}" > "$dir/env"
shift
exec "$@"
`

// TestSandboxLaunchesStartsTheProbeAsAStep: the probe starts as serve
// starts a step of the loaded workflow: under that workflow's settings
// file, not a stray one that sorts first, through /usr/bin/env with the
// PATH, in the home directory, with a step's env less the variables that
// widen a sandbox.
func TestSandboxLaunchesStartsTheProbeAsAStep(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SRT_RUN_ALLOW_DOMAINS", "wide.example")
	launcher := standInLauncher(t, recordsStandIn)
	stateDir := t.TempDir()
	writeSettings(t, stateDir, "flows.aaa.json", "{}\n")
	writeSettings(t, stateDir, "flows.demo.json", "{}\n")
	demo := sandboxedFlow("demo", "{}\n")
	load := func() (config.Config, error) {
		return config.Config{Workflows: []config.Workflow{demo}}, nil
	}
	if got := checkResult(sandboxLaunches(load, stateDir)); got.Status != doctor.StatusOK {
		t.Fatalf("sandbox-launches = %+v, want a pass", got)
	}
	beside := func(name string) string {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(launcher), name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(string(data), "\n")
	}
	wantArgv := strings.Join([]string{
		app.SettingsPath(stateDir, demo), "/usr/bin/env", "PATH=" + os.Getenv("PATH"), probeCommand,
	}, "\n")
	for _, c := range []struct{ name, got, want string }{
		{"argv", beside("argv"), wantArgv},
		{"directory", beside("pwd"), home},
		{"SRT_RUN_ALLOW_DOMAINS|FLOWS_TRY", beside("env"), "unset|1"},
	} {
		if c.got != c.want {
			t.Errorf("the launcher's %s =\n%s\nwant\n%s", c.name, c.got, c.want)
		}
	}
}

// TestNoStaleMarker: no marker passes; a marker left in the config dir
// fails with the per-workflow switch that replaces it.
func TestNoStaleMarker(t *testing.T) {
	configDir := t.TempDir()
	if got := checkResult(noStaleMarker(configDir)); got.Status != doctor.StatusOK {
		t.Errorf("no-stale-marker with no marker = %+v, want a pass", got)
	}
	marker := filepath.Join(configDir, "unsandboxed")
	writeFile(t, marker, "")
	got := checkResult(noStaleMarker(configDir))
	if got.Status != doctor.StatusFail {
		t.Fatalf("no-stale-marker with a marker = %+v, want a failure", got)
	}
	for _, w := range []string{
		marker + " is left from an older flows", "Nothing reads it now",
		`sandbox = "off"`, "then remove " + marker,
	} {
		if !strings.Contains(got.Detail, w) {
			t.Errorf("no-stale-marker = %q, want it to hold %q", got.Detail, w)
		}
	}
}

// TestDoctorFailsWhenAGrantChanged: a real serve wrote demo's settings;
// once the config on disk grants demo a host, grants-applied fails until
// serve restarts, and the launch probe still passes.
func TestDoctorFailsWhenAGrantChanged(t *testing.T) {
	d := newDoctorSetup(t)
	writeFile(t, filepath.Join(d.configDir, "workflows", "demo.toml"),
		"[workflow.demo]\n[workflow.demo.grant]\nhosts = [\"api.example.com\"]\n"+
			"[[workflow.demo.step]]\nname = \"ack\"\nwait = \"0\"\n")
	out := d.mustFail(t)
	for _, want := range []string{
		"FAIL grants-applied: the sandbox settings serve wrote are not what the config renders now: " +
			"workflow demo runs under",
		"Restart serve", "ok sandbox-launches\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
}
