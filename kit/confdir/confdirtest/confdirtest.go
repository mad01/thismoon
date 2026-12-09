// Package confdirtest points every directory kit/confdir resolves inside a
// test's own home.
//
// Faking HOME alone is not enough. confdir honors XDG_CONFIG_HOME and
// XDG_STATE_HOME ahead of HOME, and GitHub's Linux runners export
// XDG_CONFIG_HOME while macOS does not. A test that fakes HOME alone passes
// on a laptop and reads the runner's real config in CI.
package confdirtest

import (
	"path/filepath"
	"testing"
)

// Isolate sets HOME to home for the rest of the test and pins the XDG
// config, state and cache roots under it, at the paths confdir falls back to
// when they are unset. They are pinned rather than emptied, so a fixture
// written under home is found whichever branch confdir takes.
func Isolate(t testing.TB, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
}
