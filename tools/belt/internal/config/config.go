// Package config loads the config surfaces belt reads. Belt-owned settings
// live in ~/.config/belt/config.yaml (guard and hint toggles, the
// internal-name list, guard rules), with a legacy config.toml fallback.
// The config is standalone: belt reads no other tool's config file and has
// no machine-profile concept (docs/adr/0010). The one exception is the Bash
// deny patterns from the Claude settings (~/.claude/settings.json +
// settings.local.json), behind the claude_settings gate. The shared names
// files listed under internal_names.include are belt-named surfaces, not
// another tool's file (docs/adr/0016).
//
// Absent and invalid are different answers here. A missing config file
// means the built-in defaults (every guard armed, no rules). A config file
// that is present but unparseable or invalid, or a listed include that is
// missing or broken, is an error every caller must surface (docs/adr/0010).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"

	"github.com/mad01/thismoon/kit/confdir"
	"github.com/mad01/thismoon/kit/internalnames"
)

// Component is belt's config directory name under the XDG config root.
const Component = "belt"

// EnvConfig names the config file, overriding the default location. The
// --config flag wins over it.
const EnvConfig = "BELT_CONFIG"

// Guard event names. They live here rather than in the guard package
// because the config file names them (custom_guards.<name>.event) and this
// package validates what it reads; internal/guard aliases these constants.
const (
	EventBash  = "bash"  // matcher: Bash
	EventWrite = "write" // matcher: Write|Edit
	// EventExternalText is the guard-side twin of the hint event of the same
	// name: PreToolUse on the MCP tools that publish text to a public code
	// host. Which tools those are is consuming-repo wiring (docs/adr/0006);
	// a guard on this event treats every call that reaches it as public.
	EventExternalText = "external-text"
)

// Guard and rule modes. "hard" denies, "soft" downgrades the denial to a
// warn event on the events service; which one is the default depends on the
// rule (identity mismatches default to hard, work-hours nudges to soft).
const (
	ModeHard = "hard"
	ModeSoft = "soft"
)

// The hint events a custom hint may register on. They live here for the
// same reason the guard events do: the config file names them
// (custom_hints.<name>.event) and this package validates what it reads;
// internal/hint aliases them. Both run before a conversation's first
// prompt: session-start for the session, subagent-start for each subagent
// it spawns, whose context the advice lands in.
const (
	HintEventSessionStart  = "session-start"
	HintEventSubagentStart = "subagent-start"
)

// CustomHintEvents lists the events custom_hints.<name>.event accepts. The
// field is a string rather than a bool so prompt and post-tool events can
// join this list later without a schema break; until they do, validation
// rejects them by name so a config does not register a hint on an event the
// binary never runs it on.
var CustomHintEvents = []string{HintEventSessionStart, HintEventSubagentStart}

// CustomHintTimeout is the default budget for one external hint run: a
// session-start hook runs before the first prompt, and a slow external must
// cost nothing but this budget.
// custom_hints.<name>.timeout_ms overrides it per hint.
const CustomHintTimeout = 400 * time.Millisecond

// DefaultLargeFileLines is the file length, in lines, at which a whole-file
// read counts as large when large_file_lines is unset: the large-read guard
// refuses a whole-file Read of such a file, and the read-size hint speaks
// after one. Below it, reading the whole file is usually the right call.
const DefaultLargeFileLines = 600

// DefaultRangedReadShare is the share of a large file's lines an agent may
// put in context through Reads before the large-read guard refuses the next
// ranged Read of it, when guards.large-read.ranged_read_share is unset.
const DefaultRangedReadShare = 0.5

// DefaultSmallRangeLines is the longest ranged Read the large-read guard
// lets through past that share, when guards.large-read.small_range_lines is
// unset: room for the lines an agent is about to edit.
const DefaultSmallRangeLines = 100

// SoftModeGuards lists the built-in guards that read a `mode:` toggle.
// Every other guard ignores it, so setting mode: soft on one of them is a
// config error rather than a quietly ignored key — the shape that lets an
// operator believe a guard was downgraded while it still blocks (or, worse,
// believe it blocks while they meant to soften it). A guard package test
// pins this list to the ids that actually call Toggle.Soft.
var SoftModeGuards = []string{
	"direct-deny-list", "script-deny-list", "publish-internal-names", "git-discard",
	"file-discard",
}

// The modes of the guards in HintModeGuards. "hint" (the default) lets the
// call through and puts the guard's reason in the model's context beside it;
// "deny" refuses the call with that reason.
const (
	ModeHint = "hint"
	ModeDeny = "deny"
)

// HintModeGuards lists the built-in guards whose mode is hint or deny rather
// than hard or soft. Their subject is a working habit, not lost work, so the
// default lets the call through and tells the model, and deny is the setting
// for a machine that wants the habit enforced. Validation holds each id to
// its own pair of values.
var HintModeGuards = []string{"main-checkout"}

// DefaultWorktreeRoot is the directory the main-checkout guard names for a
// new linked worktree when worktree_root is unset, the root the loom skill
// claims worktrees under.
const DefaultWorktreeRoot = "~/.worktrees"

// Config is everything a guard or hint needs to decide.
type Config struct {
	Guards map[string]Toggle
	Hints  map[string]Toggle
	// DirectMainRepos names the repos whose workflow is direct-to-main:
	// single-writer store clones and config repos that never take PRs.
	// Read by git-push-main (the push is allowed) and the commit-policy
	// hint (the branch + PR advice is silenced) only (docs/adr/0013).
	DirectMainRepos []string
	// PublicRepos names the repos whose content is public or headed
	// there. Read by the two internal-name guards (write-internal-names,
	// publish-internal-names) only. Patterns are canonical host/owner/repo
	// or a trailing /* org wildcard. nil means the key is absent, and every
	// github.com repo is public-bound (docs/adr/0015).
	PublicRepos    []string
	Names          InternalNames
	ClaudeSettings ClaudeSettings         // gate on reading the Claude settings files
	ClaudeDeny     []string               // Bash deny prefixes from the Claude settings; empty when the read is disabled
	GitIdentity    []GitIdentity          // git-identity rules, first matching rule wins
	CommitGuards   []CommitGuard          // commit-guard rules, every rule is checked
	CustomGuards   map[string]CustomGuard // external-command guards keyed by guard name
	CustomHints    map[string]CustomHint  // external-command hints keyed by hint name
	Ledger         Ledger                 // what `belt record` posts, and where
	Watch          Watch                  // whether and how `belt watch` polls for items
	Allows         map[string]Allow       // per-allow switch and roots; every allow is off until enabled
	// ClaudeSettingsFiles lists the Claude settings files belt doctor reads
	// hook entries from on demand (~/.claude/settings.json and
	// settings.local.json); nil when the read is disabled.
	ClaudeSettingsFiles []string
	// ClaudeSources locates the settings sources Claude Code reads auto
	// memory from; nil when the read is disabled. The agent-memory hint
	// reads them only for a session started with --agent claude-code, so no
	// other hook pays for the read. A separate list from
	// ClaudeSettingsFiles: ~/.claude/settings.local.json adds deny patterns
	// and hook checks, but it is not a source of autoMemoryDirectory.
	ClaudeSources *ClaudeSources
	// LargeFileLines is large_file_lines as written, 0 when unset; read it
	// through LargeFileThreshold, which applies the default. One value for
	// the two checks whose subject is a large whole-file read: the
	// large-read guard and the read-size hint.
	LargeFileLines int
}

