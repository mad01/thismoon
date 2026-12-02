package csl

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultBaseURLMatchesDefaultPort keeps the documented constant and the
// derivation in sync: DefaultBaseURL is what BaseURLForPort must produce for
// DefaultPort, or the two answers drift apart.
func TestDefaultBaseURLMatchesDefaultPort(t *testing.T) {
	if got := BaseURLForPort(DefaultPort); got != DefaultBaseURL {
		t.Errorf(
			"BaseURLForPort(%d) = %q, want DefaultBaseURL %q",
			DefaultPort,
			got,
			DefaultBaseURL,
		)
	}
}

func TestResolvedPort(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want int
	}{
		{name: "unset falls back", want: DefaultPort},
		{name: "env wins", env: "9424", want: 9424},
		{name: "unparseable falls back", env: "nope", want: DefaultPort},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(PortEnv, tc.env)
			if got := ResolvedPort(); got != tc.want {
				t.Errorf("ResolvedPort() = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestStateDirKeepsExistingInstall is the migration contract: a machine that
// has an index under ~/.config/csl keeps writing there, so upgrading costs no
// re-index. A fresh machine lands under the XDG state root.
func TestStateDirKeepsExistingInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	legacy := filepath.Join(home, ".config", "csl")
	if err := os.MkdirAll(filepath.Join(legacy, LegacyStateProbe), 0o755); err != nil {
		t.Fatalf("create legacy index: %v", err)
	}
	got, err := StateDir()
	if err != nil {
		t.Fatalf("StateDir() error: %v", err)
	}
	if got != legacy {
		t.Errorf("StateDir() = %q, want the existing %q", got, legacy)
	}

	if err := os.RemoveAll(legacy); err != nil {
		t.Fatalf("remove legacy dir: %v", err)
	}
	got, err = StateDir()
	if err != nil {
		t.Fatalf("StateDir() error: %v", err)
	}
	if want := filepath.Join(home, ".local", "state", "csl"); got != want {
		t.Errorf("StateDir() = %q on a fresh install, want %q", got, want)
	}
}

// TestStateDirIgnoresProvisionedLegacyDir is the flaw the probe fixes: the
// fleet recipe symlinks config.yaml into ~/.config/csl on every machine, so a
// bare directory test would pin even a machine that has never indexed
// anything to the pre-split location, and no fleet machine could ever adopt
// the state directory.
func TestStateDirIgnoresProvisionedLegacyDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	legacy := filepath.Join(home, ".config", "csl")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatalf("create legacy dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "config.yaml"), []byte("dirs: []\n"), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	got, err := StateDir()
	if err != nil {
		t.Fatalf("StateDir() error: %v", err)
	}
	if want := filepath.Join(home, ".local", "state", "csl"); got != want {
		t.Errorf("StateDir() = %q with only a config file in the legacy dir, want %q", got, want)
	}
}

// TestGuardTestPath: in a test binary a csl directory outside the temp
// folder panics and one inside it passes. A folder that only shares the
// temp folder's name as a prefix is outside.
func TestGuardTestPath(t *testing.T) {
	tmp := filepath.Clean(os.TempDir())
	tests := []struct {
		name   string
		path   string
		panics bool
	}{
		{name: "temp folder", path: tmp},
		{name: "below it", path: filepath.Join(tmp, "x", "csl")},
		{name: "shares its prefix", path: tmp + "-other/csl", panics: true},
		{name: "a home", path: "/home-of-nobody/.config/csl", panics: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if panicked := recover() != nil; panicked != tc.panics {
					t.Errorf("GuardTestPath(%q) panicked = %v, want %v", tc.path, panicked, tc.panics)
				}
			}()
			GuardTestPath("state directory", tc.path)
		})
	}
}

// TestStateDirGuardsRealHome: a test that leaves HOME on a folder outside
// the temp folder panics at StateDir instead of using the directory there.
func TestStateDirGuardsRealHome(t *testing.T) {
	t.Setenv("HOME", "/home-of-nobody")
	t.Setenv("XDG_STATE_HOME", "")
	defer func() {
		if recover() == nil {
			t.Error("StateDir() resolved under /home-of-nobody without a panic")
		}
	}()
	_, _ = StateDir()
}

func TestStatePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")

	got, err := StatePath("search-index")
	if err != nil {
		t.Fatalf("StatePath() error: %v", err)
	}
	if want := filepath.Join(home, ".local", "state", "csl", "search-index"); got != want {
		t.Errorf("StatePath() = %q, want %q", got, want)
	}
}

// TestStateDirForDocs checks the doc rendering collapses the home prefix;
// operating.md reads better with ~ than with a machine's real home.
func TestStateDirForDocs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")

	if got, want := stateDirForDocs(), "~/.local/state/csl"; got != want {
		t.Errorf("stateDirForDocs() = %q, want %q", got, want)
	}

	outside := t.TempDir()
	t.Setenv("XDG_STATE_HOME", outside)
	if got, want := stateDirForDocs(), filepath.Join(outside, "csl"); got != want {
		t.Errorf("stateDirForDocs() = %q outside home, want the absolute %q", got, want)
	}

	// Naming the directory touches nothing in it, so the render passes the
	// test guard wherever HOME points: the CLI renders it into its help text
	// while its package loads, before TestMain can seal anything.
	t.Setenv("HOME", "/home-of-nobody")
	t.Setenv("XDG_STATE_HOME", "")
	if got, want := stateDirForDocs(), "~/.local/state/csl"; got != want {
		t.Errorf("stateDirForDocs() = %q with HOME outside the temp folder, want %q", got, want)
	}
}
