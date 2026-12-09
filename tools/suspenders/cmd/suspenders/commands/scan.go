package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/fatih/color"
	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/repofind"
	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
	"github.com/mad01/thismoon/tools/suspenders/internal/guard"
)

// skipCollector accumulates files the scanner or guard skipped (too large,
// unreadable, a submodule pointer) so they surface as one aggregated note
// rather than one stderr line each (tools/suspenders/docs/adr/0001). Safe for
// concurrent use, as secretscan asks of an OnSkip callback.
type skipCollector struct {
	mu    sync.Mutex
	files []string
}

func (c *skipCollector) scannerSkip(sk secretscan.SkippedFile) { c.add(sk.Path, sk.Reason) }
func (c *skipCollector) guardSkip(sk guard.SkippedFile)        { c.add(sk.Path, sk.Reason) }

func (c *skipCollector) add(path, reason string) {
	// An unreadable file's reason carries the OS error, which names the path.
	entry := fmt.Sprintf("%s (%s)", termSafe(path), termSafe(reason))
	c.mu.Lock()
	c.files = append(c.files, entry)
	c.mu.Unlock()
}

// report prints one aggregated note to stderr if any files were skipped. Each
// entry carries its own reason, since the reasons differ.
func (c *skipCollector) report() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.files) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "skipped %d file(s): %s\n",
		len(c.files), strings.Join(c.files, ", "))
}

// termSafe returns s unchanged when a terminal draws it as written, and in Go
// quoted form otherwise. A path, name or skip reason from a repo can hold a
// newline, an escape sequence or invalid UTF-8 that would move the cursor or
// redraw the output the user reads to judge a commit.
func termSafe(s string) string {
	if drawsAsWritten(s, false) {
		return s
	}
	return strconv.Quote(s)
}

// termSafeLine is termSafe for a line of file content, where a tab is
// ordinary indentation, not a trick.
func termSafeLine(s string) string {
	if drawsAsWritten(s, true) {
		return s
	}
	return strconv.Quote(s)
}

// drawsAsWritten reports whether s is valid UTF-8 made only of runes
// strconv.IsPrint accepts, plus tabs when allowTab is set. That rejects C0 and
// C1 controls, DEL, and format runes such as bidi overrides, which reorder
// what the terminal draws.
func drawsAsWritten(s string, allowTab bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == '\t' && allowTab {
			continue
		}
		if !strconv.IsPrint(r) {
			return false
		}
	}
	return true
}

var (
	scanStaged         bool
	scanFailOnFindings bool
)

func init() {
	scanCmd.Flags().
		BoolVar(&scanStaged, "staged", false, "scan only git-staged files (for pre-commit hook use)")
	scanCmd.Flags().
		BoolVar(&scanFailOnFindings, "fail-on-findings", false, "exit with code 1 if findings are detected")
	rootCmd.AddCommand(scanCmd)
}

var scanCmd = &cobra.Command{
	Use:   "scan [path]",
	Short: "Scan a directory or repository for secrets",
	Long:  "Scan files for checked-in tokens, passwords, API keys, private keys, and other secrets. Defaults to the current directory.",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runScan,
}

func runScan(cmd *cobra.Command, args []string) error {
	root := "."
	if len(args) > 0 {
		root = args[0]
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}

	// A broken config fails the scan instead of silently scanning without
	// the configured guard, watch rules, and allowlist (docs/adr/0010).
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	s, err := buildScanner(root, cfg)
	if err != nil {
		return err
	}

	skips := &skipCollector{}
	s.OnSkip = skips.scannerSkip

	var findings []secretscan.Finding
	if scanStaged {
		findings, err = s.ScanStaged(root)
	} else {
		findings, err = s.ScanDir(root)
	}
	if err != nil {
		return err
	}

	blocked, err := checkBlockedNames(root, cfg, skips)
	if err != nil {
		return err
	}

	skips.report()

	if len(findings) == 0 && len(blocked) == 0 {
		color.Green("No findings.")
		return nil
	}

	if len(findings) > 0 {
		printFindings(findings, root)
	}
	if len(blocked) > 0 {
		printBlockedNames(blocked)
	}

	if scanFailOnFindings {
		return secretscan.ErrFindingsFound
	}
	return nil
}

// checkBlockedNames runs the guard over the scan target when the guard is
// enabled and root is a public repo (not guard-exempt via workspace dirs or
// the top-level exclude patterns). Staged scans use the staged-diff check so
// `scan --staged` matches the pre-commit hook; full scans check every tracked
// file in the working tree.
func checkBlockedNames(
	root string,
	cfg *config.Config,
	skips *skipCollector,
) ([]guard.Finding, error) {
	if cfg == nil || !cfg.Guard.Enabled || guardExempt(root, cfg) {
		return nil, nil
	}
	// The guard protects public repos; a plain directory has no remote to be
	// public on, and the guard's git plumbing would fail there anyway.
	if !repofind.InsideWorkTree(root) {
		return nil, nil
	}
	gcfg, err := guardConfigFor(root, cfg)
	if err != nil {
		return nil, fmt.Errorf("guard check failed: %w (fix the cause and run again)", err)
	}
	g := guard.New(gcfg)
	if skips != nil {
		g.OnSkip = skips.guardSkip
	}
	if scanStaged {
		return g.Check(root)
	}
	return g.CheckDir(root)
}

