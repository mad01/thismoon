// Package config manages the suspenders global configuration file.
//
// Loading never writes. Defaults live in memory, and `suspenders config
// init` is the one command that puts a file on disk. A pre-commit hook runs
// in the repo being committed to, so a write on load could land in that repo.
package config

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gobwas/glob"
	"gopkg.in/yaml.v3"

	"github.com/mad01/thismoon/kit/confdir"
	"github.com/mad01/thismoon/kit/internalnames"
)

// Component is the config directory name suspenders owns under the XDG
// config root.
const Component = "suspenders"

// EnvConfig names the config file, overriding the default location. The
// --config flag wins over it.
const EnvConfig = "SUSPENDERS_CONFIG"

// Config holds the global suspenders configuration.
type Config struct {
	Dirs         []string      `yaml:"dirs"`          // directories to scan for git repos
	Exclude      []string      `yaml:"exclude"`       // repo name patterns to exclude (glob)
	TrustedRepos []string      `yaml:"trusted_repos"` // host/owner/repo globs; see TrustsRepo
	Watch        []WatchRule   `yaml:"watch"`         // custom patterns to watch for
	Allowlist    []AllowEntry  `yaml:"allowlist"`     // exact-match values that are known-safe
	Scan         ScanConfig    `yaml:"scan"`          // built-in secret scanner settings
	Guard        GuardConfig   `yaml:"guard"`         // built-in internal-reference guard
	Hooks        HooksConfig   `yaml:"hooks"`         // external hook scripts grouped by event
	History      HistoryConfig `yaml:"history"`       // history clean settings
}

// ScanConfig controls the built-in secret scanner.
type ScanConfig struct {
	Enabled      *bool    `yaml:"enabled"`       // nil = true (backwards compat)
	ExcludeRules []string `yaml:"exclude_rules"` // rule IDs to suppress globally
}

// ScanEnabled returns whether the built-in scan is enabled (default true).
func (s ScanConfig) ScanEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// GuardConfig controls the built-in internal-reference guard.
type GuardConfig struct {
	Enabled       bool     `yaml:"enabled"`
	WorkspaceDirs []string `yaml:"workspace_dirs"`
	BlockedWords  []string `yaml:"blocked_words"`
	Allowlist     []string `yaml:"allowlist"`
	// AllowPhrases are exact phrases neutralized in checked content before
	// name matching, so a sanctioned compound that contains a blocked name
	// passes while the bare name anywhere else still matches.
	AllowPhrases []string `yaml:"allow_phrases"`
	// Include lists shared names files (docs/adr/0016) whose blocked_words,
	// allowlist, and allow_phrases append to the lists above at load time.
	// A listed file that is missing or does not parse is a load error.
	Include      []string `yaml:"include"`
	FilePatterns []string `yaml:"file_patterns"`
}

// HistoryConfig controls history clean behaviour.
type HistoryConfig struct {
	ReplaceTable map[string]string `yaml:"replace_table"` // old string -> new string
	RedactFiles  []string          `yaml:"redact_files"`  // path globs whose blob content is fully redacted
}

// ExternalHook defines a user-configured hook script.
type ExternalHook struct {
	Name         string   `yaml:"name"`
	Command      string   `yaml:"command"`
	FilePatterns []string `yaml:"file_patterns"`
	Repos        []string `yaml:"repos"`
	Enabled      *bool    `yaml:"enabled"` // nil = true
}

// IsEnabled returns whether this external hook is enabled (default true).
func (h ExternalHook) IsEnabled() bool {
	return h.Enabled == nil || *h.Enabled
}

// HooksConfig holds external hook scripts grouped by git event type.
type HooksConfig struct {
	PreCommit []ExternalHook `yaml:"pre_commit"`
	PostMerge []ExternalHook `yaml:"post_merge"`
}

// WatchRule is a user-defined detection pattern.
type WatchRule struct {
	ID          string `yaml:"id"`
	Description string `yaml:"description"`
	Pattern     string `yaml:"pattern"`  // regex
	Severity    string `yaml:"severity"` // high, medium, low
}

// AllowEntry is an exact-match value that should be permitted. If a finding's
// raw (unredacted) match equals Value, it is suppressed. If Paths is set, the
// allowance only applies to files matching those globs.
type AllowEntry struct {
	Match       string   `yaml:"match"`
	Description string   `yaml:"description"`
	Paths       []string `yaml:"paths"` // optional file glob restriction
}

// defaultDirs are the repo-discovery roots `hook install --all` walks when
// the config names none. They are a guess about one machine's layout, which
// is why they stay in memory: writing them into a file makes them look like
// a decision someone made.
var defaultDirs = []string{"~/code/src", "~/workspace"}

// DefaultConfig returns the config suspenders runs with when there is no
// config file.
func DefaultConfig() *Config {
	return (&Config{}).WithDefaults()
}

// WithDefaults fills the fields a config file left out and returns c.
//
// Nil and empty mean different things for Dirs: an absent `dirs` key takes
// the defaults, while an explicit `dirs: []` is a machine saying it
// discovers nothing, and the commands that need dirs report that rather than
// quietly walking two directories the operator did not ask for.
func (c *Config) WithDefaults() *Config {
	if c.Dirs == nil {
		c.Dirs = slices.Clone(defaultDirs)
	}
	return c
}

// Path returns the default path of the config file:
// $XDG_CONFIG_HOME/suspenders/config.yaml, else
// ~/.config/suspenders/config.yaml. An unresolvable home directory is an
// error, never a path relative to the working directory (docs/adr/0011).
func Path() (string, error) {
	return confdir.Path(Component, "config.yaml")
}

