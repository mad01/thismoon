package sealtest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
)

// TestSealMovesLegacyState: HOME holds a legacy index, as on a machine
// that predates the config/state split. Moving XDG_STATE_HOME alone leaves
// csl's state there; the seal moves the state directory and the config file
// into its own root.
func TestSealMovesLegacyState(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, ".config", "csl")
	if err := os.MkdirAll(filepath.Join(legacy, csl.LegacyStateProbe), 0o755); err != nil {
		t.Fatal(err)
	}
	keepEnv(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv(config.PathEnv, "")
	config.SetPath("")

	if dir, err := csl.StateDir(); err != nil || dir != legacy {
		t.Fatalf("StateDir() before the seal = %q, %v; want the legacy %q", dir, err, legacy)
	}

	root, err := seal()
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	if dir, err := csl.StateDir(); err != nil || dir != filepath.Join(root, "state", "csl") {
		t.Errorf("StateDir() = %q, %v; want it under the sealed root %q", dir, err, root)
	}
	want := filepath.Join(root, "config", "csl", "config.yaml")
	if path, err := config.Path(); err != nil || path != want {
		t.Errorf("config.Path() = %q, %v; want %q", path, err, want)
	}
}

// TestSealUnsetsConfigEnv: a CSL_CONFIG exported in the shell that runs the
// tests would point every test at that file, so the seal drops it.
func TestSealUnsetsConfigEnv(t *testing.T) {
	keepEnv(t)
	t.Setenv(config.PathEnv, "/from/the/shell.yaml")
	root, err := seal()
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if value, set := os.LookupEnv(config.PathEnv); set {
		t.Errorf("%s = %q after the seal, want it unset", config.PathEnv, value)
	}
}

// keepEnv records every variable seal changes, so the test's cleanup
// restores them.
func keepEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", config.PathEnv} {
		t.Setenv(key, os.Getenv(key))
	}
}
