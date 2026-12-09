package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/services/csl/internal/daemon"
	"github.com/mad01/thismoon/services/csl/internal/indexbuild"
	"github.com/mad01/thismoon/services/csl/internal/queue"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

var (
	indexAllFlag         bool
	indexLexicalAllFlag  bool
	indexStatusFlag      bool
	indexCleanFlag       bool
	indexRepairFlag      bool
	indexDrainFlag       bool
	indexJSONFlag        bool
	indexRepoFlag        string
	indexSemanticFlag    bool
	indexSemanticAllFlag bool
	indexDocsFlag        bool
)

var indexCmd = &cobra.Command{
	Use:   "index",
	Short: "Manage the search index",
	Long: `Manage the search index for code search.

By default, only stale repos (new commits, dirty working tree) are re-indexed.
Use --all to force a full re-index of every repo (lexical + semantic).
Use --lexical-all to force a full lexical re-index only.
Use --semantic-all to re-embed all repos (incremental per file; a full
re-embed happens automatically when the model or chunker version changes).
Use --status to view the current index state.
Use --repair to validate and fix corrupted shard files.
Use --clean to delete the entire index directory.
Use --drain to batch-index repos queued by post-merge hooks.
Use --docs to build the docs index from semantic.docs.sources (only those
repos and folders, markdown only, with the docs model); with --status it shows
each source's store instead. The docs index is off until
semantic.docs.enabled is true; while off, --docs says so and changes nothing.

Every index write takes the sync lock shared with csl sync and the csl web
refresher. While one of those runs, the command fails fast instead of racing
it: wait for it to finish, then retry.`,
	RunE: runIndex,
}

func init() {
	indexCmd.Flags().
		BoolVar(&indexAllFlag, "all", false, "force full re-index of all repos (lexical + semantic)")
	indexCmd.Flags().
		BoolVar(&indexLexicalAllFlag, "lexical-all", false, "force full lexical re-index only")
	indexCmd.Flags().BoolVar(&indexStatusFlag, "status", false, "show index status table")
	indexCmd.Flags().BoolVar(&indexCleanFlag, "clean", false, "delete the index, keeping the lock file")
	indexCmd.Flags().
		BoolVar(&indexRepairFlag, "repair", false, "validate shards and remove corrupted ones")
	indexCmd.Flags().BoolVar(&indexJSONFlag, "json", false, "output as JSON")
	indexCmd.Flags().
		StringVar(&indexRepoFlag, "repo", "", "re-index a single repo by absolute path (skips global staleness check)")
	indexCmd.Flags().
		BoolVar(&indexDrainFlag, "drain", false, "batch-index repos queued by post-merge hooks")
	indexCmd.Flags().
		BoolVar(&indexSemanticFlag, "semantic", false, "also build the semantic embedding index for discovered repos")
	indexCmd.Flags().
		BoolVar(&indexSemanticAllFlag, "semantic-all", false, "re-embed all repos, incremental per file (fetches the model on first run)")
	indexCmd.Flags().
		BoolVar(&indexDocsFlag, "docs", false, "build the docs index from semantic.docs.sources; with --status, show it")
	rootCmd.AddCommand(indexCmd)
}

type indexStatusJSON struct {
	Repo        string `json:"repo"`
	Path        string `json:"path"`
	Status      string `json:"status"`
	HEAD        string `json:"head,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Dirty       bool   `json:"dirty"`
	IndexedAt   string `json:"indexed_at,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Reason      string `json:"reason,omitempty"` // git's words, for git-refused
}

func runIndex(cmd *cobra.Command, _ []string) error {
	return runIndexWith(cmd, progstatus.New("csl"))
}

// runIndexWith runs the index command and reports its status through
// status. The writers say when they start and finish; any failure ends the
// run as an error here, since the terminal keeps the last state it saw.
func runIndexWith(cmd *cobra.Command, status *progstatus.Reporter) error {
	if err := dispatchIndex(cmd, status); err != nil {
		status.Error(err.Error())
		return err
	}
	return nil
}