// LargeFileThreshold is the file length, in lines, at which a whole-file
// read counts as large: large_file_lines when set, else
// DefaultLargeFileLines. Validation rejects a negative value, so anything
// below 1 here is the unset zero.
func (c Config) LargeFileThreshold() int {
	if c.LargeFileLines > 0 {
		return c.LargeFileLines
	}
	return DefaultLargeFileLines
}

// GitIdentity is one git-identity rule: the git user.email expected for
// commits in repos matching the rule. Rules are repo-scoped because the
// repo decides the identity — a work machine committing to a personal repo
// in the evening must still use the personal email. A rule that should
// exist only on some machines belongs in that machine class's rendered
// config, not behind a runtime gate (docs/adr/0010).
type GitIdentity struct {
	Repos []string `toml:"repos" yaml:"repos,omitempty"` // repo patterns (exact or trailing /*); empty = every repo
	Email string   `toml:"email" yaml:"email"`
	Mode  string   `toml:"mode"  yaml:"mode,omitempty"` // "hard" (default) blocks, "soft" warns via events
}

// Soft reports whether the rule warns instead of denying. Identity mismatches
// default to hard: a wrong email is painful to fix after push.
func (g GitIdentity) Soft() bool { return g.Mode == "soft" }

// CommitGuard is one work-hours commit rule: commits to matching repos are
// blocked (or warned about) inside the configured local-time window. A rule
// meant for one machine class lives in that class's rendered config
// (docs/adr/0010).
type CommitGuard struct {
	Repos       []string `toml:"repos"        yaml:"repos"`                  // repo patterns (exact or trailing /*)
	AlwaysAllow []string `toml:"always_allow" yaml:"always_allow,omitempty"` // repos exempt from the hours check
	BlockHours  string   `toml:"block_hours"  yaml:"block_hours"`            // "HH:MM-HH:MM" local time
	BlockDays   []string `toml:"block_days"   yaml:"block_days,omitempty"`   // mon..sun; empty = weekdays
	Mode        string   `toml:"mode"         yaml:"mode,omitempty"`         // "soft" (default) warns, "hard" blocks
	Override    string   `toml:"override"     yaml:"override,omitempty"`     // override name that disables the rule
}

// Hard reports whether the rule denies instead of warning. Hours guards
// default to soft: the point is a nudge toward evenings, not lost work.
func (g CommitGuard) Hard() bool { return g.Mode == "hard" }

// CustomGuard is one externally-implemented guard: a named command belt execs
// with the tool-call payload on stdin. Exit 0 allows, exit 1 denies with
// stdout as the reason, anything else (or a timeout) allows with a warn event
// so a broken external never blocks work.
type CustomGuard struct {
	Enabled *bool    `toml:"enabled" yaml:"enabled,omitempty"`
	Event   string   `toml:"event"   yaml:"event"`           // "bash" or "write"; required, validated at load
	Command []string `toml:"command" yaml:"command"`         // external tool + args
	Mode    string   `toml:"mode"    yaml:"mode,omitempty"`  // "hard" (default) blocks, "soft" warns via events
	Match   string   `toml:"match"   yaml:"match,omitempty"` // substring gate on the command (bash) or file path (write)
}

// Soft reports whether the guard warns instead of denying.
func (g CustomGuard) Soft() bool { return g.Mode == "soft" }

// CustomHint is one externally-implemented hint: a named command belt execs
// with the hook payload fields as JSON on stdin. Its trimmed stdout becomes
// the advice, prefixed belt[<name>]: like every built-in hint. A non-zero
// exit, a timeout, or empty stdout is silence plus a warn event, so a broken
// external never breaks a session. The entry carries its own enabled and
// exclude_repos keys because the entry is where the hint is defined; a
// hints.<name> toggle of the same name is honored too, for symmetry with the
// built-ins.
type CustomHint struct {
	Enabled *bool    `toml:"enabled"       yaml:"enabled,omitempty"`
	Event   string   `toml:"event"         yaml:"event"`   // one of CustomHintEvents; required, validated at load
	Command []string `toml:"command"       yaml:"command"` // external tool + args; required, validated at load
	// TimeoutMS replaces the default CustomHintTimeout budget for this hint.
	// Zero (unset) means the default.
	TimeoutMS int `toml:"timeout_ms"    yaml:"timeout_ms,omitempty"`
	// ExcludeRepos opts repos out of this hint, same canonical
	// host/owner/repo patterns as the built-in hints' exclude_repos.
	ExcludeRepos []string `toml:"exclude_repos" yaml:"exclude_repos,omitempty"`
	// AgentTypes limits a subagent-start hint to the subagent types it
	// names, matched against the payload's agent_type by MatchAgentType:
	// exactly, or by prefix for an entry ending in *. A spawn of any other
	// type skips the external: no process, no warn event. Unset means every
	// subagent. Validated at load: subagent-start only, never empty, and no
	// * before an entry's end.
	AgentTypes []string `toml:"agent_types"   yaml:"agent_types,omitempty"`
	// SkipEvent keeps this hint's advice off the events service, for
	// context injected on every start (an index, a brief) that says nothing
	// about the session. The warn event for a failed run still posts.
	SkipEvent bool `toml:"skip_event"    yaml:"skip_event,omitempty"`
	// agentTypesKey records that the YAML entry wrote the agent_types key,
	// even with no value (see UnmarshalYAML).
	agentTypesKey bool
}

// UnmarshalYAML decodes the entry as usual and also records whether the
// agent_types key was written at all. A key with no value decodes to the
// same nil list as an absent key, and nil means every subagent, so without
// the record an `agent_types:` left empty by mistake would silently brief
// every subagent instead of failing validation.
func (h *CustomHint) UnmarshalYAML(node *yaml.Node) error {
	type entry CustomHint // drops this method, so Decode does not recurse
	if err := node.Decode((*entry)(h)); err != nil {
		return err
	}
	h.agentTypesKey = mappingHasKey(node, "agent_types")
	return nil
}

// agentTypesSet reports whether the entry names agent_types at all, an
// empty value included. YAML records the key itself; the legacy TOML
// format has no null, so a non-nil list is the signal there.
func (h CustomHint) agentTypesSet() bool { return h.agentTypesKey || h.AgentTypes != nil }

func mappingHasKey(node *yaml.Node, key string) bool {
	if node.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return true
		}
	}
	return false
}

// Timeout is the budget one run of the external gets: timeout_ms when set,
// else the shared default.
func (h CustomHint) Timeout() time.Duration {
	if h.TimeoutMS > 0 {
		return time.Duration(h.TimeoutMS) * time.Millisecond
	}
	return CustomHintTimeout
}

