// Package mcpserver exposes csl search/repo/read functionality as MCP tools
// over stdio. Each tool handler is a thin adapter over the same internal
// packages that back the cobra commands — see internal/cli/{search,count,
// query,read,repo}.go for the canonical implementations.
//
// The handlers reuse the existing search daemon (via the daemon.*Via
// helpers) so zoekt index shards stay mmap'd across MCP calls, exactly
// as they do for the cobra commands.
package mcpserver

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mad01/thismoon/kit/agentdoc"
	"github.com/mad01/thismoon/services/csl"
)

// Name is the MCP server name advertised during the initialize handshake.
const Name = "csl"

// alwaysLoadKey is the tool _meta key Claude Code reads to load a tool's
// full schema at session start instead of deferring it behind tool search.
// Only the tools nearly every session calls set it, since each loaded schema
// costs context in every session whether or not the tool is used. csl_ask
// is the one exception (registerAskTools says why).
const alwaysLoadKey = "anthropic/alwaysLoad"

// Options carries the parts of csl's config the tool set depends on, so the
// caller resolves config once and New stays free of file I/O.
type Options struct {
	// SemanticEnabled mirrors semantic.enabled from config.yaml. When it is
	// false the semantic and hybrid tools are not registered at all, so a
	// client never sees a tool that would answer available=false on a machine
	// with no embedding backend. The web UI gates its modes the same way.
	SemanticEnabled bool
	// DocsEnabled mirrors config.Config.DocsEnabled: semantic.docs.enabled
	// with at least one source. Only then is csl_docs_search registered; it
	// is independent of SemanticEnabled, since the docs index has its own
	// model and its own store.
	DocsEnabled bool
	// AskWorkerResolved says a csl_ask worker backend resolved from the
	// ask keys when the server started. Only then is csl_ask alwaysLoad: on a
	// machine with no backend every call would fail naming what to set, so
	// the tool stays registered but deferred behind tool search.
	AskWorkerResolved bool
}

// New returns a fully wired MCP server with every csl_* tool registered that
// opts allows. The caller is responsible for running it against a transport,
// typically &mcp.StdioTransport{} from the `csl mcp` cobra subcommand.
func New(version string, opts Options) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    Name,
		Version: version,
	}, &mcp.ServerOptions{Instructions: agentdoc.Instructions(csl.Facts())})

	registerRepoTools(s)
	registerSearchTools(s)
	registerSearchMultiTools(s)
	registerAskTools(s, opts.AskWorkerResolved)
	if opts.SemanticEnabled {
		registerSemanticTools(s)
		registerHybridTools(s)
	}
	if opts.DocsEnabled {
		registerDocsTools(s)
	}
	registerReadTools(s)
	registerOutlineTools(s)
	registerShowTools(s)
	registerInfoTools(s)
	registerDoctorTools(s)

	return s
}
