// Command flows is the local service that runs declared workflows: `flows
// serve` runs them, and the run commands talk to it over its HTTP API.
package main

import (
	"fmt"
	"os"

	"github.com/mad01/thismoon/services/flows/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "flows:", err)
		os.Exit(cli.ExitCode(err))
	}
}
