// Package sealtest runs a csl test binary sealed off from the user's own
// config and state. csl keeps state in ~/.config/csl whenever that folder
// holds an index, whatever XDG_STATE_HOME says, so a test that moves only
// the XDG roots still writes into the real index, PID file and log. Main
// moves HOME as well, which moves that legacy folder with it.
//
// csl.GuardTestPath is the other half: a test that resolves the state or
// config directory outside the temp folder panics, so a package that needs
// this seal and lacks it fails instead of writing to the user's machine.
package sealtest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Main runs the package's tests sealed and exits with their status. Call it
// from TestMain:
//
//	func TestMain(m *testing.M) { sealtest.Main(m) }
func Main(m *testing.M) {
	os.Exit(run(m))
}

// run seals the environment, runs the tests and removes the sealed root.
func run(m *testing.M) int {
	root, err := seal()
	if err != nil {
		fmt.Fprintf(os.Stderr, "sealtest: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(root) }()
	return m.Run()
}

// seal points HOME at a fresh folder under the temp folder, with
// XDG_CONFIG_HOME and XDG_STATE_HOME inside it, unsets CSL_CONFIG, and
// returns the folder. The XDG folders get short names so the search
// server's socket under the state folder stays inside the 104-byte limit
// macOS puts on a Unix socket path.
func seal() (string, error) {
	root, err := os.MkdirTemp("", "csl-")
	if err != nil {
		return "", fmt.Errorf("create sealed home: %w", err)
	}
	env := map[string]string{
		"HOME":            root,
		"XDG_CONFIG_HOME": filepath.Join(root, "config"),
		"XDG_STATE_HOME":  filepath.Join(root, "state"),
	}
	for key, value := range env {
		if err := os.Setenv(key, value); err != nil {
			return "", fmt.Errorf("set %s: %w", key, err)
		}
	}
	if err := os.Unsetenv(configEnv); err != nil {
		return "", fmt.Errorf("unset %s: %w", configEnv, err)
	}
	return root, nil
}

// configEnv is config.PathEnv, named here because sealtest imports no csl
// package: every package can then seal its tests without an import cycle.
const configEnv = "CSL_CONFIG"
