package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/lexical"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/worktree"
)

var (
	countJSONFlag    bool
	countRepoFlag    string
	countLangFlag    string
	countGroupByFlag string
	countNamesFlag   bool
	countDocsFlag    bool
	countWorktree    worktreeFlags
)

// ensureCountDaemon starts the search daemon a count asks first. Tests
// replace it to keep the count in-process.
var ensureCountDaemon = daemon.EnsureDaemon

var countCmd = &cobra.Command{
	Use:   "count <pattern>",
	Short: "Count matches across indexed repositories",
	Long: `Count matches for a pattern across all indexed repositories.

Results can be grouped by repo or language. Without --group-by,
a single total count is returned. With --group-by and --names, only the
group names print, one per line and no total, so the output is a list a
shell pipe can take as is. Unlike 'csl search', a count has no result
cap: every matching repo is listed.

Repos in the count's scope that the index never held are indexed before
it counts, as in 'csl search'. While another index build holds the sync
lock, a stderr line says how many repos it counts without.

Examples:
  csl count "TODO"
  csl count "func.*Error" --group-by repo
  csl count "import" --lang go --group-by language
  csl count "uses: .*/deploy" --group-by repo --names
  csl count "FIXME" --repo thismoon --json
  csl count "TODO" --worktree ~/.worktrees/thismoon/my-branch
  csl count "retention" --docs --group-by repo

With --worktree, the count covers that linked worktree alone, from its own
index (see 'csl search --help'). Inside a worktree, a --repo that selects
only its repo counts the worktree too; --no-worktree counts the main index.

--docs keeps the count to the markdown of the docs sources listed under
semantic.docs.sources, the files 'csl search --docs' searches. It needs no
embedding model and works with semantic.docs.enabled off. --repo and --lang
narrow it further. A listed source that is not in the index is named on
stderr and the others still count. It counts the main index, so it takes
no --worktree.`,
	Args: cobra.ExactArgs(1),
	RunE: runCount,
}

func init() {
	countCmd.Flags().BoolVar(&countJSONFlag, "json", false, "output as JSON")
	countCmd.Flags().
		StringVarP(&countRepoFlag, "repo", "r", "", "restrict to repo names matching this case-insensitive regex (a plain substring also works)")
	countCmd.Flags().StringVarP(&countLangFlag, "lang", "l", "", "filter to a specific language")
	countCmd.Flags().StringVar(&countGroupByFlag, "group-by", "", "group counts by: repo, language")
	countCmd.Flags().
		BoolVar(&countNamesFlag, "names", false, "with --group-by: print only the group names, one per line")
	countCmd.Flags().
		BoolVar(&countDocsFlag, "docs", false, "keep the count to the markdown of the docs sources (semantic.docs.sources); needs no model")
	countWorktree.register(countCmd)
	countCmd.MarkFlagsMutuallyExclusive("docs", "worktree")
	rootCmd.AddCommand(countCmd)
}

type countJSON struct {
	Total   int                  `json:"total"`
	Results []search.CountResult `json:"results,omitempty"`
}

func runCount(cmd *cobra.Command, args []string) error {
	pattern := args[0]

	if countNamesFlag && countGroupByFlag == "" {
		return fmt.Errorf("--names needs --group-by repo or --group-by language")
	}
	if m := lexical.CheckShape(pattern, cliSurface); m != nil {
		return m
	}

	// The repo filter is widened to case-insensitive, as csl search's is.
	opts := search.CountOptions{
		Pattern:    pattern,
		RepoFilter: lexical.RepoFilter(countRepoFlag),
		Lang:       countLangFlag,
		GroupBy:    countGroupByFlag,
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	// --docs counts in the main index: the docs sources are main checkouts,
	// so a --repo that selects the worktree's repo does not pick it.
	if !countDocsFlag {
		choice, err := countWorktree.choose(cfg, countRepoFlag)
		if err != nil {
			return err
		}
		if choice != nil {
			return countWorktreeIndex(cmd, cfg, choice, opts)
		}
	}
	repos, dropped, err := cfg.DiscoverReposReport()
	if err != nil {
		return err
	}
	docs, err := docsScope(cmd, countDocsFlag, cfg, repos, dropped)
	if err != nil {
		return err
	}
	if docs != nil {
		if opts, err = docs.ApplyCount(opts); err != nil {
			return err
		}
	}
	return countMainIndex(cmd, cfg, repos, docs, opts)
}

// countMainIndex counts in the main index. It first builds the repos of the
// count's scope the index never held, as csl search does, and when it built
// any it counts in-process: the daemon loads new shards only once its
// directory watcher sees them. Otherwise it counts through the daemon when
// it runs and in-process without one.
func countMainIndex(
	cmd *cobra.Command,
	cfg *config.Config,
	repos []finder.Repo,
	docs *lexical.DocsScope,
	opts search.CountOptions,
) error {
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		return err
	}
	plan, err := planIndex(indexDir, repos, docs, countRepoFlag)
	if err != nil {
		return err
	}
	built, err := buildMissing(cmd.ErrOrStderr(), cfg, indexDir, plan, "counting")
	if err != nil {
		return err
	}
	if !built {
		if results, total, ok := countViaDaemon(cmd, indexDir, opts); ok {
			return printCount(cmd.OutOrStdout(), results, total)
		}
	}
	results, total, err := search.Count(context.Background(), indexDir, opts)
	if err != nil {
		return err
	}
	return printCount(cmd.OutOrStdout(), results, total)
}

// countViaDaemon counts through the search daemon, starting it when none
// answers. It reports false when no daemon starts or the daemon's count
// fails, which it says on stderr, and the caller counts in-process.
func countViaDaemon(
	cmd *cobra.Command,
	indexDir string,
	opts search.CountOptions,
) ([]search.CountResult, int, bool) {
	socketPath := daemon.DefaultSocketPath()
	if err := ensureCountDaemon(indexDir, socketPath); err != nil {
		return nil, 0, false
	}
	results, total, err := daemon.CountVia(context.Background(), socketPath, opts)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "daemon count failed, falling back: %v\n", err)
		return nil, 0, false
	}
	return results, total, true
}

// countWorktreeIndex counts in one linked worktree's own index, in-process:
// the daemon serves the main index only. The index is brought up to date
// first, and the repo filter is not applied, since the worktree is the only
// repo.
func countWorktreeIndex(
	cmd *cobra.Command,
	cfg *config.Config,
	choice *worktreeChoice,
	opts search.CountOptions,
) error {
	choice.announce(cmd.ErrOrStderr())
	idx, err := worktree.Ensure(choice.repo, cfg.AllowedHiddenDirs())
	if err != nil {
		return err
	}
	defer idx.Close()
	noteStale(cmd.ErrOrStderr(), idx)
	opts.RepoFilter = ""
	results, total, err := search.Count(context.Background(), idx.Dir, opts)
	if err != nil {
		return err
	}
	return printCount(cmd.OutOrStdout(), results, total)
}

// printCount prints the count the flags ask for: JSON, one group per line
// with its count and a total, only the group names, or a single total.
func printCount(w io.Writer, results []search.CountResult, total int) error {
	if countJSONFlag {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(countJSON{Total: total, Results: results})
	}

	switch {
	case countNamesFlag:
		for _, r := range results {
			fmt.Fprintln(w, r.Group)
		}
	case countGroupByFlag != "":
		for _, r := range results {
			fmt.Fprintf(w, "%-40s %d\n", r.Group, r.Count)
		}
		fmt.Fprintf(w, "\ntotal: %d\n", total)
	default:
		fmt.Fprintf(w, "%d\n", total)
	}

	return nil
}
