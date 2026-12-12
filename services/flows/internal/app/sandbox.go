package app

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/mad01/thismoon/services/flows/internal/atomicfile"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// LauncherName is the sandbox launcher serve finds on its own PATH, once,
// as it starts: the srtspec recipe links srt-run into ~/code/bin. flows
// doctor looks for it on its own PATH.
const LauncherName = "srt-run"

// envSandboxed is the variable srt-run sets in the command it starts. In
// serve's own env it means serve runs under srt, which can give a step no
// more than serve has.
const envSandboxed = "SRT_RUN"

// prepareSandboxes readies the sandbox of each workflow defs declares that
// is not off, and returns its flow.Launch by workflow name. It writes the
// workflow's settings to <stateDir>/sandbox/<label>.json, owner-only and
// atomic, and removes the files there that no such workflow declares.
//
// It fails closed, before it writes anything, when serve runs under srt,
// when a sandboxed workflow has no settings, and when one is declared and
// srt-run is not an executable on serve's PATH; and it fails when the
// settings dir is a link or not a directory (makeSettingsDir), or a
// settings file cannot be written. Each failure stops serve: no step may
// run outside the sandbox its workflow declares.
func prepareSandboxes(defs []config.Workflow, stateDir string) (map[string]flow.Launch, error) {
	if label, ok := os.LookupEnv(envSandboxed); ok {
		return nil, fmt.Errorf("flows: serve runs under srt (%s=%s), so it cannot sandbox "+
			"its steps; register flows serve without srt-run", envSandboxed, label)
	}
	var sandboxed []config.Workflow
	for _, def := range defs {
		if def.SandboxOff {
			continue
		}
		if len(def.Settings) == 0 {
			return nil, fmt.Errorf("flows: workflow %s is sandboxed but has no srt settings, "+
				"so its steps cannot start", def.Name)
		}
		sandboxed = append(sandboxed, def)
	}
	launcher, err := findLauncher(sandboxed)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Join(stateDir, sandboxDir))
	if err != nil {
		return nil, fmt.Errorf("flows: sandbox dir: %w", err)
	}
	if err := makeSettingsDir(dir); err != nil {
		return nil, err
	}
	launches := make(map[string]flow.Launch, len(sandboxed))
	for _, def := range sandboxed {
		path := filepath.Join(dir, settingsFile(def))
		if err := atomicfile.Write(path, def.Settings); err != nil {
			return nil, fmt.Errorf(
				"flows: workflow %s: write its sandbox settings: %w",
				def.Name,
				err,
			)
		}
		launches[def.Name] = flow.Launch{Launcher: launcher, Settings: path}
	}
	if err := removeStaleSettings(dir, launches); err != nil {
		return nil, err
	}
	return launches, nil
}

// makeSettingsDir makes dir, the settings dir, owner-only when it is
// missing, and refuses it when it is a link or not a directory: serve
// would write the settings its steps launch under wherever the link leads.
func makeSettingsDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("flows: sandbox dir: %w", err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("flows: sandbox dir: %w", err)
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("flows: sandbox dir %s is a link; serve writes the settings its steps "+
			"launch under there, so it must be a directory of its own: remove the link, and serve "+
			"makes the dir", dir)
	case !info.IsDir():
		return fmt.Errorf("flows: sandbox dir %s is not a directory; remove it, and serve makes "+
			"the dir", dir)
	}
	return nil
}

// findLauncher returns the absolute path of srt-run on serve's PATH, or
// "" when no workflow of sandboxed needs it.
func findLauncher(sandboxed []config.Workflow) (string, error) {
	if len(sandboxed) == 0 {
		return "", nil
	}
	path, err := exec.LookPath(LauncherName)
	if err == nil && !filepath.IsAbs(path) {
		err = errors.New("found at a relative path")
	}
	if err != nil {
		return "", fmt.Errorf("flows: workflow %s is sandboxed, and %s is not an executable on "+
			"serve's PATH (%w); add the directory srt-run is in to serve's PATH", sandboxed[0].Name,
			LauncherName, err)
	}
	return path, nil
}

// settingsFile is the name of def's settings file: its sandbox label and
// .json, since srt-run takes the label from the file's name.
func settingsFile(def config.Workflow) string {
	return def.SandboxLabel() + ".json"
}

// SettingsDir returns the directory under stateDir that serve writes the
// srt settings of each sandboxed workflow to as it starts. Once serve has
// started, it holds those files and no other.
func SettingsDir(stateDir string) string {
	return filepath.Join(stateDir, sandboxDir)
}

// SettingsPath returns the file in SettingsDir(stateDir) that holds the
// srt settings of the sandboxed workflow def.
func SettingsPath(stateDir string, def config.Workflow) string {
	return filepath.Join(SettingsDir(stateDir), settingsFile(def))
}

// removeStaleSettings removes each file in dir that is not the settings
// file of a workflow in launches: a workflow removed or turned off since,
// or a temp file a crash left. A directory there stays.
func removeStaleSettings(dir string, launches map[string]flow.Launch) error {
	keep := make(map[string]bool, len(launches))
	for _, l := range launches {
		keep[filepath.Base(l.Settings)] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("flows: sandbox dir: %w", err)
	}
	for _, ent := range entries {
		if ent.IsDir() || keep[ent.Name()] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, ent.Name())); err != nil {
			return fmt.Errorf("flows: remove stale sandbox settings: %w", err)
		}
		log.Printf("flows: removed %s from %s: no sandboxed workflow declares it", ent.Name(), dir)
	}
	return nil
}