func printBlockedNames(findings []guard.Finding) {
	red := color.New(color.FgRed, color.Bold)
	yellow := color.New(color.FgYellow)
	cyan := color.New(color.FgCyan)

	fmt.Printf("\nFound %d blocked name reference(s):\n\n", len(findings))

	for _, f := range findings {
		_, _ = red.Printf("  [guard] blocked name reference\n")
		switch {
		case f.File != "" && f.Line == 0:
			_, _ = cyan.Printf("    %s (file path)\n", termSafe(f.File))
		case f.File != "":
			_, _ = cyan.Printf("    %s:%d\n", termSafe(f.File), f.Line)
		}
		_, _ = yellow.Printf("    %s\n\n", termSafe(f.Match))
	}
}

// buildScanner constructs a Scanner from the default rules plus any watch
// rules, exclude-rules filter, and allowlist in cfg, and wires the per-repo
// .suspenders.yaml ignore file under root when present. Both `scan` and the
// pre-commit hook build through here so the two paths detect identically.
// A watch rule or allowlist entry that does not compile is an error naming
// the config file, never a skip (tools/suspenders/docs/adr/0001).
func buildScanner(root string, cfg *config.Config) (*secretscan.Scanner, error) {
	rules := append([]secretscan.Rule{}, secretscan.DefaultRules...)
	if cfg != nil {
		for _, w := range cfg.Watch {
			r, err := secretscan.NewWatchRule(w.ID, w.Description, w.Pattern, w.Severity)
			if err != nil {
				return nil, globalConfigError(err)
			}
			rules = append(rules, r)
		}
		rules = applyExcludeRules(rules, cfg.Scan.ExcludeRules)
	}

	s := secretscan.New(rules)

	if cfg != nil {
		for i, a := range cfg.Allowlist {
			if err := s.AddAllowance(a.Match, a.Description, a.Paths); err != nil {
				return nil, globalConfigError(fmt.Errorf("allowlist entry %d: %w", i+1, err))
			}
		}
	}

	s.IgnoreFile = repoConfigPath(root)
	return s, nil
}

// globalConfigError prefixes err with the global config file's path, so an
// invalid entry names the file to fix the way a per-repo one does.
func globalConfigError(err error) error {
	path, perr := configFilePath()
	if perr != nil {
		path = "global config"
	}
	return fmt.Errorf("%s: %w", path, err)
}

// repoConfigPath returns the per-repo .suspenders.yaml (or .yml) for root:
// root itself is checked first, then the enclosing git top-level, so scanning
// a subdirectory still honors the repo's config. Returns "" when none exists.
func repoConfigPath(root string) string {
	dirs := []string{root}
	if out, err := exec.Command("git", "-C", root, "rev-parse", "--show-toplevel").Output(); err == nil {
		if top := strings.TrimSpace(string(out)); top != "" && top != root {
			dirs = append(dirs, top)
		}
	}
	for _, dir := range dirs {
		for _, name := range []string{".suspenders.yaml", ".suspenders.yml"} {
			p := filepath.Join(dir, name)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

// guardConfigFor layers the per-repo guard overrides from .suspenders.yaml
// over the global guard config: repo-local allowlist and blocked_words
// entries are appended to the global ones. A per-repo file that exists but
// cannot be read or parsed is an error, not a fallback to the global lists,
// which would drop the names that repo guards (tools/suspenders/docs/adr/0001).
func guardConfigFor(root string, cfg *config.Config) (config.GuardConfig, error) {
	gcfg := cfg.Guard
	p := repoConfigPath(root)
	if p == "" {
		return gcfg, nil
	}
	ic, err := secretscan.LoadIgnoreConfig(p)
	if err != nil {
		return config.GuardConfig{}, fmt.Errorf("per-repo config: %w", err)
	}
	gcfg.Allowlist = appendCopy(gcfg.Allowlist, ic.Guard.Allowlist)
	gcfg.BlockedWords = appendCopy(gcfg.BlockedWords, ic.Guard.BlockedWords)
	return gcfg, nil
}

// appendCopy returns base with extra appended, copying when extra is
// non-empty so the global config's slices are never mutated in place.
func appendCopy(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	merged := make([]string, 0, len(base)+len(extra))
	merged = append(merged, base...)
	return append(merged, extra...)
}

// applyExcludeRules drops rules whose ID appears in excludeIDs.
func applyExcludeRules(rules []secretscan.Rule, excludeIDs []string) []secretscan.Rule {
	if len(excludeIDs) == 0 {
		return rules
	}
	excluded := make(map[string]bool, len(excludeIDs))
	for _, id := range excludeIDs {
		excluded[id] = true
	}
	filtered := rules[:0]
	for _, r := range rules {
		if !excluded[r.ID] {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

func printFindings(findings []secretscan.Finding, root string) {
	red := color.New(color.FgRed, color.Bold)
	yellow := color.New(color.FgYellow)
	cyan := color.New(color.FgCyan)

	fmt.Printf("\nFound %d potential secret(s):\n\n", len(findings))

	for _, f := range findings {
		rel, err := filepath.Rel(root, f.File)
		if err != nil {
			rel = f.File
		}
		rel = termSafe(rel)
		_, _ = red.Printf("  [%s] %s (%s)\n", f.Rule.Severity, f.Rule.Description, f.Rule.ID)
		if f.Line == 0 {
			_, _ = cyan.Printf("    %s\n", rel)
		} else {
			_, _ = cyan.Printf("    %s:%d:%d\n", rel, f.Line, f.Column)
		}
		_, _ = yellow.Printf("    %s\n\n", termSafeLine(f.Context))
	}
}
