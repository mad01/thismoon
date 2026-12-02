package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/mcpserver"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
)

var (
	semanticDocsLimitFlag int
	semanticDocsRepoFlag  string
	semanticDocsPathFlag  string
	semanticDocsJSONFlag  bool
)

var semanticDocsCmd = &cobra.Command{
	Use:   "docs <question>",
	Short: "Search the configured docs sources by meaning",
	Long: `Search the docs index: the markdown of the repos and folders listed under
semantic.docs.sources in config.yaml, split into sections and embedded with
the docs model (qwen3-embedding:0.6b by default). It never holds code; for
exact words use 'csl search'.

The docs index is off by default: set semantic.docs.enabled: true beside the
sources to turn it on. While it is off this command says so and exits 1.

Results are files, best first, each with its best sections: the heading trail,
the line range, the score and the start of the section's text.

Build the index first, and again after changing the sources or the model:

  csl index --docs

A search keeps the index fresh for small edits: before it answers it embeds
up to ` + strconv.Itoa(semantic.DocsRefreshMaxFiles) + ` files changed since the build, ` +
	strconv.Itoa(semantic.DocsRefreshMaxBytes>>10) + ` KB together (about 3 s at most), and drops
removed ones. With more changed, or the model not ready, it answers from
the index as built, still dropping removed ones; with another index run
holding the lock, it answers from what it embedded without saving it.
Either way the note gives the count.

Examples:
  csl semantic docs "what is our rule for retries"
  csl semantic docs "why did we pick postgres" --path docs/adr/
  csl semantic docs "on-call handover" --repo acme/standards --json`,
	Args: cobra.MaximumNArgs(1),
	RunE: runSemanticDocs,
}

func init() {
	semanticDocsCmd.Flags().
		IntVar(&semanticDocsLimitFlag, "limit", semantic.DefaultDocsLimit, "maximum number of files")
	semanticDocsCmd.Flags().
		StringVar(&semanticDocsRepoFlag, "repo", "", "case-insensitive regex matched against the source's org/repo name")
	semanticDocsCmd.Flags().
		StringVar(&semanticDocsPathFlag, "path", "", "repo-relative folder (the files under it) or file, such as docs/adr/")
	semanticDocsCmd.Flags().BoolVar(&semanticDocsJSONFlag, "json", false, "output as JSON")
	semanticCmd.AddCommand(semanticDocsCmd)
}

func runSemanticDocs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return fmt.Errorf(
			"question is required\n\nUsage: csl semantic docs <question>\nRun 'csl semantic docs --help' for examples",
		)
	}
	out, err := mcpserver.DocsSearch(context.Background(), mcpserver.DocsSearchRequest{
		Query: args[0],
		Limit: semanticDocsLimitFlag,
		Repo:  semanticDocsRepoFlag,
		Path:  semanticDocsPathFlag,
	})
	if err != nil {
		return err
	}
	if semanticDocsJSONFlag {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	if !out.Available {
		// Nothing to search is the answer, not a failure: say why on stderr.
		fmt.Fprintln(cmd.ErrOrStderr(), mcpserver.RenderDocsText(out))
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), mcpserver.RenderDocsText(out))
	return nil
}
