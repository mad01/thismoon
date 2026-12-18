package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/fatih/color"
	"github.com/gobwas/glob"
	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/kit/repofind"
	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
	"github.com/mad01/thismoon/tools/suspenders/internal/guard"
	"github.com/mad01/thismoon/tools/suspenders/internal/hook"
)

var hookAll bool

func init() {
	hookInstallCmd.Flags().
		BoolVar(&hookAll, "all", false, "install hooks in all discovered repositories")
	hookUpdateCmd.Flags().
		BoolVar(&hookAll, "all", false, "update hooks in all discovered repositories")
	hookUninstallCmd.Flags().
		BoolVar(&hookAll, "all", false, "uninstall hooks from all discovered repositories")
	hookStatusCmd.Flags().
		BoolVar(&hookAll, "all", false, "show status for all discovered repositories")

	hookCmd.AddCommand(hookInstallCmd)
	hookCmd.AddCommand(hookUninstallCmd)
	hookCmd.AddCommand(hookUpdateCmd)
	hookCmd.AddCommand(hookStatusCmd)
	hookCmd.AddCommand(hookRunCmd)
	rootCmd.AddCommand(hookCmd)
}

var hookCmd = &cobra.Command{
	Use:   "hook",
	Short: "Manage git hooks",
}

var hookInstallCmd = &cobra.Command{
	Use:   "install [path]",
	Short: "Install git hooks",
	Long:  "Install suspenders-managed git hooks to a repository. Use --all to install to all discovered repositories.",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runHookInstall,
}

var hookUninstallCmd = &cobra.Command{
	Use:   "uninstall [path]",
	Short: "Uninstall git hooks",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runHookUninstall,
}

var hookUpdateCmd = &cobra.Command{
	Use:   "update [path]",
	Short: "Update outdated git hooks",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runHookUpdate,
}

var hookStatusCmd = &cobra.Command{
	Use:   "status [path]",
	Short: "Show git hook status",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runHookStatus,
}

var hookRunCmd = &cobra.Command{
	Use:   "run <event>",
	Short: "Run hooks for a git event (called by git hook scripts)",
	Long:  "Dispatches to configured external hooks and built-in checks for the given event. Normally called from .git/hooks/<event>, not directly.",
	Args:  cobra.ExactArgs(1),
	RunE:  runHookRun,
}

// configuredEvents returns which events should be installed based on config.
// pre-commit is always included (scan is enabled by default).
// post-merge is included if any post_merge hooks are configured.
func configuredEvents(cfg *config.Config) []hook.Event {
	events := []hook.Event{hook.PreCommit}
	if cfg != nil && len(cfg.Hooks.PostMerge) > 0 {
		events = append(events, hook.PostMerge)
	}
	return events
}

func runHookInstall(cmd *cobra.Command, args []string) error {
	mgr := hook.New()
	// A broken config must fail the command, not silently disable the guard
	// and external hooks (docs/adr/0010).
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	events := configuredEvents(cfg)

	if hookAll {
		repos, err := discoverRepos()
		if err != nil {
			return err
		}
		return forEachRepo(repos, "Installing", func(r repofind.Repo) error {
			return mgr.Install(r.Path, events)
		})
	}

	repoPath, err := resolveRepoPath(args)
	if err != nil {
		return err
	}
	if err := mgr.Install(repoPath, events); err != nil {
		return err
	}
	color.Green("Hooks installed in %s (%s)", repoPath, eventNames(events))
	return nil
}

func runHookUninstall(cmd *cobra.Command, args []string) error {
	mgr := hook.New()
	allEvents := []hook.Event{hook.PreCommit, hook.PostMerge}

	if hookAll {
		repos, err := discoverRepos()
		if err != nil {
			return err
		}
		return forEachRepo(repos, "Uninstalling", func(r repofind.Repo) error {
			return mgr.Uninstall(r.Path, allEvents)
		})
	}

	repoPath, err := resolveRepoPath(args)
	if err != nil {
		return err
	}
	if err := mgr.Uninstall(repoPath, allEvents); err != nil {
		return err
	}
	color.Green("Hooks uninstalled from %s", repoPath)
	return nil
}

