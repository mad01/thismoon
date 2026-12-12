// Command events is a local event/audit log service: a CLI, an HTTP server with
// an embedded webkit web UI, and an MCP server, all over one JSONL log store
// that only serve writes (docs/adr/0037). It is a log that pushes nothing:
// readers follow it with their own cursor (docs/adr/0061).
package main

import (
	"fmt"
	"os"

	"github.com/mad01/thismoon/services/events/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "events:", err)
		os.Exit(1)
	}
}
