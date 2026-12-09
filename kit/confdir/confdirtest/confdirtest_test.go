package confdirtest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/kit/confdir"
)

// TestIsolateOverridesRunnerRoots starts from the environment a Linux CI
// runner hands a test, XDG roots outside the fake home, and checks that
// every directory confdir resolves lands under home afterwards.
func TestIsolateOverridesRunnerRoots(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/runner/config")
	t.Setenv("XDG_STATE_HOME", "/runner/state")
	t.Setenv("XDG_CACHE_HOME", "/runner/cache")
	home := t.TempDir()

	Isolate(t, home)

	config, err := confdir.Dir("tool")
	if err != nil {
		t.Fatalf("confdir.Dir: %v", err)
	}
	if want := filepath.Join(home, ".config", "tool"); config != want {
		t.Errorf("confdir.Dir = %q, want %q", config, want)
	}
	state, err := confdir.StateDir("tool", confdir.LegacyDir{})
	if err != nil {
		t.Fatalf("confdir.StateDir: %v", err)
	}
	if want := filepath.Join(home, ".local", "state", "tool"); state != want {
		t.Errorf("confdir.StateDir = %q, want %q", state, want)
	}
	if got, want := os.Getenv("XDG_CACHE_HOME"), filepath.Join(home, ".cache"); got != want {
		t.Errorf("XDG_CACHE_HOME = %q, want %q", got, want)
	}
	if got, err := os.UserHomeDir(); err != nil || got != home {
		t.Errorf("os.UserHomeDir = %q, %v; want %q", got, err, home)
	}
}
