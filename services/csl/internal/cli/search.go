package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/alpkeskin/gotoon"
	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/lexical"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
	"github.com/mad01/thismoon/services/csl/internal/worktree"
)

var (
	searchJSONFlag          bool
	searchToonFlag          bool
	searchRepoFlag          string
	searchLangFlag          string
	searchFileFlag          string
	searchLimitFlag         int
	searchOutputModeFlag    string
	searchContextLinesFlag  int
	searchCaseSensitiveFlag bool
	searchReindexFlag       bool
	searchServeFlag         bool
	searchStopFlag          bool
	searchDocsFlag          bool
	searchWorktreeFlags     worktreeFlags
)

var searchCmd = &cobra.Command{
	Use:   "search <pattern>",
	Short: "Search code across all indexed repositories",
	Long: `Search code across all indexed repositories using zoekt query syntax.

Query syntax:
  literal         Exact substring match (case-insensitive by default)
  foo.*bar        Regular expression
  "exact phrase"  Quoted exact match
  foo bar         AND: both terms must appear
  foo|bar         OR: either term matches
  -test           NOT: exclude matches
  sym:Name        Symbol definitions only (functions, types, methods)
  repo:name       Restrict to repos matching regex
  file:\.go$      Restrict to files matching regex
  lang:go         Restrict to a specific language
  case:yes        Force case-sensitive search

Empty results:
  A query that is empty, only quotes, or has an unbalanced quote is refused
  with the fix. When a search with several AND terms finds nothing and some
  terms match no file at all, it reruns once without them and says which it
  dropped. Otherwise it explains the empty result: how zoekt parsed the
  query, files per term, repos searched, and index age. Text and TOON
  output print these on stderr; --json carries them as relaxed_query,
  dropped_terms, and zero_result_hint.

Examples:
  csl search "func Walk"
  csl search "TODO|FIXME" --repo thismoon
  csl search "fmt\.Errorf" --lang go --output-mode content -C 3
  csl search "import.*cobra" --file "\.go$" --limit 10
  csl search --reindex "NewBuilder"
  csl search "retention" --docs -o content

Docs sources:
  --docs keeps the search to the markdown of the docs sources listed under
  semantic.docs.sources in the config: the listed repos, the listed paths
  inside them, markdown files only. It is the set of files the docs index
  holds, searched by word, so it needs no embedding model and works with
  semantic.docs.enabled off. --repo, --file and --lang narrow it further.
  A listed source that is not in the index is named on stderr and the
  others still answer. It searches the main index, so it takes no
  --worktree.

Indexing behavior:
  On first run, all configured repos are indexed (this may take a moment).
  Subsequent searches check for staleness: repos with new commits or
  dirty working trees are re-indexed in the background after results are
  returned. Use --reindex to force a synchronous re-index before searching.

Linked worktrees:
  The main index holds each repo's main checkout, and a search without
  --worktree covers it whatever the working directory, so a fleet-wide
  search run from inside a worktree still covers the fleet. --worktree
  <path> (--worktree . for the worktree you are in) searches that worktree
  alone, from an index of its own that is built or refreshed before the
  search runs; a rebuild reads every file of the worktree. Results name the
  repo org/repo@branch. Inside a worktree, a --repo that selects only its
  repo ('thismoon$', not 'thismoon' when thismoon-arcade exists) searches
  the worktree too, and a stderr line says so; --no-worktree keeps that
  search on the main index.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runSearch,
}

func init() {
	searchCmd.Flags().BoolVar(&searchJSONFlag, "json", false, "output as JSON")
	searchCmd.Flags().BoolVar(&searchToonFlag, "toon", false, "output as TOON for LLMs")
	searchCmd.Flags().
		StringVarP(&searchRepoFlag, "repo", "r", "", "restrict to repo names matching this case-insensitive regex (a plain substring also works)")
	searchCmd.Flags().
		StringVarP(&searchLangFlag, "lang", "l", "", "filter results to a specific language")
	searchCmd.Flags().
		StringVarP(&searchFileFlag, "file", "f", "", "filter results to files matching this regex")
	searchCmd.Flags().IntVar(&searchLimitFlag, "limit", 50, "maximum number of file results")
	searchCmd.Flags().
		StringVarP(&searchOutputModeFlag, "output-mode", "o", "files_with_matches", "output mode: files_with_matches or content")
	searchCmd.Flags().
		IntVarP(&searchContextLinesFlag, "context-lines", "C", 0, "number of context lines around each match")
	searchCmd.Flags().
		BoolVar(&searchCaseSensitiveFlag, "case-sensitive", false, "force case-sensitive matching")
	searchCmd.Flags().
		BoolVar(&searchReindexFlag, "reindex", false, "force synchronous re-index before searching")
	searchCmd.Flags().
		BoolVar(&searchServeFlag, "serve", false, "start the search daemon (foreground)")
	searchCmd.Flags().BoolVar(&searchStopFlag, "stop", false, "stop the running search daemon")
	searchCmd.Flags().
		BoolVar(&searchDocsFlag, "docs", false, "keep the search to the markdown of the docs sources (semantic.docs.sources); needs no model")
	searchWorktreeFlags.register(searchCmd)
	searchCmd.MarkFlagsMutuallyExclusive("docs", "worktree")
	rootCmd.AddCommand(searchCmd)
}

// ensureDaemon reaches the search daemon, starting it when none answers.
// Tests swap it, so no test forks its own binary as the daemon.
var ensureDaemon = daemon.EnsureDaemon

func runSearch(cmd *cobra.Command, args []string) error {
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		return err
	}
	socketPath := daemon.DefaultSocketPath()

	// Handle --serve: start daemon in foreground.
	if searchServeFlag {
		if daemon.IsRunning(daemon.DefaultPIDPath()) {
			fmt.Fprintln(cmd.ErrOrStderr(), "search daemon is already running")
			return nil
		}
		// Load config best-effort: a missing or unreadable config leaves
		// semantic search off, and the daemon still serves lexical search.
		cfg, _ := config.Load()
		return daemon.Serve(indexDir, socketPath, cfg.DaemonIdleTimeout(), cfg.SemanticEnabled())
	}

	// Handle --stop: kill running daemon.
	if searchStopFlag {
		if err := daemon.Shutdown(socketPath); err != nil {
			fmt.Fprintf(
				cmd.ErrOrStderr(),
				"daemon not running or already stopped: %v\n",
				err,
			)
		} else {
			fmt.Fprintln(cmd.ErrOrStderr(), "search daemon stopped")
		}
		return nil
	}

	// Normal search: require pattern.
	if len(args) == 0 {
		return fmt.Errorf(
			"pattern is required\n\nUsage: csl search <pattern>\nRun 'csl search --help' for examples",
		)
	}
	pattern := args[0]
	if m := lexical.CheckShape(pattern, cliSurface); m != nil {
		return m
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	// --docs searches the main index: the docs sources are main checkouts,
	// so a --repo that selects the worktree's repo does not pick it.
	if !searchDocsFlag {
		choice, err := searchWorktreeFlags.choose(cfg, searchRepoFlag)
		if err != nil {
			return err
		}
		if choice != nil {
			return searchWorktree(cmd, cfg, choice, pattern)
		}
	}

	repos, dropped, err := cfg.DiscoverReposReport()
	if err != nil {
		return err
	}
	docs, err := docsScope(cmd, searchDocsFlag, cfg, repos, dropped)
	if err != nil {
		return err
	}

	if len(repos) == 0 {
		// Nothing to search is a result, not a failure, on a machine that has
		// not been configured yet. The hint names the file to create; a
		// configured machine that finds nothing keeps its error, and says so
		// in terms of the filter when a filter is what emptied the list.
		if !cfg.Loaded {
			fmt.Fprintln(cmd.ErrOrStderr(), cfg.EmptyDiscoveryHint(dropped))
			return nil
		}
		return errors.New(cfg.EmptyDiscoveryHint(dropped))
	}

	// Build repo name → path map for search.
	repoNames := make(map[string]string, len(repos))
	for _, r := range repos {
		repoNames[r.Name] = r.Path
	}

	ctx := context.Background()
	local := lexical.Local{IndexDir: indexDir, RepoNames: repoNames}
	req := lexical.Request{
		Options:  searchOptions(pattern),
		Repo:     searchRepoFlag,
		Repos:    repos,
		IndexDir: indexDir,
		Docs:     docs,
	}
	if docs != nil {
		if req.Options, err = docs.Apply(req.Options); err != nil {
			return err
		}
	}

	plan, err := planIndex(indexDir, req)
	if err != nil {
		return err
	}
	if answered, err := searchMissing(ctx, cmd, cfg, local, req, plan); answered || err != nil {
		return err
	}

	// Try daemon first (auto-starts if not running).
	if !searchReindexFlag {
		if err := ensureDaemon(indexDir, socketPath); err == nil {
			matches, err := daemon.SearchVia(ctx, socketPath, req.Options, repoNames)
			if err == nil {
				backend := lexical.Daemon{Local: local, SocketPath: socketPath}
				return reportSearch(ctx, cmd, backend, req, matches)
			}
			// Daemon failed — fall through to in-process search.
			fmt.Fprintf(
				cmd.ErrOrStderr(),
				"daemon search failed, falling back to in-process: %v\n",
				err,
			)
		}
	}

	matches, err := searchInProcess(ctx, cmd, cfg, local, req, plan)
	if err != nil {
		return err
	}
	return reportSearch(ctx, cmd, local, req, matches)
}

// searchWorktree searches one linked worktree's own index, in-process: the
// daemon serves the main index only. The index is brought up to date first,
// so --reindex has nothing to add, and the repo filter is not applied, since
// the worktree is the only repo.
func searchWorktree(
	cmd *cobra.Command,
	cfg *config.Config,
	choice *worktreeChoice,
	pattern string,
) error {
	choice.announce(cmd.ErrOrStderr())
	idx, err := worktree.Ensure(choice.repo, cfg.AllowedHiddenDirs())
	if err != nil {
		return err
	}
	defer idx.Close()
	noteStale(cmd.ErrOrStderr(), idx)
	local := lexical.Local{
		IndexDir:  idx.Dir,
		RepoNames: map[string]string{idx.Repo.Name: idx.Repo.Path},
	}
	opts := searchOptions(pattern)
	opts.RepoFilter = ""
	req := lexical.Request{Options: opts, Repos: []finder.Repo{idx.Repo}, IndexDir: idx.Dir}
	ctx := context.Background()
	matches, err := local.Search(ctx, opts)
	if err != nil {
		return err
	}
	return reportSearch(ctx, cmd, local, req, matches)
}

// docsScope resolves the docs sources --docs keeps a search or a count to,
// and names on stderr each listed source it leaves out. It returns nil when
// on, the command's --docs, is false.
func docsScope(
	cmd *cobra.Command,
	on bool,
	cfg *config.Config,
	repos []finder.Repo,
	dropped []finder.Dropped,
) (*lexical.DocsScope, error) {
	if !on {
		return nil, nil
	}
	docs, err := lexical.NewDocsScope(cfg, repos, dropped)
	if err != nil {
		return nil, err
	}
	for _, note := range docs.Notes {
		fmt.Fprintln(cmd.ErrOrStderr(), "docs: "+note)
	}
	return docs, nil
}

// searchOptions builds the search the flags ask for. The repo filter is
// widened to case-insensitive, the way csl_search's repo parameter matches.
func searchOptions(pattern string) search.SearchOptions {
	return search.SearchOptions{
		Pattern:       pattern,
		RepoFilter:    lexical.RepoFilter(searchRepoFlag),
		FileFilter:    searchFileFlag,
		Lang:          searchLangFlag,
		CaseSensitive: searchCaseSensitiveFlag,
		Limit:         searchLimitFlag,
		ContextLines:  searchContextLinesFlag,
		OutputMode:    searchOutputModeFlag,
	}
}

// indexPlan is what a search checks the index against before it answers.
type indexPlan struct {
	scope   []finder.Repo               // the repos the search covers
	state   *search.IndexState          // the index state as loaded, for staleness only
	missing []finder.Repo               // the repos of scope the index never held
	current map[string]search.RepoState // the fingerprints of missing, by path
}

// planIndex finds the repos req covers and the ones among them the index
// never held. The scope is every discovered repo, or the docs sources' repos
// with --docs, narrowed to the ones --repo matches when it is set. So a
// narrowed search builds its own repos only, and a later wider search builds
// the ones it left out.
func planIndex(indexDir string, req lexical.Request) (*indexPlan, error) {
	scope := req.Repos
	if req.Docs != nil {
		scope = req.Docs.Repos
	}
	if req.Repo != "" {
		matched, err := reposMatching(scope, req.Repo)
		if err != nil {
			return nil, err
		}
		// A filter that matches no discovered repo is not an error: with
		// nothing to check or index, the search comes back empty and
		// reportSearch explains the filter.
		scope = matched
	}
	state, err := search.LoadState(indexDir)
	if err != nil {
		return nil, err
	}
	missing, current, err := neverIndexed(scope, state)
	if err != nil {
		return nil, err
	}
	return &indexPlan{scope: scope, state: state, missing: missing, current: current}, nil
}

// neverIndexed returns the repos of scope that state holds no entry for, and
// their fingerprints. Only those repos are fingerprinted, so a search pays
// git calls for the repos it may build and none for the rest of its scope. A
// repo git cannot fingerprint is left out, as csl sync leaves it out: the
// build could never record it, so every search would build it again.
func neverIndexed(
	scope []finder.Repo,
	state *search.IndexState,
) ([]finder.Repo, map[string]search.RepoState, error) {
	var unseen []finder.Repo
	for _, r := range scope {
		if _, ok := state.GetRepo(r.Path); !ok {
			unseen = append(unseen, r)
		}
	}
	if len(unseen) == 0 {
		return nil, nil, nil
	}
	check, err := search.CheckStaleness(unseen, state)
	if err != nil {
		return nil, nil, err
	}
	var missing []finder.Repo
	for _, r := range unseen {
		if _, ok := check.Current[r.Path]; ok {
			missing = append(missing, r)
		}
	}
	return missing, check.Current, nil
}

// searchMissing builds the repos the plan found missing and, when it wrote
// any, answers the search in-process: the daemon loads new shards only once
// its directory watcher sees them, so the next search reaches it. The search
// pays for the missing repos only, with no scope-wide staleness check and no
// background reindex. It reports whether it answered. While another writer
// holds the sync lock, or when every build failed, it answers nothing and the
// search goes on to the daemon without those repos.
func searchMissing(
	ctx context.Context,
	cmd *cobra.Command,
	cfg *config.Config,
	local lexical.Local,
	req lexical.Request,
	plan *indexPlan,
) (bool, error) {
	if searchReindexFlag || len(plan.missing) == 0 {
		return false, nil
	}
	w := cmd.ErrOrStderr()
	built, err := indexForSearch(w, local.IndexDir, plan.missing, cfg.AllowedHiddenDirs(), plan.current)
	if errors.Is(err, syncer.ErrLocked) {
		fmt.Fprintf(w, "%d repo(s) not indexed yet, searching without them: "+
			"another sync or background refresh is indexing\n", len(plan.missing))
		return false, nil
	}
	if err != nil || len(built) == 0 {
		return false, err
	}
	matches, err := local.Search(ctx, req.Options)
	if err != nil {
		return true, err
	}
	return true, reportSearch(ctx, cmd, local, req, matches)
}

// searchInProcess runs the search without the daemon. With --reindex it
// first rebuilds every repo in scope; otherwise it searches the shards as
// they are and re-indexes the stale repos in the background afterwards.
func searchInProcess(
	ctx context.Context,
	cmd *cobra.Command,
	cfg *config.Config,
	local lexical.Local,
	req lexical.Request,
	plan *indexPlan,
) ([]search.Match, error) {
	indexDir := local.IndexDir
	staleness, err := search.CheckStaleness(plan.scope, plan.state)
	if err != nil {
		return nil, err
	}

	if searchReindexFlag && len(plan.scope) > 0 {
		w := cmd.ErrOrStderr()
		_, err := indexForSearch(w, indexDir, plan.scope, cfg.AllowedHiddenDirs(), staleness.Current)
		if errors.Is(err, syncer.ErrLocked) {
			fmt.Fprintln(w, "another sync or background refresh is indexing; searching the existing index")
		} else if err != nil {
			return nil, err
		}
	}

	matches, err := local.Search(ctx, req.Options)
	if err != nil {
		return nil, err
	}
	if !searchReindexFlag && len(staleness.Stale) > 0 {
		go reindexInBackground(indexDir, staleness.Stale, cfg.AllowedHiddenDirs())
	}
	return matches, nil
}

// reindexInBackground re-indexes stale repos after a search has answered,
// under the sync lock so it never races csl sync or the web refresher. When
// one of those holds the lock it is picking these repos up itself, so it
// skips. Only the repos that built are recorded, with fingerprints probed
// after indexing to capture the content the shards hold.
func reindexInBackground(indexDir string, stale []finder.Repo, hiddenDirs []string) {
	unlock, err := syncer.Lock(indexDir)
	if err != nil {
		return
	}
	defer unlock()
	built, _ := buildEach(indexDir, stale, hiddenDirs, nil)
	_ = recordIndexed(indexDir, built, fingerprintNow)
}

// reposMatching narrows repos to the ones the --repo filter names, by the
// case-insensitive regex finder.CompileMatcher builds, the same match the
// search applies to repo names.
func reposMatching(repos []finder.Repo, filter string) ([]finder.Repo, error) {
	re, err := finder.CompileMatcher(filter)
	if err != nil {
		return nil, fmt.Errorf("--repo: %w", err)
	}
	var matched []finder.Repo
	for _, r := range repos {
		if re.MatchString(r.Name) {
			matched = append(matched, r)
		}
	}
	return matched, nil
}

// indexForSearch builds toIndex before the search answers, holding the
// cross-process sync lock for the write, and records each repo that built in
// state.json with its fingerprint from current. A repo that fails to build
// does not stop the others: the failures are named in one line on w, and
// they stay unrecorded so a later search or csl index tries them again. It
// returns the repos that built. When csl sync, the web refresher or another
// index writer holds the lock, it builds nothing and returns an error
// matching syncer.ErrLocked, so the search never races that writer's shard
// and state.json updates.
func indexForSearch(
	w io.Writer,
	indexDir string,
	toIndex []finder.Repo,
	hiddenDirs []string,
	current map[string]search.RepoState,
) ([]finder.Repo, error) {
	unlock, err := syncer.Lock(indexDir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	fmt.Fprintf(w, "Indexing %d repo(s)...\n", len(toIndex))
	built, failed := buildEach(indexDir, toIndex, hiddenDirs, progressLine(w))
	if len(failed) > 0 {
		fmt.Fprintf(w, "could not index %d of %d repo(s): %v; run 'csl index' to retry\n",
			len(failed), len(toIndex), failed[0])
	}
	if len(built) == 0 {
		return nil, nil
	}
	if err := recordIndexed(indexDir, built, fingerprintFrom(current)); err != nil {
		fmt.Fprintf(w, "warning: %v\n", err)
	}
	return built, nil
}

// buildRepo writes one repo's shards. Tests swap it to fail one repo's
// build.
var buildRepo = search.IndexRepo

// buildEach writes the shards of every repo in repos, going on past a repo
// that fails, and returns the repos that built and one error per repo that
// did not. progress, when set, hears of each repo that built.
func buildEach(
	indexDir string,
	repos []finder.Repo,
	hiddenDirs []string,
	progress func(i, total int, repo finder.Repo),
) ([]finder.Repo, []error) {
	var built []finder.Repo
	var failed []error
	for i, repo := range repos {
		if err := buildRepo(indexDir, repo, hiddenDirs); err != nil {
			failed = append(failed, err)
			continue
		}
		built = append(built, repo)
		if progress != nil {
			progress(i, len(repos), repo)
		}
	}
	return built, failed
}

// cliSurface points the csl search hint notes at CLI commands and the
// malformed-query fixes at the pattern argument. The CLI has no parameter
// names to mistype into the pattern, so it skips that note.
var cliSurface = lexical.Surface{
	QueryArg:   "the <pattern> argument",
	RepoLookup: "csl repo --list",
	Reindex:    "csl index --repo <path>",
}

// reportSearch prints a search's matches. An empty first search goes through
// lexical.ExplainZero first: a relaxed rerun's matches print in place of the
// empty page, and otherwise the zero-result hint explains it.
func reportSearch(
	ctx context.Context,
	cmd *cobra.Command,
	b lexical.Backend,
	req lexical.Request,
	matches []search.Match,
) error {
	var res lexical.Result
	if len(matches) == 0 {
		res = lexical.ExplainZero(ctx, b, cliSurface, req)
		matches = res.Matches
	}
	return outputSearchResults(cmd, matches, res)
}

// searchJSON is the --json document: the matches and, after an empty first
// search, the relaxed rerun's query and dropped terms or the hint.
type searchJSON struct {
	Matches      []search.Match    `json:"matches"`
	RelaxedQuery string            `json:"relaxed_query,omitempty"`
	DroppedTerms []string          `json:"dropped_terms,omitempty"`
	ZeroHint     *lexical.ZeroHint `json:"zero_result_hint,omitempty"`
}

// outputSearchResults prints matches in the format the flags ask for. --json
// carries the relaxed rerun and the hint as fields; text and TOON keep stdout
// to the matches and print the relaxed line before them and the hint after
// them on stderr.
func outputSearchResults(cmd *cobra.Command, matches []search.Match, res lexical.Result) error {
	w := cmd.OutOrStdout()

	if searchJSONFlag {
		if matches == nil {
			matches = []search.Match{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(searchJSON{
			Matches:      matches,
			RelaxedQuery: res.RelaxedQuery,
			DroppedTerms: res.DroppedTerms,
			ZeroHint:     res.Hint,
		})
	}

	errw := cmd.ErrOrStderr()
	if res.RelaxedQuery != "" {
		fmt.Fprintln(errw, lexical.RelaxedLine(res.DroppedTerms, res.RelaxedQuery))
	}
	if err := printMatches(w, matches); err != nil {
		return err
	}
	for _, line := range res.Hint.Lines() {
		fmt.Fprintln(errw, line)
	}
	return nil
}

// printMatches prints matches as TOON or as text: one path per file, or
// ripgrep-style blocks in content mode.
func printMatches(w io.Writer, matches []search.Match) error {
	if searchToonFlag {
		items := make([]map[string]any, len(matches))
		for i, m := range matches {
			items[i] = map[string]any{
				"repo":   m.Repo,
				"file":   m.File,
				"line":   m.Line,
				"column": m.Column,
				"text":   m.Text,
			}
		}
		encoded, err := gotoon.Encode(map[string]any{"matches": items})
		if err != nil {
			return err
		}
		fmt.Fprintln(w, encoded)
		return nil
	}

	if len(matches) == 0 {
		fmt.Fprintln(w, "no matches")
		return nil
	}

	switch searchOutputModeFlag {
	case "content":
		// One block per cluster of nearby hits, in the ripgrep --heading
		// grammar the MCP text format also prints (search.FileBlocks.Render),
		// plus the match column (ripgrep --column) that only the CLI shows.
		for i, f := range search.Blocks(matches) {
			if i > 0 {
				fmt.Fprintln(w)
			}
			for _, line := range f.Render(search.RenderOptions{Column: true}) {
				fmt.Fprintln(w, line)
			}
		}
	default: // files_with_matches
		seen := make(map[string]bool)
		for _, m := range matches {
			key := m.Repo + "/" + m.File
			if !seen[key] {
				seen[key] = true
				fmt.Fprintf(w, "%s/%s\n", m.Repo, m.File)
			}
		}
	}

	return nil
}