// Toggle enables or disables a single guard or hint by id, with optional
// path exclusions, extra deny patterns beyond the shared sources, and a
// repository allowlist that lets a guard exempt specific repos (canonical
// host/owner/repo, e.g. github.com/mad01/dotfiles). An exclude_paths entry
// starting with ~ or / is expanded and matched as a path prefix; any other
// entry matches as a substring of the target path.
//
// The list fields are omitempty so `belt config` can print a resolved toggle
// without three empty lists under every guard.
type Toggle struct {
	Enabled *bool `toml:"enabled"        yaml:"enabled"`
	// Mode downgrades a guard's denials to warn events when set to "soft";
	// "hard" (the default) blocks. Read by the guards in SoftModeGuards
	// only, and setting it on any other id is a config error rather than a
	// key that quietly does nothing. The guards in HintModeGuards read
	// "hint" (the default) or "deny" here instead.
	Mode          string   `toml:"mode"           yaml:"mode,omitempty"`
	ExcludePaths  []string `toml:"exclude_paths"  yaml:"exclude_paths,omitempty"`
	ExtraPatterns []string `toml:"extra_patterns" yaml:"extra_patterns,omitempty"`
	AllowRepos    []string `toml:"allow_repos"    yaml:"allow_repos,omitempty"`
	// ExcludeRepos opts repos out of a hint (same canonical host/owner/repo
	// patterns as AllowRepos). The two fields are kind-scoped: guards exempt
	// repos with allow_repos, hints opt them out with exclude_repos, and
	// validate() rejects each on the wrong kind (docs/adr/0013).
	ExcludeRepos []string `toml:"exclude_repos"  yaml:"exclude_repos,omitempty"`
	// ExcludeTools names tool calls a hint ignores, by exact tool name. Only
	// humanizer-check reads it: a consuming repo lists the publishing tools
	// another check already covers, so the once-per-session nudge is kept
	// for text nothing else scanned.
	ExcludeTools []string `toml:"exclude_tools"  yaml:"exclude_tools,omitempty"`
	// WorktreeRoot is the directory the main-checkout guard names in the
	// `git worktree add` command it hands over; only that guard reads it.
	// Machines keep worktrees in different places, so it is config, and
	// DefaultWorktreeRoot applies when it is unset.
	WorktreeRoot string `toml:"worktree_root"  yaml:"worktree_root,omitempty"`
	// WorktreeCommands replaces that `git worktree add` command for the main
	// checkouts under a path, where another tool makes the worktrees; only
	// the main-checkout guard reads it. Validated at load (worktreeCommandErrors).
	WorktreeCommands []WorktreeCommand `toml:"worktree_commands" yaml:"worktree_commands,omitempty"`
	// RangedReadShare and SmallRangeLines shape the large-read guard's rule
	// for ranged Reads; only that guard reads them. 0 means unset: read
	// them through RangedShare and SmallRange, which apply the defaults.
	RangedReadShare float64 `toml:"ranged_read_share" yaml:"ranged_read_share,omitempty"`
	SmallRangeLines int     `toml:"small_range_lines" yaml:"small_range_lines,omitempty"`
}

// RangedShare is ranged_read_share as written, or DefaultRangedReadShare
// when it is unset. Validation keeps a set value in (0, 1].
func (t Toggle) RangedShare() float64 {
	if t.RangedReadShare > 0 {
		return t.RangedReadShare
	}
	return DefaultRangedReadShare
}

// SmallRange is small_range_lines as written, or DefaultSmallRangeLines
// when it is unset. Validation rejects a negative value.
func (t Toggle) SmallRange() int {
	if t.SmallRangeLines > 0 {
		return t.SmallRangeLines
	}
	return DefaultSmallRangeLines
}

// WorktreeCommand is one guards.main-checkout.worktree_commands entry: the
// command the main-checkout guard hands over, in place of `git worktree
// add`, for a main checkout at or under Path. Command is a template over
// the placeholders in worktreePlaceholders; the tool it names picks the new
// worktree's folder itself, so the guard cannot name it.
type WorktreeCommand struct {
	Path    string `toml:"path"    yaml:"path"`
	Command string `toml:"command" yaml:"command"`
}

// worktreePlaceholder is one placeholder a worktree_commands command may
// hold, with what it renders to for the main checkout at checkout.
type worktreePlaceholder struct {
	name  string
	value func(checkout string) string
}

// worktreePlaceholders are every placeholder a command may hold: the
// checkout's directory name and absolute path, and {slug} and {branch},
// which stay for the agent to fill in, as they do in the git command.
var worktreePlaceholders = []worktreePlaceholder{
	{"{repo}", filepath.Base},
	{"{checkout}", func(checkout string) string { return checkout }},
	{"{slug}", func(string) string { return "<slug>" }},
	{"{branch}", func(string) string { return "<branch>" }},
}

// placeholderPattern finds the brace groups in a command shaped like a
// placeholder, so a misspelt one is caught at load, not printed. Other
// braces are plain command text: a shell list ({a,b}), an awk program
// ({print $1}), and a variable (${HOME}, matched with its $ so
// unknownPlaceholders can skip it).
var placeholderPattern = regexp.MustCompile(`\$?\{[a-z_]+\}`)

// Dir is the entry's path with a leading ~ expanded and any trailing slash
// dropped.
func (w WorktreeCommand) Dir() string { return filepath.Clean(ExpandHome(w.Path)) }

// Render fills the command's placeholders for the main checkout at the
// absolute path checkout.
func (w WorktreeCommand) Render(checkout string) string {
	pairs := make([]string, 0, 2*len(worktreePlaceholders))
	for _, p := range worktreePlaceholders {
		pairs = append(pairs, p.name, p.value(checkout))
	}
	return strings.NewReplacer(pairs...).Replace(w.Command)
}

// Soft reports whether the toggle downgrades denials to warn events instead
// of blocking.
func (t Toggle) Soft() bool { return t.Mode == "soft" }

// Denies reports whether a guard in HintModeGuards refuses the call. Any
// other value, the unset default included, is hint.
func (t Toggle) Denies() bool { return t.Mode == ModeDeny }

// WorktreeRootOrDefault is worktree_root as written, or DefaultWorktreeRoot
// when it is unset, with any trailing slash dropped.
func (t Toggle) WorktreeRootOrDefault() string {
	root := strings.TrimRight(t.WorktreeRoot, "/")
	if root == "" {
		return DefaultWorktreeRoot
	}
	return root
}

// ExcludesPath reports whether the toggle's exclude_paths cover the given
// file path: prefix match for absolute and ~-prefixed entries, substring
// match otherwise.
func (t Toggle) ExcludesPath(path string) bool {
	for _, excl := range t.ExcludePaths {
		if excl == "" {
			continue
		}
		if strings.HasPrefix(excl, "~") || strings.HasPrefix(excl, "/") {
			dir := strings.TrimSuffix(ExpandHome(excl), "/")
			if path == dir || strings.HasPrefix(path, dir+"/") {
				return true
			}
			continue
		}
		if strings.Contains(path, excl) {
			return true
		}
	}
	return false
}

