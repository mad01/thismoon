package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/flows"
)

// TestServiceFlagsReachEverySubcommand: doctor must probe the port and state
// directory serve was given, so both flags are persistent and every
// subcommand resolves them the same way.
func TestServiceFlagsReachEverySubcommand(t *testing.T) {
	for _, name := range []string{"serve", "doctor", "docs", "version"} {
		cmd, _, err := rootCmd.Find([]string{name})
		if err != nil {
			t.Fatalf("find %q: %v", name, err)
		}
		if cmd.Name() != name {
			t.Fatalf("looking up %q resolved to %q", name, cmd.Name())
		}
		for _, flag := range []string{"port", "state-dir", "config"} {
			if cmd.InheritedFlags().Lookup(flag) == nil {
				t.Errorf("%s does not accept --%s", name, flag)
			}
		}
	}
}

// TestPersistentPreRunExpandsStateDir: FLOWS_STATE_DIR reaches a
// launchd-supervised flows without shell expansion, so a literal "~" has to
// be resolved before a subcommand opens the directory.
func TestPersistentPreRunExpandsStateDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	saved := flagStateDir
	t.Cleanup(func() { flagStateDir = saved })
	flagStateDir = flows.DefaultStateDir

	if err := rootCmd.PersistentPreRunE(rootCmd, nil); err != nil {
		t.Fatalf("PersistentPreRunE: %v", err)
	}
	if want := filepath.Join(home, ".local", "state", "flows"); flagStateDir != want {
		t.Errorf("flagStateDir = %q, want %q", flagStateDir, want)
	}
}

// TestPersistentPreRunExpandsConfigDir: a "~" in --config is the home
// directory, as for --state-dir.
func TestPersistentPreRunExpandsConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	saved := flagConfigDir
	t.Cleanup(func() { flagConfigDir = saved })
	flagConfigDir = "~/.config/flows"

	if err := rootCmd.PersistentPreRunE(rootCmd, nil); err != nil {
		t.Fatalf("PersistentPreRunE: %v", err)
	}
	if want := filepath.Join(home, ".config", "flows"); flagConfigDir != want {
		t.Errorf("flagConfigDir = %q, want %q", flagConfigDir, want)
	}
}

// TestDefaultConfigDir pins where the config directory resolves:
// XDG_CONFIG_HOME first, then ~/.config/flows.
func TestDefaultConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	xdg := t.TempDir()

	t.Setenv("XDG_CONFIG_HOME", xdg)
	if got, want := defaultConfigDir(), filepath.Join(xdg, "flows"); got != want {
		t.Errorf("with XDG_CONFIG_HOME: defaultConfigDir() = %q, want %q", got, want)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	if got, want := defaultConfigDir(), filepath.Join(home, ".config", "flows"); got != want {
		t.Errorf("with no XDG_CONFIG_HOME: defaultConfigDir() = %q, want %q", got, want)
	}
}

// TestDefaultStateDir pins where the state directory resolves:
// FLOWS_STATE_DIR first, then XDG_STATE_HOME, then ~/.local/state/flows.
func TestDefaultStateDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	xdg := t.TempDir()

	t.Setenv("FLOWS_STATE_DIR", "/srv/flows")
	t.Setenv("XDG_STATE_HOME", xdg)
	if got := defaultStateDir(); got != "/srv/flows" {
		t.Errorf("with FLOWS_STATE_DIR: defaultStateDir() = %q, want /srv/flows", got)
	}

	t.Setenv("FLOWS_STATE_DIR", "")
	if got, want := defaultStateDir(), filepath.Join(xdg, "flows"); got != want {
		t.Errorf("with XDG_STATE_HOME: defaultStateDir() = %q, want %q", got, want)
	}

	t.Setenv("XDG_STATE_HOME", "")
	if got, want := defaultStateDir(), filepath.Join(home, ".local", "state", "flows"); got != want {
		t.Errorf("with neither: defaultStateDir() = %q, want %q", got, want)
	}
}

// TestDocsRenders runs `flows docs`: the operating doc renders with the
// default base URL filled in.
func TestDocsRenders(t *testing.T) {
	out, err := execute(t, "docs")
	if err != nil {
		t.Fatalf("flows docs: %v", err)
	}
	for _, want := range []string{"# operating flows", flows.Facts().BaseURL, "flows doctor"} {
		if !strings.Contains(out, want) {
			t.Errorf("flows docs output lacks %q", want)
		}
	}
}