// PathFor returns the config file to use: the flag value when given, else
// $SUSPENDERS_CONFIG, else the default path.
func PathFor(flagValue string) (string, error) {
	override := flagValue
	if override == "" {
		override = os.Getenv(EnvConfig)
	}
	if override == "" {
		return Path()
	}
	expanded, err := confdir.Expand(override)
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	return expanded, nil
}

// ExpandPath expands a leading ~ to the user's home directory, returning the
// path unchanged when the home directory cannot be resolved. Its callers
// pass the result to repo discovery, where an unexpanded ~ finds nothing;
// the commands that need a resolvable home fail on Path first.
func ExpandPath(p string) string {
	expanded, err := confdir.Expand(p)
	if err != nil {
		return p
	}
	return expanded
}

// Load reads the config from the default path. It ignores --config and
// $SUSPENDERS_CONFIG; to honor them, resolve the path with PathFor and call
// LoadFrom.
func Load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	return LoadFrom(p)
}

// LoadFrom reads the config from path. A missing file yields the defaults
// with a nil error; a file that exists but cannot be read or parsed is an
// error, which the guard entrypoints turn into a failed hook rather than a
// commit checked against nothing (docs/adr/0010). The names files under
// guard.include are read here too, and one that is missing or broken is the
// same kind of error: the guard would otherwise run against a silently
// shorter list (docs/adr/0016). So is a repo name glob (exclude,
// trusted_repos, a hook's repos), a hook file pattern, or a guard file
// pattern that does not compile.
func LoadFrom(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return DefaultConfig(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := cfg.Guard.loadIncludes(); err != nil {
		return nil, err
	}
	if err := cfg.checkPatterns(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg.WithDefaults(), nil
}

// checkPatterns checks every org/repo name glob (the top-level exclude list
// and each hook's repos), each hook's file_patterns, and the guard's
// file_patterns. One that does not compile is a load error, not an entry the
// matcher skips: a skipped exclude glob guards a repo the config opts out, a
// skipped repos glob or file pattern stops a hook from running, and a guard
// pathspec git cannot use skips files, all without a word
// (tools/suspenders/docs/adr/0001).
func (c *Config) checkPatterns() error {
	if err := checkGlobs(c.Exclude); err != nil {
		return fmt.Errorf("exclude: %w", err)
	}
	if err := checkGlobs(c.TrustedRepos); err != nil {
		return fmt.Errorf("trusted_repos: %w", err)
	}
	if err := checkPathspecs(c.Guard.FilePatterns); err != nil {
		return fmt.Errorf("guard file_patterns: %w", err)
	}
	for _, h := range slices.Concat(c.Hooks.PreCommit, c.Hooks.PostMerge) {
		if err := checkGlobs(h.Repos); err != nil {
			return fmt.Errorf("hook %s repos: %w", h.Name, err)
		}
		if err := checkFilePatterns(h.FilePatterns); err != nil {
			return fmt.Errorf("hook %s file_patterns: %w", h.Name, err)
		}
	}
	return nil
}

// TrustsRepo reports whether repo, a host/owner/repo identity from an origin
// remote, matches a trusted_repos glob, so the suppressions in that repo's
// .suspenders.yaml count (tools/suspenders/docs/adr/0003). The match ignores
// case, as hosts and the usual forges do, and an empty identity matches
// nothing.
func (c *Config) TrustsRepo(repo string) bool {
	if repo == "" {
		return false
	}
	repo = strings.ToLower(repo)
	for _, p := range c.TrustedRepos {
		g, err := glob.Compile(strings.ToLower(p), '/')
		if err != nil {
			// LoadFrom rejects a glob that does not compile, so only a
			// Config built in code gets here, and it trusts nothing more.
			continue
		}
		if g.Match(repo) {
			return true
		}
	}
	return false
}

// checkGlobs compiles each pattern the way the repo matchers do, with '/'
// as the separator.
func checkGlobs(patterns []string) error {
	for _, p := range patterns {
		if _, err := glob.Compile(p, '/'); err != nil {
			return fmt.Errorf("glob %q: %w", p, err)
		}
	}
	return nil
}

// checkFilePatterns runs each pattern through path.Match, the function the
// hook file matcher calls. path.Match reports a syntax error anywhere in the
// pattern, even against an empty name; filepath.Match stops at the first part
// that fails to match, so it misses the error in a pattern like "*.go*[".
func checkFilePatterns(patterns []string) error {
	for _, p := range patterns {
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("glob %q: %w", p, err)
		}
	}
	return nil
}

// loadIncludes appends the lists of every names file under Include to the
// guard's own lists, in include order. Paths take a leading ~. Include
// itself is left as written so `suspenders config` shows which files fed
// the lists.
func (g *GuardConfig) loadIncludes() error {
	for _, p := range g.Include {
		names, err := internalnames.Read(ExpandPath(p))
		if err != nil {
			return fmt.Errorf("include %s: %w", p, err)
		}
		g.BlockedWords = append(g.BlockedWords, names.BlockedWords...)
		g.Allowlist = append(g.Allowlist, names.Allowlist...)
		g.AllowPhrases = append(g.AllowPhrases, names.AllowPhrases...)
	}
	return nil
}

// Write creates path's parent directory and writes cfg to it. It is the
// explicit counterpart to Load's read-only behavior: `suspenders config
// init` calls it, nothing else does.
func Write(path string, cfg *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}