// InternalNames is the name-derivation config for the write-internal-names
// guard: where to discover internal repos, extra always-blocked words, safe
// references to drop, and sanctioned compound phrases that may carry a
// blocked name. It stays shape-compatible with the guard: section of the
// suspenders config, and neither tool reads the other's file
// (docs/adr/0010). What they can share is a names file each lists under its
// own include key (docs/adr/0016).
type InternalNames struct {
	// Include lists shared names files (kit/internalnames) whose
	// blocked_words, allowlist, and allow_phrases are appended to the lists
	// below at load. A listed file that is missing or fails to parse is a
	// config error with the same consequence as a broken config.yaml: every
	// belt hook denies until it is fixed or the entry is removed.
	Include       []string `toml:"include"        yaml:"include,omitempty"`
	WorkspaceDirs []string `toml:"workspace_dirs" yaml:"workspace_dirs"`
	BlockedWords  []string `toml:"blocked_words"  yaml:"blocked_words"`
	Allowlist     []string `toml:"allowlist"      yaml:"allowlist"`
	// AllowPhrases are exact phrases neutralized in content before name
	// matching, so a sanctioned compound that contains a blocked name (a
	// private companion repo's own name, say) passes while the bare name
	// anywhere else still denies. Unlike Allowlist, nothing leaves the
	// blocked set.
	AllowPhrases []string `toml:"allow_phrases"  yaml:"allow_phrases"`
}

// withIncludes returns the section with every loaded include's lists
// appended after its own, in listing order. Derivation lowercases and
// dedupes later, so order only affects what doctor prints.
func (n InternalNames) withIncludes(incs []Include) InternalNames {
	for _, inc := range incs {
		n.BlockedWords = slices.Concat(n.BlockedWords, inc.Names.BlockedWords)
		n.Allowlist = slices.Concat(n.Allowlist, inc.Names.Allowlist)
		n.AllowPhrases = slices.Concat(n.AllowPhrases, inc.Names.AllowPhrases)
	}
	return n
}

// Include is one shared names file named by internal_names.include, as read
// at load time. Every listed entry produces one, loaded or not, so doctor
// and config can report each file's state.
type Include struct {
	Path  string        // the entry as written, with a leading ~ expanded
	Names InternalNames // the three lists the file carried; zero when Err is set
	Err   error         // nil when the file loaded; the open or parse failure otherwise
}

// Missing reports whether the include failed because the file does not
// exist, as opposed to existing and failing to parse. Both fail the load;
// the fix differs.
func (i Include) Missing() bool { return errors.Is(i.Err, fs.ErrNotExist) }

// ReadIncludes reads every names file listed under internal_names.include.
// The returned error joins every failure, each naming its file, so LoadFrom
// fails closed on all of them at once and a deny reason names the file to
// fix. Entries that loaded are returned alongside the failed ones.
func ReadIncludes(paths []string) ([]Include, error) {
	var (
		incs []Include
		errs []error
	)
	for _, raw := range paths {
		inc := Include{Path: ExpandHome(raw)}
		f, err := internalnames.Read(inc.Path)
		if err != nil {
			inc.Err = fmt.Errorf("config: include %s: %w", inc.Path, err)
			errs = append(errs, inc.Err)
		} else {
			inc.Names = InternalNames{
				BlockedWords: f.BlockedWords,
				Allowlist:    f.Allowlist,
				AllowPhrases: f.AllowPhrases,
			}
		}
		incs = append(incs, inc)
	}
	return incs, errors.Join(errs...)
}

// ClaudeSettings gates belt's read of the Claude Code settings files, the
// only non-belt config surface belt reads (docs/adr/0010). belt's hooks
// read the permissions.deny Bash entries, which the script-deny-list guard
// enforces inside scripts so the guard and the permission system share one
// deny list. belt doctor also reads the PostToolUse hook entries, to check
// the matcher of the one that runs belt hint read. The agent-memory hint
// reads the auto memory keys from the sources Claude Code reads them from
// (ClaudeSources), to leave out a store Claude Code loads itself.
type ClaudeSettings struct {
	Enabled *bool `toml:"enabled" yaml:"enabled"`
}

// ReadEnabled reports whether belt may read the Claude settings files.
// Defaults to true so script-deny-list keeps enforcing the deny list on
// machines that never wrote the key; enabled: false stops belt opening the
// Claude settings at all, leaving the guard with extra_patterns only.
func (c ClaudeSettings) ReadEnabled() bool { return c.Enabled == nil || *c.Enabled }

// GuardEnabled reports whether a guard is enabled; guards default to on so a
// missing or partial config file fails closed, not silent. A custom guard's
// own enabled field wins over a guards: toggle of the same name — the
// custom_guards entry is where the guard is defined, so it is where it is
// switched off.
func (c Config) GuardEnabled(id string) bool {
	if cg, ok := c.CustomGuards[id]; ok && cg.Enabled != nil {
		return *cg.Enabled
	}
	return enabled(c.Guards, id)
}

// HintEnabled reports whether a hint is enabled. Hints default to on for the
// same reason guards do, though the stakes differ: a disabled guard silently
// stops denying, while a disabled hint only stops advising. A custom hint's
// own enabled field wins over a hints: toggle of the same name, as a custom
// guard's does.
func (c Config) HintEnabled(id string) bool {
	if ch, ok := c.CustomHints[id]; ok && ch.Enabled != nil {
		return *ch.Enabled
	}
	return enabled(c.Hints, id)
}

func enabled(toggles map[string]Toggle, id string) bool {
	t, ok := toggles[id]
	if !ok || t.Enabled == nil {
		return true
	}
	return *t.Enabled
}

// RepoAllowed reports whether a guard's allow_repos list covers the
// canonical repo. Patterns match the same way as git_identity[].repos and
// commit_guards[].repos — exactly, or by trailing "/*" org wildcard — so one
// spelling of a repo pattern works everywhere in the file. An empty repo
// never matches.
func (c Config) RepoAllowed(guardID, repo string) bool {
	return RepoMatches(c.Guards[guardID].AllowRepos, repo)
}

// HintRepoExcluded reports whether the canonical repo is opted out of a
// hint by that hint's own exclude_repos list. Same patterns as RepoAllowed;
// an empty repo is never excluded. direct_main_repos is not consulted here:
// only commit-policy reads it, via DirectMain (docs/adr/0013). A custom
// hint reads the list on its own entry as well as the hints: toggle of the
// same name; both opt out, so their union is the opted-out set.
func (c Config) HintRepoExcluded(hintID, repo string) bool {
	patterns := slices.Concat(c.CustomHints[hintID].ExcludeRepos, c.Hints[hintID].ExcludeRepos)
	return RepoMatches(patterns, repo)
}

// DirectMain reports whether the canonical repo is on the top-level
// direct_main_repos list. Read by git-push-main and the commit-policy hint
// only (see the Config field comment and docs/adr/0013).
func (c Config) DirectMain(repo string) bool {
	return RepoMatches(c.DirectMainRepos, repo)
}

// HasPublicRepos reports whether the config carries a public_repos list,
// even an empty one. Without it the internal-name guards run the legacy
// host rule (see PublicBound); with it, only listed repos are guarded.
func (c Config) HasPublicRepos() bool { return c.PublicRepos != nil }

// PublicBound reports whether internal names must stay out of the canonical
// repo. With a public_repos list the repo must match it; without one, every
// github.com repo counts, the rule the guards started with. An unresolved
// repo ("") is never public-bound: the caller decides what an unknown
// target means for its action.
func (c Config) PublicBound(repo string) bool {
	if repo == "" {
		return false
	}
	if c.HasPublicRepos() {
		return RepoMatches(c.PublicRepos, repo)
	}
	return strings.HasPrefix(repo, "github.com/")
}