// dispatchIndex picks the index mode from the flags and runs it.
func dispatchIndex(cmd *cobra.Command, status *progstatus.Reporter) error {
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		return err
	}

	if indexCleanFlag {
		return cleanIndex(cmd, indexDir)
	}

	if indexRepairFlag {
		return runRepair(cmd, indexDir)
	}

	if indexDrainFlag {
		return runIndexDrain(cmd, indexDir, status)
	}

	if indexDocsFlag && indexStatusFlag {
		return printDocsStatus(cmd)
	}
	if indexDocsFlag {
		return runIndexDocs(cmd, status)
	}

	// --semantic-all alone: semantic only, no lexical.
	if indexSemanticAllFlag && !indexAllFlag {
		return runIndexSemantic(cmd, indexRepoFlag, status)
	}

	// --semantic --repo X: semantic build filtered to one repo.
	if indexSemanticFlag {
		return runIndexSemantic(cmd, indexRepoFlag, status)
	}

	if indexRepoFlag != "" {
		return runIndexSingle(cmd, indexDir, indexRepoFlag, status)
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	repos, err := cfg.DiscoverRepos()
	if err != nil {
		return err
	}

	state, err := search.LoadState(indexDir)
	if err != nil {
		return err
	}

	staleness, err := search.CheckStaleness(repos, state)
	if err != nil {
		return err
	}

	if indexStatusFlag {
		return printIndexStatus(cmd, cfg, repos, state, staleness)
	}

	// A repo whose git timed out is left as it was, even under --all: no
	// build, no record.
	toIndex := staleness.Stale
	if indexAllFlag || indexLexicalAllFlag {
		toIndex = staleness.WithoutTimedOut(repos)
	}
	search.WarnTimedOut(cmd.ErrOrStderr(), staleness.TimedOut)

	if len(toIndex) == 0 {
		msg := "all repos are up to date"
		if len(staleness.TimedOut) > 0 {
			msg = "all other repos are up to date"
		}
		fmt.Fprintln(cmd.OutOrStdout(), msg)
		return nil
	}

	err = indexStale(cmd, indexDir, toIndex, cfg.AllowedHiddenDirs(), staleness, status)
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "indexed %d repo(s)\n", len(toIndex))

	// --all also runs semantic.
	if indexAllFlag {
		return runIndexSemantic(cmd, indexRepoFlag, status)
	}

	return nil
}

