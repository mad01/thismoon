// Package cli is the flows command tree: serve, the run commands that talk
// to it (start, send, cancel, get, list, wait, status), and doctor, docs
// and version.
package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/confdir"
	"github.com/mad01/thismoon/kit/envdefault"
	"github.com/mad01/thismoon/services/flows"
)

var (
	flagPort      int
	flagStateDir  string
	flagConfigDir string
)

// defaultConfigDirFallback is the config directory when the home directory
// cannot be resolved; PersistentPreRunE then fails with that as the cause.
const defaultConfigDirFallback = "~/.config/flows"

var rootCmd = &cobra.Command{
	Use:   "flows",
	Short: "Run declared workflows: durable runs of commands and named waits",
	Long: fmt.Sprintf(`flows is the local service that runs declared workflows: durable runs of
commands and named waits, started by events. serve runs them and answers a
JSON API on http://localhost:%d; the run commands are clients of that API,
so serve must be running for them.

Subcommands:
  serve    Run the workflows, follow the events feed, answer the HTTP API.
  start    Start a run of a workflow and print its id.
  send     Send a value to a wait step of a run.
  cancel   Cancel a run.
  get      Print a run as JSON.
  list     List runs, oldest first.
  wait     Wait until a run reaches a wait step or finishes. Exits 0 also on
           a timeout, and %d when serve shut down mid-wait or was not
           reachable.
  status   Print the state of the running serve.
  doctor   Check serve, the state directory and version skew, then the
           config, the events service, the feed, the run directories,
           changed steps and the last prune pass.
  docs     Print the operating doc.
  version  Print the build version.`, flows.DefaultPort, exitWaitAgain),
	// A failed call is a diagnosis ("serve not reachable"), not a usage
	// mistake; main prints the error once and nothing dumps the help text.
	SilenceUsage:  true,
	SilenceErrors: true,
}

func init() {
	rootCmd.PersistentFlags().IntVar(&flagPort, "port",
		envdefault.Int("FLOWS_PORT", flows.DefaultPort),
		"port the HTTP server listens on / doctor probes (env FLOWS_PORT)")
	rootCmd.PersistentFlags().StringVar(&flagStateDir, "state-dir", defaultStateDir(),
		"directory holding the flows state (env FLOWS_STATE_DIR)")
	rootCmd.PersistentFlags().StringVar(&flagConfigDir, "config", defaultConfigDir(),
		"directory holding config.toml and workflows/*.toml")
	// Expand a leading ~ before any subcommand runs: env vars reach Go
	// without shell expansion (launchd doesn't run through a shell).
	rootCmd.PersistentPreRunE = func(_ *cobra.Command, _ []string) error {
		for _, dir := range []*string{&flagStateDir, &flagConfigDir} {
			expanded, err := confdir.Expand(*dir)
			if err != nil {
				return err
			}
			*dir = expanded
		}
		return nil
	}
}

// Execute runs the root command and returns any error for main to print.
func Execute() error {
	return rootCmd.Execute()
}

// defaultConfigDir resolves the config directory: $XDG_CONFIG_HOME/flows,
// or ~/.config/flows (kit/confdir).
func defaultConfigDir() string {
	dir, err := confdir.Dir(flows.Component)
	if err != nil {
		return defaultConfigDirFallback
	}
	return dir
}

// defaultStateDir resolves the state directory: FLOWS_STATE_DIR when set,
// otherwise the XDG state directory ($XDG_STATE_HOME/flows, or
// flows.DefaultStateDir). A home directory that cannot be resolved leaves the
// ~-prefixed default here; PersistentPreRunE then fails with that as the
// cause.
func defaultStateDir() string {
	if v := envdefault.String("FLOWS_STATE_DIR", ""); v != "" {
		return v
	}
	dir, err := confdir.StateDir(flows.Component, confdir.LegacyDir{})
	if err != nil {
		return flows.DefaultStateDir
	}
	return dir
}