// RepoMatches reports whether the canonical host/owner/repo matches any of
// the patterns: an exact match, or a prefix match for a pattern ending in
// "/*" (github.com/mad01/* covers the whole org). An empty repo never
// matches — an unresolved remote must not trip a repo-scoped rule.
func RepoMatches(patterns []string, repo string) bool {
	if repo == "" {
		return false
	}
	for _, p := range patterns {
		if prefix, ok := strings.CutSuffix(p, "/*"); ok {
			if strings.HasPrefix(repo, prefix+"/") {
				return true
			}
			continue
		}
		if p == repo {
			return true
		}
	}
	return false
}

// OverridesDir is where guard overrides live: one file per override name,
// managed by `belt override set|extend|clear`. The file's content is the
// RFC 3339 expiry the override runs until; an empty file is a legacy
// untimed override, active until cleared.
//
// Overrides always sit in belt's config directory, even when --config or
// BELT_CONFIG points the config file somewhere else: an override is machine
// state a person sets from the CLI, not part of the rendered config, and
// following a relocated file would hide the overrides already set.
func OverridesDir() string {
	dir, err := confdir.Dir(Component)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "overrides")
}

// Override is one override file's parsed state.
type Override struct {
	Name string
	// Expiry is when the override stops applying. Zero for a legacy untimed
	// file and for a malformed one.
	Expiry time.Time
	// Legacy marks an empty pre-timed-overrides file: active until cleared.
	Legacy bool
	// Malformed marks a file whose content did not parse as RFC 3339. A
	// malformed override is inactive — the guard stays armed.
	Malformed bool
}

// Active reports whether the override applies at t.
func (o Override) Active(t time.Time) bool {
	if o.Malformed {
		return false
	}
	if o.Legacy {
		return true
	}
	return t.Before(o.Expiry)
}

// Remaining is how long the override still applies at t: zero when it is
// legacy (no expiry to count down), malformed, or already expired.
func (o Override) Remaining(t time.Time) time.Duration {
	if o.Legacy || o.Malformed || !t.Before(o.Expiry) {
		return 0
	}
	return o.Expiry.Sub(t)
}

// ReadOverride parses the named override file; ok is false when no such
// override is set.
func ReadOverride(name string) (Override, bool) {
	dir := OverridesDir()
	if dir == "" || name == "" {
		return Override{}, false
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return Override{}, false
	}
	return parseOverride(name, data), true
}

func parseOverride(name string, data []byte) Override {
	text := strings.TrimSpace(string(data))
	if text == "" {
		return Override{Name: name, Legacy: true}
	}
	expiry, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return Override{Name: name, Malformed: true}
	}
	return Override{Name: name, Expiry: expiry}
}

// OverrideActive reports whether the named override applies right now: its
// file exists and is unexpired (or legacy untimed). A missing overrides dir
// means no override is active.
func OverrideActive(name string) bool {
	o, ok := ReadOverride(name)
	return ok && o.Active(time.Now())
}

// Overrides lists every override file, parsed and sorted by name, for the
// doctor report and `belt override`. Expired and malformed entries are
// included so the listing can say why a switch is not working.
func Overrides() []Override {
	entries, err := os.ReadDir(OverridesDir())
	if err != nil {
		return nil
	}
	var out []Override
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			// Dotfiles are never overrides: `belt override set` refuses a
			// leading dot, so anything with one belongs to something else
			// (.DS_Store) and would otherwise list as a malformed override.
			continue
		}
		if o, ok := ReadOverride(e.Name()); ok {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b Override) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Paths lists the locations of every config surface belt reads. `belt doctor`
// uses it to report where each surface was (or wasn't) found.
type Paths struct {
	BeltYAML       string   // ~/.config/belt/config.yaml
	BeltTOML       string   // legacy fallback, read only when the YAML file is absent
	ClaudeSettings []string // ~/.claude/settings.json + settings.local.json (claude_settings gate)
	// ClaudeUser and ClaudeManagedDir are the auto memory sources that do not
	// depend on the session directory, behind the same gate.
	ClaudeUser       string // ~/.claude/settings.json
	ClaudeManagedDir string // ClaudeManagedDir
}

// DefaultPaths returns the standard location of every config surface,
// honoring XDG_CONFIG_HOME for belt's own files. The Claude settings stay
// under ~/.claude: they belong to Claude Code, which looks for them there.
func DefaultPaths() (Paths, error) {
	dir, err := confdir.Dir(Component)
	if err != nil {
		return Paths{}, fmt.Errorf("config: resolve config dir: %w", err)
	}
	home, err := confdir.Expand("~")
	if err != nil {
		return Paths{}, fmt.Errorf("config: resolve home dir: %w", err)
	}
	return Paths{
		BeltYAML: filepath.Join(dir, "config.yaml"),
		BeltTOML: filepath.Join(dir, "config.toml"),
		ClaudeSettings: []string{
			filepath.Join(home, ".claude", "settings.json"),
			filepath.Join(home, ".claude", "settings.local.json"),
		},
		ClaudeUser:       filepath.Join(home, ".claude", "settings.json"),
		ClaudeManagedDir: ClaudeManagedDir,
	}, nil
}

// PathsFor returns the config surfaces with belt's own config file
// relocated: the flag value when given, else $BELT_CONFIG, else the default
// path. A relocated file is read as YAML with no legacy TOML fallback — the
// fallback exists for installs that still have the old file at the default
// location, not for a path someone chose today.
func PathsFor(flagValue string) (Paths, error) {
	p, err := DefaultPaths()
	if err != nil {
		return Paths{}, err
	}
	override := flagValue
	if override == "" {
		override = os.Getenv(EnvConfig)
	}
	if override == "" {
		return p, nil
	}
	expanded, err := confdir.Expand(override)
	if err != nil {
		return Paths{}, fmt.Errorf("config: %w", err)
	}
	p.BeltYAML, p.BeltTOML = expanded, ""
	return p, nil
}

// Load reads all config surfaces from their default locations.
func Load() (Config, error) {
	p, err := DefaultPaths()
	if err != nil {
		return Config{}, err
	}
	return LoadFrom(p)
}

// LoadFrom reads all config surfaces from the given locations. A missing
// belt config yields the defaults with a nil error; a present one that fails
// to parse or validate yields an error, and callers that keep going anyway
// (doctor, config) get the same defaults alongside it. A names file listed
// under internal_names.include that is missing or broken is the same kind
// of error, with whatever did load alongside it. The belt config owns every
// setting; the only non-belt surface read is the Claude settings deny
// lists, when the claude_settings gate allows it (docs/adr/0010).
func LoadFrom(p Paths) (Config, error) {
	f, src := ReadFile(p)
	cfg := Config{
		Guards:          f.Guards,
		Hints:           f.Hints,
		DirectMainRepos: f.DirectMainRepos,
		PublicRepos:     f.PublicRepos,
		Names:           f.InternalNames,
		ClaudeSettings:  f.ClaudeSettings,
		GitIdentity:     f.GitIdentity,
		CommitGuards:    f.CommitGuards,
		CustomGuards:    f.CustomGuards,
		CustomHints:     f.CustomHints,
		Ledger:          f.Ledger,
		Watch:           f.Watch,
		Allows:          f.Allows,
		LargeFileLines:  f.LargeFileLines,
	}
	if cfg.ClaudeSettings.ReadEnabled() {
		cfg.ClaudeDeny = LoadClaudeDenyPatterns(p.ClaudeSettings...)
		cfg.ClaudeSettingsFiles = p.ClaudeSettings
		cfg.ClaudeSources = &ClaudeSources{User: p.ClaudeUser, ManagedDir: p.ClaudeManagedDir}
	}
	if src.Broken() {
		return cfg, src.Err
	}
	incs, incErr := ReadIncludes(f.InternalNames.Include)
	cfg.Names = cfg.Names.withIncludes(incs)
	if incErr != nil {
		return cfg, incErr
	}
	return cfg, nil
}

