// Package flows holds the flows component identity: the embedded operating
// doc and the mechanical facts it renders with. internal/cli reads from here,
// so the doc and the defaults the code uses cannot drift apart
// (docs/adr/0009).
package flows

import (
	_ "embed"
	"fmt"

	"github.com/mad01/moon-kit/agentdoc"
)

// OperatingDoc is the operating doc template (operating.md), embedded at
// build time. Render it with agentdoc.Render and Facts().
//
//go:embed operating.md
var OperatingDoc string

// Component is the name flows resolves its config and state directories
// under (moon-kit/confdir).
const Component = "flows"

// DefaultPort is the port `flows serve` listens on when FLOWS_PORT and
// --port are both unset. The server binds to loopback only.
const DefaultPort = 7434

// DefaultStateDir is where flows keeps its state when FLOWS_STATE_DIR and
// XDG_STATE_HOME are both unset. The leading ~ is expanded at runtime by the
// CLI, never at build time.
const DefaultStateDir = "~/.local/state/flows"

// Facts returns the mechanical facts rendered into OperatingDoc and the
// doctor output.
func Facts() agentdoc.Facts {
	return agentdoc.Facts{
		Name:      Component,
		Bin:       Component,
		Purpose:   "local service that runs declared workflows: durable runs of command steps and named waits",
		BaseURL:   fmt.Sprintf("http://localhost:%d", DefaultPort),
		StorePath: DefaultStateDir,
		HasDoctor: true,
	}
}
