package cli

import (
	"context"
	"fmt"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/agentdoc"
	"github.com/mad01/thismoon/services/csl"
	"github.com/mad01/thismoon/services/csl/internal/ask"
	"github.com/mad01/thismoon/services/csl/internal/mcpserver"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Start the csl MCP stdio server for Claude Code and other MCP clients",
	Long: `Start an MCP (Model Context Protocol) stdio server that exposes csl
functionality as native tools for Claude Code and other MCP clients.

The server reads JSON-RPC requests from stdin and writes responses to stdout,
then exits when the client closes stdin. No daemon, no port, just subprocess
IPC spawned per session by the MCP client.

Tools exposed:
  csl_repo_lookup       Resolve a repo name to its local checkout path
  csl_repo_info         Report git health and index staleness for a repo
  csl_repo_health       Fleet-wide sweep for uncommitted or unpushed work
  csl_repo_pull         Fast-forward git pull with safety checks
  csl_repo_reindex      Rebuild the zoekt index for a single repo
  csl_search            Search code across locally checked-out repos
  csl_search_multi      Run up to ten independent searches in one call
  csl_ask               Answer a question over the files a search selects, through a worker model
  csl_count             Count matches grouped by repo or language
  csl_query_validate    Validate a zoekt query before running it
  csl_semantic_search   Search by meaning over the vector index
  csl_hybrid_search     Lexical + semantic, fused by RRF
  csl_docs_search       Search the configured docs sources' markdown by meaning
  csl_read              Read a file from a named local repo
  csl_ls                List files and directories in a repo
  csl_outline           Rank a repo's definitions by cross-file references
  csl_show_file         Open a file section for the user in the web UI
  csl_index_info        Index-wide health in one call
  csl_doctor            Run the csl self-checks and return them as JSON

csl_semantic_search and csl_hybrid_search are only registered when
semantic.enabled is true in config.yaml, and csl_docs_search only when
semantic.docs.enabled is true and semantic.docs.sources lists at least one
source; with all three off the server exposes the other sixteen tools.

` + agentdoc.RegistrationSnippet(csl.Facts()) + `

Smoke test the stdio transport:
  printf '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}\n{"jsonrpc":"2.0","id":2,"method":"tools/list"}\n' | csl mcp`,
	RunE: runMCP,
}

func init() {
	rootCmd.AddCommand(mcpCmd)
}

func runMCP(_ *cobra.Command, _ []string) error {
	// An unreadable config is reported on stderr (the stdio transport's log
	// channel) and leaves semantic search off: the server still serves
	// lexical search and csl_doctor, which is the tool that diagnoses the
	// config problem. csl_ask loads the config on every call, so it fails too
	// and is not marked alwaysLoad.
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "csl mcp: load config: %v (semantic tools hidden)\n", err)
	}
	server := mcpserver.New(buildinfo.Get().Version, mcpOptions(cfg, err))
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintf(os.Stderr, "csl mcp: %v\n", err)
		return err
	}
	return nil
}

// mcpOptions derives the server's tool gates from cfg, which is nil when
// loading it failed with loadErr: the semantic and docs switches come from
// the config's own accessors, so the tool list follows them exactly.
func mcpOptions(cfg *config.Config, loadErr error) mcpserver.Options {
	return mcpserver.Options{
		SemanticEnabled:   cfg.SemanticEnabled(),
		DocsEnabled:       cfg.DocsEnabled(),
		AskWorkerResolved: loadErr == nil && askWorkerResolves(cfg),
	}
}

// askWorkerResolves reports whether a csl_ask worker backend resolves from
// the ask keys, once at startup. A failure is no error here: it means this
// machine has no backend, and a csl_ask call names what to set.
func askWorkerResolves(cfg *config.Config) bool {
	_, err := ask.NewWorker(ask.SettingsFrom(cfg), nil)
	return err == nil
}
