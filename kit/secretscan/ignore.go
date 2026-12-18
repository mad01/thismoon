package secretscan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gobwas/glob"
	"gopkg.in/yaml.v3"
)

// IgnoreConfig holds per-repo configuration loaded from .suspenders.yaml.
// Fields overlay the global config: per-repo watch rules and allowlist entries
// are appended to global ones; ignore rules/paths/patterns are repo-only.
// Some fields add checks (Watch, Guard.BlockedWords) and the rest drop
// findings; ChecksOnly keeps the first kind, for a file whose author the
// caller does not trust.
type IgnoreConfig struct {
	Rules     []string          `yaml:"rules"`     // rule IDs to suppress
	Paths     []string          `yaml:"paths"`     // file path globs to suppress
	Patterns  []string          `yaml:"patterns"`  // literal match substrings to suppress (for false positives)
	Allowlist []IgnoreAllowItem `yaml:"allowlist"` // exact-match values that are known-safe
	Watch     []WatchEntry      `yaml:"watch"`     // repo-specific custom detection rules
	Guard     GuardOverride     `yaml:"guard"`     // per-repo guard overrides
}

// GuardOverride holds per-repo guard settings layered over the global guard
// config: allowlist and blocked_words entries are appended to the global ones.
type GuardOverride struct {
	Allowlist    []string `yaml:"allowlist"`     // names safe to reference in this repo
	BlockedWords []string `yaml:"blocked_words"` // extra names blocked in this repo
}

// IgnoreAllowItem is an exact value that should be permitted in a per-repo config.
type IgnoreAllowItem struct {
	Match       string   `yaml:"match"`
	Description string   `yaml:"description"`
	Paths       []string `yaml:"paths"`
}

// WatchEntry is a custom detection rule defined in a per-repo config.
type WatchEntry struct {
	ID          string `yaml:"id"`
	Description string `yaml:"description"`
	Pattern     string `yaml:"pattern"`
	Severity    string `yaml:"severity"`
}

// LoadIgnoreConfig reads and parses the ignore file at path.
func LoadIgnoreConfig(path string) (*IgnoreConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg IgnoreConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &cfg, nil
}

// Suppresses reports whether ic holds an entry that drops a finding or a
// blocked name: a rule ID, path glob, pattern or allowlist entry, or a guard
// allowlist name.
func (ic *IgnoreConfig) Suppresses() bool {
	return len(ic.Rules) > 0 || len(ic.Paths) > 0 || len(ic.Patterns) > 0 ||
		len(ic.Allowlist) > 0 || len(ic.Guard.Allowlist) > 0
}

// ChecksOnly returns a copy of ic that keeps only the entries that add
// checks, its watch rules and guard blocked words, and none that Suppresses
// counts.
func (ic *IgnoreConfig) ChecksOnly() *IgnoreConfig {
	return &IgnoreConfig{
		Watch: ic.Watch,
		Guard: GuardOverride{BlockedWords: ic.Guard.BlockedWords},
	}
}

// ShouldIgnore returns true when the finding matches any ignore rule.
func (ic *IgnoreConfig) ShouldIgnore(f Finding) bool {
	for _, ruleID := range ic.Rules {
		if strings.EqualFold(ruleID, f.Rule.ID) {
			return true
		}
	}

	for _, pattern := range ic.Paths {
		g, err := glob.Compile(pattern, '/')
		if err != nil {
			// applyIgnoreConfig rejects a glob that does not compile when the
			// file loads (tools/suspenders/docs/adr/0001), so the scanner
			// never gets here.
			continue
		}
		if matchPath(g, f.File) {
			return true
		}
	}

	for _, p := range ic.Patterns {
		if strings.Contains(f.RawMatch, p) || strings.Contains(f.Match, p) ||
			strings.Contains(f.Context, p) {
			return true
		}
	}

	return false
}

// matchPath tests whether g matches path, compensating for a gobwas/glob
// quirk: a leading "**/" requires at least one path component before the
// next literal segment, so "**/tools/foo" fails against the relative path
// "tools/foo". Prefixing "./" provides that component without changing the
// path's meaning, making the glob behave like .gitignore's "**/" which
// matches at any depth including the root.
func matchPath(g *glob.Pattern, path string) bool {
	if g.Match(path) {
		return true
	}
	if !filepath.IsAbs(path) {
		return g.Match("./" + path)
	}
	return false
}
