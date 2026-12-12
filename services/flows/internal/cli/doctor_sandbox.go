package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/doctor"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// The limits of sandbox-launches' probe.
const (
	// sandboxProbeTimeout bounds the probe launch. srt starts in about a
	// tenth of a second, so this leaves room for a cold start on a busy Mac.
	sandboxProbeTimeout = 30 * time.Second
	// sandboxProbeWait is how long the probe waits for its output once the
	// launcher has exited or been killed: a process it left must not hold
	// doctor.
	sandboxProbeWait = 5 * time.Second
	// probeOutputMax is how much of the probe's output a failure quotes.
	probeOutputMax = 1024
)

// probeCommand is what sandbox-launches starts in a sandbox. It reads and
// writes nothing, so a failure is the sandbox's own.
const probeCommand = "/usr/bin/true"

// markerFile is the file in the config dir that an older flows read: while
// it was there, the recipe ran serve, and so every step, outside srt.
// Nothing reads it now (docs/adr/0063).
const markerFile = "unsandboxed"

// skipNoSandbox is the note of a sandbox check when no workflow is
// sandboxed and serve wrote no settings.
const skipNoSandbox = "no workflow is sandboxed"

// grantsApplied checks that the srt settings serve wrote as it started
// are what the config on disk renders now: one file per sandboxed
// workflow, byte for byte equal to its render, and no other file. serve
// writes them on each start and removes the rest, so a difference means
// serve runs, or last ran, with other grants than the config declares.
func grantsApplied(load loadConfig, stateDir string) doctor.Check {
	return doctor.Check{
		Name: "grants-applied",
		Run: func(context.Context) error {
			cfg, err := load()
			if err != nil {
				return doctor.Skip(skipNoConfig)
			}
			files, err := settingsFiles(stateDir)
			if err != nil {
				return err
			}
			problems, sandboxed := settingsProblems(cfg.Workflows, stateDir, files)
			switch {
			case !sandboxed && len(problems) == 0:
				return doctor.Skip(skipNoSandbox)
			case len(problems) == 0:
				return nil
			}
			return fmt.Errorf(
				"the sandbox settings serve wrote are not what the config renders now: "+
					"%s. Restart serve: it writes the settings of each sandboxed workflow as it starts, "+
					"and removes the rest",
				strings.Join(problems, "; "),
			)
		},
	}
}

// settingsProblems compares the settings files in the state dir, by name,
// with the render of each sandboxed workflow of flows, and reports whether
// any is sandboxed.
func settingsProblems(flows []config.Workflow, stateDir string, files []string) ([]string, bool) {
	var problems []string
	declared := map[string]bool{}
	for _, def := range flows {
		if def.SandboxOff {
			continue
		}
		path := app.SettingsPath(stateDir, def)
		declared[filepath.Base(path)] = true
		written, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			problems = append(
				problems,
				fmt.Sprintf("workflow %s has no settings at %s", def.Name, path),
			)
		case err != nil:
			problems = append(problems, fmt.Sprintf("workflow %s: %v", def.Name, err))
		case !bytes.Equal(written, def.Settings):
			problems = append(
				problems,
				fmt.Sprintf("workflow %s runs under %s, which differs from "+
					"what its sandbox and grant render now", def.Name, path),
			)
		}
	}
	for _, name := range files {
		if !declared[name] {
			problems = append(problems, fmt.Sprintf("%s belongs to no sandboxed workflow",
				filepath.Join(app.SettingsDir(stateDir), name)))
		}
	}
	return problems, len(declared) > 0
}