// LoadClaudeDenyPatterns extracts Bash command prefixes from the
// permissions.deny lists of the given Claude settings files. An entry like
// `Bash(kubectl delete:*)` yields `kubectl delete`; non-Bash entries are
// ignored. Missing or malformed files contribute nothing.
func LoadClaudeDenyPatterns(paths ...string) []string {
	seen := map[string]bool{}
	var patterns []string
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var cfg struct {
			Permissions struct {
				Deny []string `json:"deny"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			continue
		}
		for _, entry := range cfg.Permissions.Deny {
			inner, ok := strings.CutPrefix(entry, "Bash(")
			if !ok {
				continue
			}
			inner, ok = strings.CutSuffix(inner, ")")
			if !ok {
				continue
			}
			inner = strings.TrimSuffix(inner, ":*")
			inner = strings.TrimSpace(inner)
			if inner == "" || inner == "*" || seen[inner] {
				continue
			}
			seen[inner] = true
			patterns = append(patterns, inner)
		}
	}
	return patterns
}

// ClaudeHook is one hook command a Claude settings file registers, with
// the file it came from and the matcher of the entry it sits in.
type ClaudeHook struct {
	File    string
	Matcher string
	Command string
}

// LoadClaudeHooks lists the commands the given Claude settings files
// register on one hook event (PostToolUse, say), in file order. Each event
// is decoded on its own, so a malformed entry under another event costs
// nothing here. Missing or malformed files contribute nothing, as for the
// deny patterns. belt doctor is the only reader.
func LoadClaudeHooks(event string, paths ...string) []ClaudeHook {
	var hooks []ClaudeHook
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var settings struct {
			Hooks map[string]json.RawMessage `json:"hooks"`
		}
		if json.Unmarshal(raw, &settings) != nil {
			continue
		}
		var entries []struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		}
		if json.Unmarshal(settings.Hooks[event], &entries) != nil {
			continue
		}
		for _, e := range entries {
			for _, h := range e.Hooks {
				hooks = append(
					hooks,
					ClaudeHook{File: path, Matcher: e.Matcher, Command: h.Command},
				)
			}
		}
	}
	return hooks
}

// File is the parsed shape of the belt config file in either format. An
// absent internal_names section means an empty name set — belt reads no
// other tool's config to fill it (docs/adr/0010).
type File struct {
	Guards          map[string]Toggle      `toml:"guards"            yaml:"guards"`
	Hints           map[string]Toggle      `toml:"hints"             yaml:"hints"`
	DirectMainRepos []string               `toml:"direct_main_repos" yaml:"direct_main_repos"`
	PublicRepos     []string               `toml:"public_repos"      yaml:"public_repos"`
	InternalNames   InternalNames          `toml:"internal_names"    yaml:"internal_names"`
	ClaudeSettings  ClaudeSettings         `toml:"claude_settings"   yaml:"claude_settings"`
	GitIdentity     []GitIdentity          `toml:"git_identity"      yaml:"git_identity"`
	CommitGuards    []CommitGuard          `toml:"commit_guards"     yaml:"commit_guards"`
	CustomGuards    map[string]CustomGuard `toml:"custom_guards"     yaml:"custom_guards"`
	CustomHints     map[string]CustomHint  `toml:"custom_hints"      yaml:"custom_hints"`
	Ledger          Ledger                 `toml:"ledger"            yaml:"ledger"`
	Watch           Watch                  `toml:"watch"             yaml:"watch"`
	Allows          map[string]Allow       `toml:"allows"            yaml:"allows"`
	LargeFileLines  int                    `toml:"large_file_lines"  yaml:"large_file_lines"`
}

// Source reports which belt config file was read and what happened.
type Source struct {
	// Path is the file belt read, or the one it looked for when none exists.
	Path string
	// Legacy marks the deprecated TOML file as the one that loaded.
	Legacy bool
	// Err is nil when the file loaded and validated, an os.IsNotExist error
	// when no config file exists at all (the defaults case), and a parse or
	// validation failure otherwise.
	Err error
}

// Broken reports whether the config file exists but cannot be used. It is
// the state every guard entrypoint has to fail closed on (docs/adr/0010).
func (s Source) Broken() bool { return s.Err != nil && !os.IsNotExist(s.Err) }

// ReadFile reads the belt config file, preferring the YAML config and
// falling back to the legacy TOML file only when the YAML file does not
// exist. A present-but-broken file of either format is reported as an error
// rather than silently read from the other one: fail closed, not stale.
func ReadFile(p Paths) (File, Source) {
	f, err := LoadFileYAML(p.BeltYAML)
	switch {
	case err == nil:
		return validated(f, Source{Path: p.BeltYAML})
	case !os.IsNotExist(err):
		return File{}, Source{Path: p.BeltYAML, Err: err}
	case p.BeltTOML == "":
		return File{}, Source{Path: p.BeltYAML, Err: os.ErrNotExist}
	}
	f, err = LoadFileTOML(p.BeltTOML)
	switch {
	case err == nil:
		return validated(f, Source{Path: p.BeltTOML, Legacy: true})
	case os.IsNotExist(err):
		// Neither file exists: report the YAML path, the one to create.
		return File{}, Source{Path: p.BeltYAML, Err: os.ErrNotExist}
	default:
		return File{}, Source{Path: p.BeltTOML, Legacy: true, Err: err}
	}
}

// validated runs the file's own checks and drops the parsed values when they
// fail, so no caller can accidentally use a half-understood config.
func validated(f File, src Source) (File, Source) {
	if err := f.validate(); err != nil {
		return File{}, Source{
			Path:   src.Path,
			Legacy: src.Legacy,
			Err:    fmt.Errorf("config: %s: %w", src.Path, err),
		}
	}
	return f, src
}

// validate checks the values belt cannot interpret at use time. Every rule
// here covers a key that parses as valid YAML and then does nothing: a
// custom guard registered on a misspelled event never fires, and a mode:
// soft on a guard that ignores modes keeps blocking. Both look like a
// working config from the outside, which is exactly what a guard tool must
// not ship.
func (f File) validate() error {
	errs := customGuardErrors(f.CustomGuards)
	errs = append(errs, customHintErrors(f.CustomHints)...)
	// The ledger and watch sections are deliberately absent here: their
	// values are resolved and warned about, never rejected (lifecycle.go,
	// docs/adr/0024).
	errs = append(errs, toggleModeErrors("guards", f.Guards)...)
	errs = append(errs, toggleModeErrors("hints", f.Hints)...)
	errs = append(errs, toggleFieldErrors("guards", f.Guards, GuardFields)...)
	errs = append(errs, toggleFieldErrors("hints", f.Hints, HintFields)...)
	errs = append(errs, worktreeCommandErrors(f.Guards["main-checkout"].WorktreeCommands)...)
	errs = append(errs, rangedReadErrors(f.Guards["large-read"])...)
	for i, r := range f.GitIdentity {
		if err := validMode(r.Mode); err != nil {
			errs = append(errs, fmt.Errorf("git_identity[%d].%w", i, err))
		}
	}
	for i, r := range f.CommitGuards {
		if err := validMode(r.Mode); err != nil {
			errs = append(errs, fmt.Errorf("commit_guards[%d].%w", i, err))
		}
	}
	for i, path := range f.InternalNames.Include {
		if strings.TrimSpace(path) == "" {
			errs = append(errs, fmt.Errorf("internal_names.include[%d] is empty", i))
		}
	}
	if f.LargeFileLines < 0 {
		errs = append(errs, fmt.Errorf(
			"large_file_lines is %d (must be 0 for the default, or positive)", f.LargeFileLines,
		))
	}
	return errors.Join(errs...)
}

// customGuardErrors rejects the custom_guards entries that would load and
// then check nothing: an event no guard runs on, a mode belt cannot read,
// and a missing command. A guard with no command would let every call
// through unchecked while the config looks armed.
func customGuardErrors(guards map[string]CustomGuard) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(guards)) {
		cg := guards[name]
		if cg.Event != EventBash && cg.Event != EventWrite {
			errs = append(errs, fmt.Errorf(
				"custom_guards.%s.event is %q (must be %q or %q)",
				name,
				cg.Event,
				EventBash,
				EventWrite,
			))
		}
		if emptyCommand(cg.Command) {
			errs = append(errs, fmt.Errorf("custom_guards.%s.command is empty", name))
		}
		if err := validMode(cg.Mode); err != nil {
			errs = append(errs, fmt.Errorf("custom_guards.%s.%w", name, err))
		}
	}
	return errs
}

// rangedReadErrors rejects the large-read values the guard cannot use: a
// negative share, which would refuse every ranged read, a share above 1,
// which no read can pass (1 itself turns the rule off), and a negative
// region size. 0 is the unset default for both.
func rangedReadErrors(t Toggle) []error {
	var errs []error
	if share := t.RangedReadShare; share < 0 || share > 1 {
		errs = append(errs, fmt.Errorf(
			"guards.large-read.ranged_read_share is %g (must be 0 for the default, or above 0 and at most 1)",
			share,
		))
	}
	if t.SmallRangeLines < 0 {
		errs = append(errs, fmt.Errorf(
			"guards.large-read.small_range_lines is %d (must be 0 for the default, or positive)",
			t.SmallRangeLines,
		))
	}
	return errs
}

// worktreeCommandErrors rejects the guards.main-checkout.worktree_commands
// entries the guard cannot use: an empty path or command, a path that is
// not absolute or under the home directory (it starts with neither ~/ nor
// /; ExpandHome leaves ~name as written), a path a second entry lists
// again, and a brace group that names no placeholder, which would reach the
// agent as written.
func worktreeCommandErrors(cmds []WorktreeCommand) []error {
	const key = "guards.main-checkout.worktree_commands"
	var errs []error
	seen := map[string]bool{}
	for i, w := range cmds {
		switch {
		case strings.TrimSpace(w.Path) == "":
			errs = append(errs, fmt.Errorf("%s[%d].path is empty", key, i))
		case w.Path != "~" && !strings.HasPrefix(w.Path, "~/") && !strings.HasPrefix(w.Path, "/"):
			errs = append(errs, fmt.Errorf(
				"%s[%d].path is %q (must be ~, or start with ~/ or /)", key, i, w.Path,
			))
		case seen[w.Dir()]:
			errs = append(errs, fmt.Errorf("%s[%d].path %q is listed twice", key, i, w.Path))
		}
		seen[w.Dir()] = true
		if strings.TrimSpace(w.Command) == "" {
			errs = append(errs, fmt.Errorf("%s[%d].command is empty", key, i))
		}
		for _, p := range unknownPlaceholders(w.Command) {
			errs = append(errs, fmt.Errorf(
				"%s[%d].command: unknown placeholder %s (known: %s)",
				key, i, p, knownPlaceholders(),
			))
		}
	}
	return errs
}

// unknownPlaceholders returns the brace groups in command that
// worktreePlaceholders does not name, in the order they appear.
func unknownPlaceholders(command string) []string {
	var unknown []string
	for _, group := range placeholderPattern.FindAllString(command, -1) {
		if strings.HasPrefix(group, "$") {
			continue
		}
		known := slices.ContainsFunc(worktreePlaceholders, func(p worktreePlaceholder) bool {
			return p.name == group
		})
		if !known {
			unknown = append(unknown, group)
		}
	}
	return unknown
}

// knownPlaceholders lists the placeholder names for an error message.
func knownPlaceholders() string {
	names := make([]string, 0, len(worktreePlaceholders))
	for _, p := range worktreePlaceholders {
		names = append(names, p.name)
	}
	return strings.Join(names, ", ")
}

// emptyCommand reports whether an external command list names no program.
func emptyCommand(command []string) bool {
	return len(command) == 0 || strings.TrimSpace(command[0]) == ""
}

// customHintErrors rejects the custom_hints entries that would load and then
// advise nothing: an event the binary never runs custom hints on, a missing
// command, a negative budget, an agent_types gate that cannot match, and a
// name that shadows a built-in hint. The
// shadow check reads HintFields, the one table that lists every built-in
// hint id; a shadowing entry would register a second hint under an id the
// toggles and doctor already attribute to the built-in.
func customHintErrors(hints map[string]CustomHint) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(hints)) {
		ch := hints[name]
		if _, builtin := HintFields[name]; builtin {
			errs = append(errs, fmt.Errorf(
				"custom_hints.%s shadows the built-in hint of that name (pick another name)", name,
			))
		}
		if !slices.Contains(CustomHintEvents, ch.Event) {
			errs = append(errs, fmt.Errorf(
				"custom_hints.%s.event is %q (supported: %s)",
				name,
				ch.Event,
				strings.Join(CustomHintEvents, ", "),
			))
		}
		if emptyCommand(ch.Command) {
			errs = append(errs, fmt.Errorf("custom_hints.%s.command is empty", name))
		}
		if ch.TimeoutMS < 0 {
			errs = append(errs, fmt.Errorf(
				"custom_hints.%s.timeout_ms is %d (must be 0 for the default, or positive)",
				name,
				ch.TimeoutMS,
			))
		}
		errs = append(errs, agentTypesErrors(name, ch)...)
	}
	return errs
}

// agentTypesErrors rejects an agent_types gate that cannot do what it says:
// one on an event with no subagent to match (only subagent-start carries an
// agent type), one that names no type, an empty list or a blank entry, and
// an entry with a * before its end, which would match only its literal self.
func agentTypesErrors(name string, ch CustomHint) []error {
	if !ch.agentTypesSet() {
		return nil
	}
	var errs []error
	if ch.Event != HintEventSubagentStart {
		errs = append(errs, fmt.Errorf(
			"custom_hints.%s.agent_types only applies to event %q (event is %q)",
			name,
			HintEventSubagentStart,
			ch.Event,
		))
	}
	if len(ch.AgentTypes) == 0 {
		errs = append(errs, fmt.Errorf(
			"custom_hints.%s.agent_types is empty "+
				"(list the agent types to brief, or remove the key to brief every subagent)",
			name,
		))
	}
	for i, agentType := range ch.AgentTypes {
		if strings.TrimSpace(agentType) == "" {
			errs = append(errs, fmt.Errorf("custom_hints.%s.agent_types[%d] is blank", name, i))
		} else if problem := agentTypePatternProblem(agentType); problem != "" {
			errs = append(errs, fmt.Errorf(
				"custom_hints.%s.agent_types[%d] %q %s", name, i, agentType, problem,
			))
		}
	}
	return errs
}

// GuardFields and HintFields declare which optional Toggle keys each
// built-in id reads (`enabled` is universal, `mode` is owned by
// SoftModeGuards and HintModeGuards). validate() rejects a set key missing
// from the id's row —
// the key would parse and then do nothing. Ids absent from the tables stay
// lax on purpose: custom guard and hint names are user-defined, and a
// rendered config may target a newer belt than this binary (config and
// binary ship from different repos), so rejecting keys this binary does not
// know would turn ordinary rollout skew into a machine-wide deny. HintFields
// doubles as the list of built-in hint ids a custom hint may not shadow; a
// hint package test pins it to hint.All.
var (
	GuardFields = map[string][]string{
		"git-push-main":          {"allow_repos"},
		"git-identity":           {},
		"commit-guard":           {},
		"direct-deny-list":       {},
		"script-deny-list":       {"extra_patterns", "exclude_paths"},
		"write-internal-names":   {"allow_repos", "exclude_paths"},
		"large-read":             {"ranged_read_share", "small_range_lines"},
		"publish-internal-names": {"allow_repos"},
		"git-discard":            {"allow_repos"},
		"rm-temp":                {},
		"file-discard":           {},
		"main-checkout": {
			"allow_repos", "exclude_paths", "worktree_root", "worktree_commands",
		},
	}
	HintFields = map[string][]string{
		"agent-memory":    {},
		"commit-policy":   {"exclude_repos"},
		"moondb-inflight": {"exclude_repos"},
		"lint-policy":     {"exclude_repos"},
		"prefer-csl":      {"exclude_repos"},
		"read-size":       {},
		"humanizer-check": {"exclude_tools"},
		"em-dash":         {},
		"subagent-silent": {},
	}
)

// toggleFields are the optional Toggle keys GuardFields and HintFields gate,
// in the order an error names them.
var toggleFields = []string{
	"exclude_paths", "extra_patterns", "allow_repos", "exclude_repos", "exclude_tools", "worktree_root",
	"worktree_commands", "ranged_read_share", "small_range_lines",
}

// toggleFieldErrors reports toggles on known ids carrying a key the id does
// not read, naming the keys it does read so the fix is in the message.
func toggleFieldErrors(kind string, toggles map[string]Toggle, schema map[string][]string) []error {
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(toggles)) {
		allowed, known := schema[id]
		if !known {
			continue
		}
		t := toggles[id]
		set := map[string]bool{
			"exclude_paths":     len(t.ExcludePaths) > 0,
			"extra_patterns":    len(t.ExtraPatterns) > 0,
			"allow_repos":       len(t.AllowRepos) > 0,
			"exclude_repos":     len(t.ExcludeRepos) > 0,
			"exclude_tools":     len(t.ExcludeTools) > 0,
			"worktree_root":     t.WorktreeRoot != "",
			"worktree_commands": len(t.WorktreeCommands) > 0,
			"ranged_read_share": t.RangedReadShare != 0,
			"small_range_lines": t.SmallRangeLines != 0,
		}
		for _, field := range toggleFields {
			if !set[field] || slices.Contains(allowed, field) {
				continue
			}
			reads := "only enabled"
			if len(allowed) > 0 {
				reads = strings.Join(allowed, ", ")
			}
			errs = append(errs, fmt.Errorf(
				"%s.%s: %s has no effect (%s reads: %s)", kind, id, field, id, reads,
			))
		}
	}
	return errs
}

// toggleModeErrors reports guard and hint toggles carrying a mode the guard
// does not read. Only the guards in SoftModeGuards act on one; everywhere
// else the key is a belief about behavior that is not happening.
func toggleModeErrors(kind string, toggles map[string]Toggle) []error {
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(toggles)) {
		if err := toggleModeError(kind, id, toggles[id].Mode); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// toggleModeError checks one toggle's mode. A guard in HintModeGuards takes
// hint or deny, and every other id hard or soft, with soft only on the
// guards in SoftModeGuards.
func toggleModeError(kind, id, mode string) error {
	if kind == "guards" && slices.Contains(HintModeGuards, id) {
		if mode == "" || mode == ModeHint || mode == ModeDeny {
			return nil
		}
		return fmt.Errorf("%s.%s.mode is %q (must be %q or %q)", kind, id, mode, ModeHint, ModeDeny)
	}
	if err := validMode(mode); err != nil {
		return fmt.Errorf("%s.%s.%w", kind, id, err)
	}
	if mode == ModeSoft && !slices.Contains(SoftModeGuards, id) {
		return fmt.Errorf(
			"%s.%s: mode: soft has no effect (only %s reads a mode; use enabled: false to switch this one off)",
			kind,
			id,
			strings.Join(SoftModeGuards, ", "),
		)
	}
	return nil
}

// validMode rejects anything but the two modes and the empty per-rule
// default. A typo'd mode reads as the default, which is the opposite of the
// intent half the time.
func validMode(mode string) error {
	if mode == "" || mode == ModeHard || mode == ModeSoft {
		return nil
	}
	return fmt.Errorf("mode is %q (must be %q or %q)", mode, ModeHard, ModeSoft)
}

// LoadFileYAML reads the belt config from a YAML file. The error
// distinguishes a missing file (os.IsNotExist) from a parse failure so
// doctor can report which one it is.
func LoadFileYAML(path string) (File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	var f File
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return File{}, fmt.Errorf("config: parse %s: %w", path, err)
	}
	return f, nil
}

// LoadFileTOML reads the belt config from a legacy TOML file.
func LoadFileTOML(path string) (File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	var f File
	if _, err := toml.Decode(string(raw), &f); err != nil {
		return File{}, fmt.Errorf("config: parse %s: %w", path, err)
	}
	return f, nil
}

// ExpandHome expands a leading ~ to the user's home directory, leaving the
// path untouched when the home directory cannot be resolved. Its callers
// match paths (exclude_paths prefixes, script locations) rather than open a
// config, and an unexpanded ~ simply fails to match — the guard stays armed.
// Belt cannot get this far with an unresolvable home anyway: config loading
// resolves one first and fails closed when it cannot.
func ExpandHome(path string) string {
	expanded, err := confdir.Expand(path)
	if err != nil {
		return path
	}
	return expanded
}