func printIndexStatus(
	cmd *cobra.Command,
	cfg *config.Config,
	repos []finder.Repo,
	state *search.IndexState,
	staleness *search.StalenessResult,
) error {
	w := cmd.OutOrStdout()
	statusOf := repoStatusOf(state, staleness)

	if indexJSONFlag {
		items := make([]indexStatusJSON, 0, len(repos))
		for _, r := range repos {
			status, reason := statusOf(r)
			item := indexStatusJSON{
				Repo:   r.Name,
				Path:   r.Path,
				Status: status,
				Reason: reason,
			}
			if rs, ok := state.GetRepo(r.Path); ok {
				item.HEAD = rs.HEAD
				item.Branch = rs.Branch
				item.Dirty = rs.Dirty
				item.IndexedAt = rs.IndexedAt.Format(time.RFC3339)
				item.Fingerprint = rs.Fingerprint
			}
			items = append(items, item)
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(items)
	}

	fmt.Fprintf(
		w,
		"%-40s %-11s %-8s %-20s %s\n",
		"REPO",
		"STATUS",
		"DIRTY",
		"INDEXED AT",
		"BRANCH",
	)
	for _, r := range repos {
		status, reason := statusOf(r)
		dirty, indexed, branch := "-", "-", "-"
		if rs, ok := state.GetRepo(r.Path); ok {
			dirty, branch = "no", rs.Branch
			if rs.Dirty {
				dirty = "yes"
			}
			if !rs.IndexedAt.IsZero() {
				indexed = time.Since(rs.IndexedAt).Truncate(time.Second).String() + " ago"
			}
		}
		fmt.Fprintf(w, "%-40s %-11s %-8s %-20s %s\n", r.Name, status, dirty, indexed, branch)
		switch {
		case status == statusTimedOut:
			fmt.Fprintf(w, "  %s\n", reason)
		case reason != "":
			fmt.Fprintf(w, "  git: %s\n", reason)
		}
	}
	if line := docsStatusLine(cfg); line != "" {
		fmt.Fprintf(w, "\n%s\n", line)
	}
	return nil
}

// statusTimedOut is the status csl index --status prints for a repo whose
// git ran past its bound during the status check: it is neither fresh nor
// stale as far as csl can tell.
const statusTimedOut = "timed-out"

// repoStatusOf returns the func that gives a repo's status in csl index
// --status, and the reason behind a git-refused or timed-out one.
func repoStatusOf(
	state *search.IndexState,
	staleness *search.StalenessResult,
) func(finder.Repo) (status, reason string) {
	stale := pathSet(staleness.Stale)
	timedOut := pathSet(staleness.TimedOut)
	return func(r finder.Repo) (string, string) {
		_, recorded := state.GetRepo(r.Path)
		switch {
		case timedOut[r.Path]:
			return statusTimedOut, search.TimedOutReason()
		case !recorded:
			return unrecordedStatus(state, staleness, r)
		case stale[r.Path]:
			return "stale", ""
		}
		return "fresh", ""
	}
}

func pathSet(repos []finder.Repo) map[string]bool {
	set := make(map[string]bool, len(repos))
	for _, r := range repos {
		set[r.Path] = true
	}
	return set
}

// unrecordedStatus is the status of a repo state.json has no entry for, and
// git's reason for a git-refused one: what indexbuild.Absence finds, except
// that the fingerprints the status check just took win. A repo git reads
// now is missing, which csl index records, though state.json remembers a
// refusal of it; one git refuses now is git-refused, with today's reason.
func unrecordedStatus(
	state *search.IndexState,
	staleness *search.StalenessResult,
	r finder.Repo,
) (status, reason string) {
	if _, ok := staleness.Current[r.Path]; ok {
		return indexbuild.StatusMissing, ""
	}
	if refusal, ok := staleness.Refused[r.Path]; ok {
		return indexbuild.StatusRefused, refusal.Reason
	}
	a, _ := indexbuild.Absence(state, r)
	return a.Status, a.Reason
}

// indexWrite describes one write of shards and state.json: the repos to
// rebuild, optional progress output, where each repo's fresh fingerprint
// comes from, and the terminal status reporter. A full run reuses the
// fingerprints its staleness check already computed; single-repo and
// queue-drain runs probe git just before they build (probeFirst).
type indexWrite struct {
	repos       []finder.Repo
	hiddenDirs  []string
	progress    func(i, total int, repo finder.Repo)
	fingerprint func(repo finder.Repo) (search.RepoState, bool)
	status      *progstatus.Reporter
}

// writeIndex rebuilds the shards for w.repos and records their fingerprints
// in state.json. The caller holds the sync lock (see withIndexLock). As the
// one path every lexical writer takes, it is also where the terminal hears
// that the write started, how far it is, and that it ended.
func writeIndex(indexDir string, w indexWrite) error {
	w.status.Working(indexMsg("indexing", w.repos))
	steps := w.status.Steps(len(w.repos))
	progress := func(i, total int, repo finder.Repo) {
		if w.progress != nil {
			w.progress(i, total, repo)
		}
		steps.Step(i+1, "indexed "+repo.Name)
	}
	if err := search.IndexRepos(indexDir, w.repos, w.hiddenDirs, progress); err != nil {
		return fmt.Errorf("indexing failed: %w", err)
	}
	if err := indexbuild.Record(indexDir, w.repos, w.fingerprint); err != nil {
		return err
	}
	w.status.Done(indexMsg("indexed", w.repos))
	return nil
}

// indexMsg words a status report for one write's repos: the repo's name
// when there is one, a count otherwise.
func indexMsg(verb string, repos []finder.Repo) string {
	if len(repos) == 1 {
		return verb + " " + repos[0].Name
	}
	return fmt.Sprintf("%s %d repos", verb, len(repos))
}

// fingerprintFrom serves fingerprints out of a staleness check's Current map.
func fingerprintFrom(
	current map[string]search.RepoState,
) func(finder.Repo) (search.RepoState, bool) {
	return func(repo finder.Repo) (search.RepoState, bool) {
		fp, ok := current[repo.Path]
		return fp, ok
	}
}

// probeFirst fingerprints repos before an ad-hoc build, as a full run's
// staleness check does, so a tree that changes during the build stays stale.
// It returns the repos to build, the ones whose git ran past its bound,
// which are not built, recorded or probed again, and where each built repo's
// fingerprint comes from; a repo git cannot fingerprint is built and keeps
// its old state.json entry.
func probeFirst(
	repos []finder.Repo,
) (build, timedOut []finder.Repo, fingerprint func(finder.Repo) (search.RepoState, bool), err error) {
	for _, r := range repos {
		search.InvalidateFingerprint(r.Path)
	}
	check, err := search.CheckStaleness(repos, search.EmptyState())
	if err != nil {
		return nil, nil, nil, err
	}
	return check.WithoutTimedOut(repos), check.TimedOut, fingerprintFrom(check.Current), nil
}

// progressLine prints one "[i/total] name" line per indexed repo to w.
func progressLine(w io.Writer) func(i, total int, repo finder.Repo) {
	return func(i, total int, repo finder.Repo) {
		fmt.Fprintf(w, "  [%d/%d] %s\n", i+1, total, repo.Name)
	}
}

// indexStale rebuilds the shards for toIndex under the sync lock, recording
// the fingerprints the staleness check already computed so a full run never
// probes git twice per repo. A held lock fails the command fast. Every repo
// of toIndex git refused stays unrecorded: its refusal is remembered, which
// a search reads to leave it alone, and named on stderr on every run.
func indexStale(
	cmd *cobra.Command,
	indexDir string,
	toIndex []finder.Repo,
	hiddenDirs []string,
	staleness *search.StalenessResult,
	status *progstatus.Reporter,
) error {
	w := cmd.ErrOrStderr()
	return withIndexLock(indexDir, func() error {
		fmt.Fprintf(w, "Indexing %d repo(s)...\n", len(toIndex))
		err := writeIndex(indexDir, indexWrite{
			repos:       toIndex,
			hiddenDirs:  hiddenDirs,
			progress:    progressLine(w),
			fingerprint: fingerprintFrom(staleness.Current),
			status:      status,
		})
		if err != nil {
			return err
		}
		refused := refusedOf(toIndex, staleness.Refused)
		if _, err := indexbuild.Remember(indexDir, refused); err != nil {
			return err
		}
		reportRefused(w, refused, "so it stays unrecorded; run 'csl index' again once git can read it")
		return nil
	})
}

// refusedOf pairs the repos of repos that refusals holds with their
// refusals, in repos order.
func refusedOf(repos []finder.Repo, refusals map[string]search.Refusal) []indexbuild.Refused {
	var refused []indexbuild.Refused
	for _, r := range repos {
		if refusal, ok := refusals[r.Path]; ok {
			refused = append(refused, indexbuild.Refused{Repo: r, Refusal: refusal})
		}
	}
	return refused
}

// runIndexSingle re-indexes one repo by absolute path without the global
// scan, updating its state.json entry so the next `csl index` skips it. Like
// every other writer it holds the sync lock, failing fast while csl sync or
// the web refresher runs instead of writing beside them.
func runIndexSingle(
	cmd *cobra.Command,
	indexDir, repoPath string,
	status *progstatus.Reporter,
) error {
	abs, err := filepath.Abs(repoPath)
	if err != nil {
		return fmt.Errorf("resolve repo path %s: %w", repoPath, err)
	}

	repo, err := finder.Inspect(abs)
	if err != nil {
		return fmt.Errorf("inspect repo %s: %w", abs, err)
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	err = withIndexLock(indexDir, func() error {
		build, _, fingerprint, err := probeFirst([]finder.Repo{repo})
		if err != nil {
			return err
		}
		if len(build) == 0 {
			return fmt.Errorf("index %s: %s; it is left as it was, so run the command again later",
				repo.Name, search.TimedOutReason())
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Indexing %s\n", repo.Name)
		return writeIndex(indexDir, indexWrite{
			repos:       build,
			hiddenDirs:  cfg.AllowedHiddenDirs(),
			fingerprint: fingerprint,
			status:      status,
		})
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "indexed %s\n", repo.Name)
	return nil
}

// runIndexDrain batch-indexes the repos queued by post-merge hooks. The sync
// lock is taken before the queue is claimed, so a drain that loses to a
// running sync fails fast and leaves the queue for that sync to drain.
func runIndexDrain(cmd *cobra.Command, indexDir string, status *progstatus.Reporter) error {
	queuePath, err := queue.DefaultPath()
	if err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	return withIndexLock(indexDir, func() error {
		return drainQueue(cmd, indexDir, queuePath, cfg.AllowedHiddenDirs(), status)
	})
}

// drainQueue claims the queue and indexes every repo in it that still
// inspects as a git repo. The caller holds the sync lock.
func drainQueue(
	cmd *cobra.Command,
	indexDir, queuePath string,
	hiddenDirs []string,
	status *progstatus.Reporter,
) error {
	out, w := cmd.OutOrStdout(), cmd.ErrOrStderr()

	claimedPath, repoPaths, err := queue.Claim(queuePath)
	if err != nil {
		return fmt.Errorf("claim queue: %w", err)
	}
	if len(repoPaths) == 0 {
		fmt.Fprintln(out, "queue empty, nothing to index")
		return nil
	}

	fmt.Fprintf(w, "Draining %d repo(s) from queue...\n", len(repoPaths))

	repos := inspectQueued(w, repoPaths)
	if len(repos) == 0 {
		releaseClaim(w, claimedPath)
		fmt.Fprintln(out, "no valid repos in queue")
		return nil
	}

	build, timedOut, fingerprint, err := probeFirst(repos)
	if err != nil {
		return fmt.Errorf("%w (claimed file: %s)", err, claimedPath)
	}
	search.WarnTimedOut(w, timedOut)
	if len(build) > 0 {
		err = writeIndex(indexDir, indexWrite{
			repos:       build,
			hiddenDirs:  hiddenDirs,
			progress:    progressLine(w),
			fingerprint: fingerprint,
			status:      status,
		})
		if err != nil {
			return fmt.Errorf("%w (claimed file: %s)", err, claimedPath)
		}
	}

	releaseClaim(w, claimedPath)

	fmt.Fprintf(out, "indexed %d repo(s)\n", len(build))
	return nil
}

// releaseClaim removes the claimed queue file, warning on w when it cannot.
// The drain is done either way: no later claim reads a claimed file.
func releaseClaim(w io.Writer, claimedPath string) {
	if err := queue.Release(claimedPath); err != nil {
		fmt.Fprintf(w, "warning: remove claimed file %s: %v\n", claimedPath, err)
	}
}

// inspectQueued resolves queued repo paths, reporting and skipping the ones
// that no longer inspect as git repos.
func inspectQueued(w io.Writer, repoPaths []string) []finder.Repo {
	var repos []finder.Repo
	for _, p := range repoPaths {
		repo, err := finder.Inspect(p)
		if err != nil {
			fmt.Fprintf(w, "  skip %s: %v\n", p, err)
			continue
		}
		repos = append(repos, repo)
	}
	return repos
}

// filterReposByName keeps repos whose name contains the given substring
// (case-insensitive). Used by `csl index --semantic --repo <name>`.
func filterReposByName(repos []finder.Repo, name string) []finder.Repo {
	q := strings.ToLower(name)
	var out []finder.Repo
	for _, r := range repos {
		if strings.Contains(strings.ToLower(r.Name), q) {
			out = append(out, r)
		}
	}
	return out
}

// runIndexSemantic builds the semantic embedding index for the discovered
// repos (optionally filtered by repoFilter). It is additive to the lexical
// index and lives under its own directory. Embedding runs via Ollama; the
// configured model must be pulled first.
func runIndexSemantic(cmd *cobra.Command, repoFilter string, status *progstatus.Reporter) error {
	status.Working("checking embedding model")
	semDir, err := semantic.DefaultSemanticIndexDir()
	if err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	repos, dropped, err := cfg.DiscoverReposReport()
	if err != nil {
		return err
	}
	if len(repos) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), cfg.EmptyDiscoveryHint(dropped))
		status.Done("no repos to embed")
		return nil
	}
	if repoFilter != "" {
		repos = filterReposByName(repos, repoFilter)
		if len(repos) == 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "no repo matching %q\n", repoFilter)
			status.Done("no repo matching " + repoFilter)
			return nil
		}
	}

	w := cmd.ErrOrStderr()
	ctx := context.Background()
	emb := semantic.NewOllamaEmbedder(
		cfg.Semantic.OllamaURL,
		cfg.Semantic.EmbedModel,
		cfg.Semantic.Dim,
	)
	if err := emb.CheckModel(ctx); err != nil {
		return fmt.Errorf("embedding backend not ready: %w", err)
	}
	// A bulk run unloads the model when it ends (docs/adr/0053).
	defer func() { _ = emb.Unload(context.Background()) }()

	tty := false
	if f, ok := w.(*os.File); ok {
		tty = progstatus.IsTerminal(f)
	}

	fmt.Fprintf(w, "Semantically indexing %d repo(s)...\n", len(repos))
	status.Working(fmt.Sprintf("embedding %d repos", len(repos)))
	steps := status.Steps(len(repos))
	repoWidth := len(fmt.Sprint(len(repos)))
	var totalFiles, totalChunks, totalRefused int
	for i, repo := range repos {
		var opts []semantic.IndexOption
		if tty {
			opts = append(opts, semantic.WithProgress(func(p semantic.IndexProgress) {
				fileWidth := len(fmt.Sprint(p.FilesTotal))
				fmt.Fprintf(w, "\r  [%*d/%d] %s [%*d/%d] %s\033[K",
					repoWidth, i+1, len(repos), repo.Name,
					fileWidth, p.FilesDone, p.FilesTotal, p.Current)
			}))
		}
		stats, err := semantic.IndexRepoSemantic(ctx, semDir, repo, emb, opts...)
		if tty {
			fmt.Fprintf(w, "\r\033[K")
		}
		if err != nil {
			return fmt.Errorf("semantic index %s: %w", repo.Name, err)
		}
		totalFiles += stats.FilesEmbedded
		totalChunks += stats.ChunksEmbedded
		totalRefused += len(stats.Refused)
		writeRefused(w, repo.Name, stats.Refused)
		fmt.Fprintf(
			w, "  [%*d/%d] %s — %d embedded, %d chunks\n",
			repoWidth, i+1, len(repos), repo.Name, stats.FilesEmbedded, stats.ChunksEmbedded,
		)
		steps.Step(i+1, "embedded "+repo.Name)
	}

	summary := fmt.Sprintf(
		"semantic index: %d repo(s), %d file(s) embedded, %d chunk(s)",
		len(repos), totalFiles, totalChunks,
	)
	if totalRefused > 0 {
		summary += fmt.Sprintf(", %d file(s) refused", totalRefused)
	}
	fmt.Fprintln(cmd.OutOrStdout(), summary)

	// A running daemon holds the index from before the rebuild. Shut it down,
	// best-effort, so the next query loads the new one (docs/adr/0053).
	_ = daemon.Shutdown(daemon.DefaultSocketPath())

	// The docs index's build fails the same way: what was refused is listed
	// and the rest is saved, but the run does not pass as clean.
	if totalRefused > 0 {
		return fmt.Errorf(
			"semantic index: %d file(s) refused, listed above; the rest is saved",
			totalRefused,
		)
	}
	status.Done(fmt.Sprintf("embedded %d files in %d repos", totalFiles, len(repos)))
	return nil
}