// sandboxLaunches checks that a step can start in a sandbox on this Mac:
// srt-run is an executable on PATH, and it starts probeCommand as serve
// starts a step (flow.ProbeCmd), under the settings file serve wrote for
// the first sandboxed workflow of the config that has one. It uses the
// PATH and env of the shell that runs doctor, which may differ from
// serve's.
func sandboxLaunches(load loadConfig, stateDir string) doctor.Check {
	return doctor.Check{
		Name: "sandbox-launches",
		Run: func(ctx context.Context) error {
			cfg, err := load()
			switch {
			case err != nil:
				return doctor.Skip(skipNoConfig)
			case !slices.ContainsFunc(cfg.Workflows, isSandboxed):
				return doctor.Skip(skipNoSandbox)
			}
			launcher, err := exec.LookPath(app.LauncherName)
			if err == nil && !filepath.IsAbs(launcher) {
				err = errors.New("found at a relative path")
			}
			if err != nil {
				return fmt.Errorf(
					"%s is not an executable on PATH (%w), so no step of a sandboxed "+
						"workflow can start: install it with the srtspec recipe (ralph up), and give serve "+
						"a PATH that holds its directory",
					app.LauncherName,
					err,
				)
			}
			def, ok := firstWritten(cfg.Workflows, stateDir)
			if !ok {
				return doctor.Skip(fmt.Sprintf("%s found; %s holds no settings of a sandboxed "+
					"workflow to start it with: serve writes them as it starts, see grants-applied",
					launcher, app.SettingsDir(stateDir)))
			}
			return probeLaunch(ctx, def.Name,
				flow.Launch{Launcher: launcher, Settings: app.SettingsPath(stateDir, def)})
		},
	}
}

// firstWritten returns the first sandboxed workflow of flows whose
// settings file serve wrote under stateDir: a regular file, where a link
// or a stray file would not be what serve launches under.
func firstWritten(flows []config.Workflow, stateDir string) (config.Workflow, bool) {
	for _, def := range flows {
		if !isSandboxed(def) {
			continue
		}
		if info, err := os.Lstat(app.SettingsPath(stateDir, def)); err == nil &&
			info.Mode().IsRegular() {
			return def, true
		}
	}
	return config.Workflow{}, false
}

// probeLaunch starts probeCommand under l as a step of workflow starts,
// and wants it to exit 0 within sandboxProbeTimeout.
func probeLaunch(ctx context.Context, workflow string, l flow.Launch) error {
	ctx, cancel := context.WithTimeout(ctx, sandboxProbeTimeout)
	defer cancel()
	cmd, err := flow.ProbeCmd(ctx, workflow, l, []string{probeCommand})
	if err != nil {
		return fmt.Errorf("start the probe of workflow %s: %w", workflow, err)
	}
	cmd.WaitDelay = sandboxProbeWait
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s failed: %w; output: %q. No step of a sandboxed workflow can start "+
		"either: run that line in a shell from the home directory to see why, and check the "+
		"srtspec recipe", shellLine(cmd.Args), err, lastBytes(out, probeOutputMax))
}

// shellLine returns args as a line for the shell that runs doctor, whose
// $PATH is the PATH the probe got.
func shellLine(args []string) string {
	out := slices.Clone(args)
	for i, a := range out {
		if strings.HasPrefix(a, "PATH=") {
			out[i] = `PATH="$PATH"`
		}
	}
	return strings.Join(out, " ")
}

// noStaleMarker checks that the config dir holds no marker file from an
// older flows. Nothing reads it now, so an owner who made one expects
// every step to run with all the access they have, and each runs in its
// workflow's sandbox instead.
func noStaleMarker(configDir string) doctor.Check {
	return doctor.Check{
		Name: "no-stale-marker",
		Run: func(context.Context) error {
			path := filepath.Join(configDir, markerFile)
			_, err := os.Lstat(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				return fmt.Errorf("look for %s: %w", path, err)
			}
			return fmt.Errorf("%s is left from an older flows, which ran serve and every step "+
				"outside the sandbox while it was there. Nothing reads it now: each workflow's steps "+
				"run in a sandbox of their own. Put sandbox = \"off\" in the file of each workflow "+
				"that needs all your access, restart serve, then remove %s", path, path)
		},
	}
}

// settingsFiles returns the names of the files in the settings dir under
// stateDir, sorted; none when the dir does not exist.
func settingsFiles(stateDir string) ([]string, error) {
	dir := app.SettingsDir(stateDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var names []string
	for _, ent := range entries {
		if !ent.IsDir() {
			names = append(names, ent.Name())
		}
	}
	return names, nil
}

// isSandboxed reports whether the steps of def run in a sandbox.
func isSandboxed(def config.Workflow) bool { return !def.SandboxOff }

// lastBytes returns the last n bytes of b as text, trimmed.
func lastBytes(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return strings.TrimSpace(string(b))
}