func runHookUpdate(cmd *cobra.Command, args []string) error {
	mgr := hook.New()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	events := configuredEvents(cfg)

	if hookAll {
		repos, err := discoverRepos()
		if err != nil {
			return err
		}
		updated := 0
		err = forEachRepo(repos, "Checking", func(r repofind.Repo) error {
			for _, event := range events {
				if !mgr.NeedsUpdate(r.Path, event) {
					continue
				}
				updated++
				if err := mgr.Update(r.Path, event); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if updated == 0 {
			color.Green("All hooks are up to date.")
		}
		return nil
	}

	repoPath, err := resolveRepoPath(args)
	if err != nil {
		return err
	}
	updated := false
	for _, event := range events {
		if !mgr.NeedsUpdate(repoPath, event) {
			continue
		}
		if err := mgr.Update(repoPath, event); err != nil {
			return err
		}
		updated = true
		color.Green("Updated %s hook in %s", event, repoPath)
	}
	if !updated {
		color.Green("All hooks are up to date.")
	}
	return nil
}

func runHookStatus(cmd *cobra.Command, args []string) error {
	mgr := hook.New()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	events := configuredEvents(cfg)

	if hookAll {
		repos, err := discoverRepos()
		if err != nil {
			return err
		}
		green := color.New(color.FgGreen)
		yellow := color.New(color.FgYellow)
		red := color.New(color.FgRed)
		cyan := color.New(color.FgCyan)

		for _, r := range repos {
			var parts []string
			for _, event := range events {
				status := mgr.Status(r.Path, event)
				parts = append(parts, fmt.Sprintf("%s:%s", event, status))
			}
			summary := strings.Join(parts, " ")

			c := green
			if strings.Contains(summary, "error") {
				c = red
			} else if strings.Contains(summary, "outdated") {
				c = yellow
			} else if strings.Contains(summary, "not-installed") {
				c = red
			} else if strings.Contains(summary, "foreign") {
				c = cyan
			}
			_, _ = c.Printf("  %-50s %s\n", r.Name, summary)
		}
		return nil
	}

	repoPath, err := resolveRepoPath(args)
	if err != nil {
		return err
	}
	for _, event := range events {
		status := mgr.Status(repoPath, event)
		fmt.Printf("  %s: %s\n", event, status)
	}
	return nil
}

// runHookRun is the dispatcher called from git hook scripts.
func runHookRun(cmd *cobra.Command, args []string) error {
	eventName := args[0]

	root, err := filepath.Abs(".")
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}

	// Fail the hook run on a present-but-broken config rather than silently
	// running with the guard and external hooks disabled (docs/adr/0010).
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	switch hook.Event(eventName) {
	case hook.PreCommit:
		return runPreCommit(root, cfg)
	case hook.PostMerge:
		return runPostMerge(root, cfg)
	default:
		return fmt.Errorf("unknown event: %s", eventName)
	}
}

func runPreCommit(root string, cfg *config.Config) error {
	repoName := repoNameFromPath(root)

	// Aggregate the files the guard and scan skipped (too large, unreadable, a
	// submodule pointer) into one note, printed on every return path
	// (including a blocked commit).
	skips := &skipCollector{}
	defer skips.report()

	if cfg != nil {
		for _, h := range cfg.Hooks.PreCommit {
			if !h.IsEnabled() {
				continue
			}
			if !matchesRepo(repoName, h.Repos) {
				continue
			}
			if len(h.FilePatterns) > 0 {
				staged, err := guard.StagedFiles(root)
				if err == nil && !anyFileMatches(staged, h.FilePatterns) {
					continue
				}
			}
			if err := runShellCommand(h.Command, root); err != nil {
				return fmt.Errorf("hook %s: %w", h.Name, err)
			}
		}
	}

	guardRuns := cfg != nil && cfg.Guard.Enabled && !guardExempt(root, cfg)
	scanRuns := cfg == nil || cfg.Scan.ScanEnabled()
	if guardRuns || scanRuns {
		noteIgnoredRepoConfig(os.Stderr, root, cfg)
	}

	if guardRuns {
		findings, err := stagedGuardCheck(root, cfg, skips)
		if err != nil {
			// A guard that cannot run blocks the commit, like an unreadable
			// staged file (tools/suspenders/docs/adr/0001).
			return fmt.Errorf("guard check failed: %w (commit blocked; fix the cause and "+
				"commit again, or bypass with git commit --no-verify)", err)
		}
		if len(findings) > 0 {
			printGuardFindings(findings)
			notify.EmitSync(notify.Event{
				Source: "suspenders",
				Level:  "warn",
				Kind:   "suspenders.commit-blocked.guard",
				Title:  fmt.Sprintf("commit blocked: %d internal reference(s)", len(findings)),
				Tags:   map[string]string{"repo": repoName, "check": "guard"},
			})
			return secretscan.ErrFindingsFound
		}
	}

	if scanRuns {
		return runBuiltinScan(root, cfg, skips)
	}

	return nil
}

// stagedGuardCheck runs the guard over the staged diff with the repo's guard
// config, so a per-repo config that cannot be parsed fails the check like any
// other guard error.
func stagedGuardCheck(
	root string,
	cfg *config.Config,
	skips *skipCollector,
) ([]guard.Finding, error) {
	gcfg, err := guardConfigFor(root, cfg)
	if err != nil {
		return nil, err
	}
	g := guard.New(gcfg)
	g.OnSkip = skips.guardSkip
	return g.Check(root)
}

// guardExempt reports whether the guard should not run in the repo at root:
// repos inside guard.workspace_dirs are internal by definition, and repos
// whose org/repo name matches a top-level exclude pattern are opted out
// explicitly. Neither affects name collection — an exempt repo's own name
// still contributes blocked names for other repos.
func guardExempt(root string, cfg *config.Config) bool {
	if isInsideWorkspaceDirs(root, cfg.Guard.WorkspaceDirs) {
		return true
	}
	return len(cfg.Exclude) > 0 && matchesRepo(repoNameFromPath(root), cfg.Exclude)
}

func isInsideWorkspaceDirs(repoPath string, dirs []string) bool {
	abs, err := filepath.Abs(repoPath)
	if err != nil {
		return false
	}
	for _, d := range dirs {
		expanded := config.ExpandPath(d)
		expanded, err := filepath.Abs(expanded)
		if err != nil {
			// Abs fails only when the working directory is gone. Skipping the
			// entry leaves the repo guarded.
			continue
		}
		if strings.HasPrefix(abs, expanded+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func runPostMerge(root string, cfg *config.Config) error {
	if cfg == nil {
		return nil
	}
	repoName := repoNameFromPath(root)

	for _, h := range cfg.Hooks.PostMerge {
		if !h.IsEnabled() {
			continue
		}
		if !matchesRepo(repoName, h.Repos) {
			continue
		}
		if len(h.FilePatterns) > 0 {
			// A file list git cannot give runs the hook, as in pre-commit.
			merged, err := mergedFiles(root)
			if err == nil && !anyFileMatches(merged, h.FilePatterns) {
				continue
			}
		}
		if err := runShellCommand(h.Command, root); err != nil {
			fmt.Fprintf(os.Stderr, "warning: post-merge hook %s: %v\n", h.Name, err)
		}
	}
	return nil
}

// mergedFiles lists the paths a merge changed, for the file_patterns of a
// post-merge hook. git merge points ORIG_HEAD at the commit it started from.
// A squash merge leaves HEAD there and stages its result, so staged paths
// count too. --no-renames lists both ends of a rename, and -z keeps git from
// quoting an unusual name, which would hide its extension from a pattern.
func mergedFiles(root string) ([]string, error) {
	var files []string
	for _, args := range [][]string{
		{"diff", "-z", "--name-only", "--no-renames", "ORIG_HEAD", "HEAD", "--"},
		{"diff", "-z", "--name-only", "--no-renames", "--cached", "--"},
	} {
		out, err := repofind.GitCommand(root, args...).Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		for name := range strings.SplitSeq(string(out), "\x00") {
			if name != "" {
				files = append(files, name)
			}
		}
	}
	return files, nil
}

func runBuiltinScan(root string, cfg *config.Config, skips *skipCollector) error {
	s, err := buildScanner(root, cfg)
	if err != nil {
		return err
	}
	if skips != nil {
		s.OnSkip = skips.scannerSkip
	}

	findings, err := s.ScanStaged(root)
	if err != nil {
		return err
	}

	if len(findings) == 0 {
		return nil
	}

	printFindings(findings, root)
	notify.EmitSync(notify.Event{
		Source: "suspenders",
		Level:  "warn",
		Kind:   "suspenders.commit-blocked.scan",
		Title:  fmt.Sprintf("commit blocked: %d secret finding(s)", len(findings)),
		Tags:   map[string]string{"repo": repoNameFromPath(root), "check": "scan"},
	})
	return secretscan.ErrFindingsFound
}

func printGuardFindings(findings []guard.Finding) {
	red := color.New(color.FgRed, color.Bold)
	_, _ = red.Fprintf(os.Stderr, "Blocked:")
	fmt.Fprintf(os.Stderr, " staged changes reference internal repo names:\n")
	for _, f := range findings {
		if f.File != "" {
			fmt.Fprintf(os.Stderr, "  %s (in the file path %s)\n", termSafe(f.Match),
				termSafe(f.File))
			continue
		}
		fmt.Fprintf(os.Stderr, "  %s\n", termSafe(f.Match))
	}
	fmt.Fprintf(
		os.Stderr,
		"\nThis is a public repo. Remove internal references before committing.\n",
	)
	fmt.Fprintf(os.Stderr, "To bypass: git commit --no-verify\n")
}

func runShellCommand(command, dir string) error {
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func repoNameFromPath(repoPath string) string {
	remote, err := readGitRemote(repoPath)
	if err != nil {
		parent := filepath.Base(filepath.Dir(repoPath))
		return parent + "/" + filepath.Base(repoPath)
	}
	name := repofind.ParseRemote(remote)
	if name == "" {
		parent := filepath.Base(filepath.Dir(repoPath))
		return parent + "/" + filepath.Base(repoPath)
	}
	return name
}

func readGitRemote(repoPath string) (string, error) {
	out, err := repofind.GitCommand(repoPath, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func matchesRepo(repoName string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		g, err := glob.Compile(p, '/')
		if err != nil {
			// config.LoadFrom rejects a repo glob that does not compile, so
			// only a Config built in code reaches this skip.
			continue
		}
		if g.Match(repoName) {
			return true
		}
	}
	return false
}

// anyFileMatches reports whether a file's base name matches one of the
// patterns. Git lists paths with '/', so it uses path, and
// config.LoadFrom checks file_patterns with the same path.Match.
func anyFileMatches(files []string, patterns []string) bool {
	for _, f := range files {
		for _, p := range patterns {
			matched, err := path.Match(p, path.Base(f))
			if err != nil {
				// config.LoadFrom rejects a file pattern that does not
				// compile, so only a Config built in code reaches this skip.
				continue
			}
			if matched {
				return true
			}
		}
	}
	return false
}

func eventNames(events []hook.Event) string {
	names := make([]string, len(events))
	for i, e := range events {
		names[i] = string(e)
	}
	return strings.Join(names, ", ")
}

func resolveRepoPath(args []string) (string, error) {
	p := "."
	if len(args) > 0 {
		p = args[0]
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	if !repofind.IsRepo(abs) {
		return "", fmt.Errorf("%s is not a git repository", abs)
	}
	return abs, nil
}

func discoverRepos() ([]repofind.Repo, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	// An empty dirs list is only reachable when the config file spells it
	// out, and walking nothing used to end in "no repositories found",
	// which reads as "your directories are empty" rather than "there are no
	// directories".
	if len(cfg.Dirs) == 0 {
		path, pathErr := configFilePath()
		if pathErr != nil {
			return nil, pathErr
		}
		return nil, fmt.Errorf(
			"config sets no dirs — nothing to discover; list the directories to walk under dirs in %s",
			path,
		)
	}

	expanded := make([]string, len(cfg.Dirs))
	for i, d := range cfg.Dirs {
		expanded[i] = config.ExpandPath(d)
	}

	repos, err := repofind.Find(expanded, cfg.Exclude)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("no repositories found in configured directories")
	}
	return repos, nil
}

func forEachRepo(repos []repofind.Repo, action string, fn func(repofind.Repo) error) error {
	var errs int
	for _, r := range repos {
		if err := fn(r); err != nil {
			color.Red("  %s %s: %v", action, r.Name, err)
			errs++
		} else {
			color.Green("  %s %s", action, r.Name)
		}
	}
	if errs > 0 {
		return fmt.Errorf("%d error(s) occurred", errs)
	}
	return nil
}