// writeRefused prints one warning line per file of repo whose vector the
// semantic index refused.
func writeRefused(w io.Writer, repo string, refused []string) {
	for _, msg := range refused {
		fmt.Fprintf(w, "  warning: %s refused %s\n", repo, msg)
	}
}

// cleanIndex deletes the index in indexDir under the sync lock. It keeps
// the lock's own files: deleting them would let a writer that waits for the
// lock take a new file beside the one this run holds.
func cleanIndex(cmd *cobra.Command, indexDir string) error {
	err := withIndexLock(indexDir, func() error {
		entries, err := os.ReadDir(indexDir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if syncer.IsLockFile(e.Name()) {
				continue
			}
			if err := os.RemoveAll(filepath.Join(indexDir, e.Name())); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to remove the index in %s: %w", indexDir, err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "removed the index in %s\n", indexDir)
	return nil
}

func runRepair(cmd *cobra.Command, indexDir string) error {
	w := cmd.OutOrStdout()

	shards, corrupted, err := search.ValidateShards(indexDir)
	if err != nil {
		return fmt.Errorf("validate shards: %w", err)
	}

	if indexJSONFlag {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(shards)
	}

	fmt.Fprintf(w, "Validating %d shard(s)...\n", len(shards))

	healthy := 0
	for _, s := range shards {
		if s.OK {
			healthy++
		} else {
			fmt.Fprintf(w, "  CORRUPT: %s — %s\n", filepath.Base(s.Path), s.Error)
		}
	}
	fmt.Fprintf(w, "  %d healthy, %d corrupted\n", healthy, len(corrupted))

	if len(corrupted) == 0 {
		fmt.Fprintln(w, "\nAll shards are healthy. Nothing to repair.")
		return nil
	}

	var removed []string
	err = withIndexLock(indexDir, func() error {
		state, err := search.LoadState(indexDir)
		if err != nil {
			fmt.Fprintf(w, "State file corrupt, resetting: %v\n", err)
			state = search.EmptyState()
		}
		removed, err = search.RepairIndex(indexDir, state)
		if err != nil {
			return fmt.Errorf("repair failed: %w", err)
		}
		if err := state.Save(indexDir); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to save state: %v\n", err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "\nRemoved %d corrupted shard(s):\n", len(removed))
	for _, p := range removed {
		fmt.Fprintf(w, "  %s\n", filepath.Base(p))
	}
	fmt.Fprintln(w, "\nRun 'csl index' to re-index affected repos.")
	return nil
}
