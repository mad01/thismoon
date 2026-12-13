package cli

import (
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/guard"
	"github.com/mad01/thismoon/tools/belt/internal/hint"
)

// configReference documents every setting belt reads from its own config
// file. Shipped in the binary so an agent (or human) staring at a deny can go
// from `belt doctor` (what is the state) to `belt config --help` (which key
// changes it) without hunting for repo docs.
const configReference = `# ~/.config/belt/config.yaml: every key optional; guards and hints default
# to enabled when the file or their entry is missing (fail closed, not silent).
# Absent and invalid differ: no file means these defaults, while a file that
# fails to parse or validate makes every belt hook call deny until it is fixed.

# There is no machine-profile concept in this file (docs/adr/0010): the
# provisioning layer renders a per-machine-class config, so a guard or rule
# that should exist only on some machines simply isn't present in the
# others' files. git-push-main, for example, ships enabled everywhere and
# each class renders its own allow_repos list.

# The one shared repo list, named for the workflow fact it states: these
# repos' workflow is direct-to-main. Read by exactly git-push-main (push
# allowed) and the commit-policy hint (advice silenced), nothing else, so
# editing it can't disarm an unrelated guard (docs/adr/0013).
direct_main_repos:
  - github.com/you/dotfiles

# The repos whose content is public, or headed there: the only places the
# internal-name guards (write-internal-names, publish-internal-names) block
# internal names. Everywhere else they are allowed, so an internal org that
# happens to live on github.com never needs an exemption. Exact
# host/owner/repo or a trailing /* org wildcard; a listed org can still
# carve out private repos with each guard's allow_repos. Leaving the key
# out entirely keeps the older rule, every github.com repo is public-bound
# (docs/adr/0015).
public_repos:
  - github.com/you/your-open-source-tool
  - github.com/you/your-public-site

# The line count at which a whole-file read counts as large, for the two
# checks about one: the large-read guard refuses a Read with no offset and
# no limit of a text file this long in a csl-indexed repo, and the
# read-size hint speaks after such a Read or csl_read. 0 or unset means 600;
# a negative value is a config error.
large_file_lines: 600

# The internal-name list for write-internal-names, owned by belt and
# standalone: no other tool's file is consulted, and an unset or empty
# section means an empty name set (the guard then has nothing to match).
# Every repo found under workspace_dirs contributes its org name, repo
# name, and checkout dir name as separate blocked names.
internal_names:
  # Shared names files (blocked_words, allowlist, allow_phrases and nothing
  # else) appended to the lists below; a listed file that is missing or
  # broken is a config error, and every hook denies until it is fixed.
  include:
    - ~/.config/internal-names/common.yaml
  workspace_dirs:
    - ~/workspace
  blocked_words:
    - internal-brand
  allowlist:
    - some-safe-name

# The switch on belt reading the Claude settings files: ~/.claude/
# settings.json + settings.local.json, the source of the permissions.deny
# Bash entries direct-deny-list enforces on the commands a call runs and
# script-deny-list enforces inside scripts, and the files
# Claude Code reads auto memory settings from, which agent-memory reads
# under --agent claude-code. Defaults to true; false stops belt opening
# those files, leaving script-deny-list with extra_patterns only,
# direct-deny-list with nothing to read, and agent-memory
# leaving out no store.
claude_settings:
  enabled: true

# Git identity enforcement for git commit, first matching rule wins. Rules
# are repo-scoped: the repo decides the expected email, whatever machine the
# commit happens on. repos entries are canonical host/owner/repo, exact or
# with a trailing /* org wildcard; an empty repos list covers every repo.
# mode hard (default) blocks a mismatched commit; soft warns via the events
# service and allows.
git_identity:
  - repos:
      - github.com/you/*
    email: you@personal.example
    mode: hard

# Work-hours commit guard: commits to matching repos inside the local-time
# window are blocked (hard) or warned about (soft, the default).
# always_allow exempts repos needed at any hour; block_days defaults to
# mon-fri; override names a timed switch (belt override set <name> --reason
# "...", 10m default, --for to size it) that suppresses the rule with a
# warn event until it expires or is cleared.
commit_guards:
  - repos:
      - github.com/you/*
    always_allow:
      - github.com/you/essential-tooling
    block_hours: "09:00-17:00"
    block_days: [mon, tue, wed, thu, fri]
    mode: soft
    override: vacation

# Named external guards: belt execs the command with the tool-call fields as
# JSON on stdin ({"command","cwd"} for bash, {"file_path","content","cwd"}
# for write). Exit 0 allows; exit 1 denies with stdout line one as the
# reason (soft mode downgrades it to a warn event); exit 2+, a timeout (5s),
# or a start failure allow with a warn event: a broken external fails open.
# match gates when the external is exec'd at all: a substring of the bash
# command (bash event) or target file path (write event). event is required
# and must be bash or write. A misspelled one is a config error, since the
# guard would register on an event that never fires.
custom_guards:
  check-branch-naming:
    enabled: true
    event: bash
    command: [branch-lint, check]
    match: git commit
    mode: hard

# Named external hints: belt execs the command with the hook payload fields
# as JSON on stdin ({"event","cwd","session_id","transcript_path"}, plus
# "agent_id" and "agent_type" inside a subagent) and relays its stdout,
# trailing whitespace trimmed and multi-line allowed, as advice prefixed
# belt[<name>]:. A non-zero exit, a run past the budget (400ms unless
# timeout_ms says otherwise), a start failure, or empty stdout is silence
# plus a warn event: a broken external never breaks a session. event is
# required and must be session-start (once per session) or subagent-start
# (once per subagent, before its first prompt, advice in the subagent's
# context); prompt and post-tool events can join later. agent_types limits
# a subagent-start hint to the subagent types it names: any other spawn
# skips the command, with no warn event. An entry ending in * matches by
# prefix, any other entry exactly. A named spawn reports its name as its
# agent type, so an entry for named spawns ends in *: reviewer-* covers a
# spawn named reviewer-deep-<slug>. A name that shadows a
# built-in hint, a missing command, an unsupported event, and agent_types
# that is empty, holds a * before an entry's end, or sits on another event
# are config errors. skip_event: true keeps a hint's fires off the events
# service, for context injected on every start that carries no signal.
# This is where a machine-private hint (a daily journal, a worker brief) is
# registered without a second hook or a compiled-in hint.
custom_hints:
  daily-journal:
    enabled: true
    event: session-start
    command: [journal, open-actions, --since, yesterday]
    timeout_ms: 400
    exclude_repos:
      - github.com/you/scratch
  worker-brief:
    event: subagent-start
    command: [worker-brief]
    agent_types: [reviewer-*, docs-writer]
    skip_event: true

# The lifecycle ledger: belt record posts one events-service entry per
# Claude Code lifecycle event it is wired to (subagent start and stop, task
# completed, teammate idle, permission denied, notification, compaction,
# session end, failed turns). enabled defaults to true: wiring the record
# hooks is the opt-in. A broken config file still records, with these
# defaults. The ledger and watch values are clamped, never rejected: a
# source is rewritten the way the events service stores it (lowercase
# letters, digits, - and _, at most 64), an out-of-range number is clamped,
# and belt doctor warns about each adjustment. agent_types maps a subagent
# type to the model and effort its agent definition declares; a
# subagent-start entry of that type is tagged model and effort. It restates
# the definition, belt never infers a value, and an unlisted type gets
# neither tag. A key ending in * matches by prefix: the exact key wins,
# then the longest matching glob. A named spawn reports its name as its
# agent type, so a key for named spawns ends in *: reviewer-deep* covers
# reviewer-deep and reviewer-deep-<slug>. model is any non-empty string,
# effort is low, medium, high, xhigh or max (the values Claude Code agent
# frontmatter accepts). A malformed entry, key or value, a * before a key's
# end included, is dropped with a doctor warning, never a config error. A
# belt older than the key ignores it: ralph up first.
ledger:
  enabled: true
  source: belt-ledger
  agent_types:
    reviewer-*: {model: sonnet, effort: medium}
    reviewer-deep*: {model: opus, effort: high}
    docs-writer: {model: haiku, effort: low}

# The inbox watcher: belt watch, wired as an asyncRewake hook on Stop and
# SessionStart, polls source for entries whose to tag is the session's id
# and wakes the session with them (exit 2, the items on stderr). Off until
# enabled is set: a watcher holds a process per idle session. poll_interval_ms
# is 2000 by default and clamped to at least 100. max_wait_s is 540 by
# default and clamped to at most 3600; keep it below the hook's timeout
# (590 in the documented wiring, where doctor warns). After it the watcher
# exits 0 and the next idle starts a new one.
watch:
  enabled: false
  poll_interval_ms: 2000
  max_wait_s: 540
  source: belt-inbox

# Allows answer allow at PreToolUse, so a call runs without a permission
# prompt, and only once every guard passed with no denial and no warning:
# a deny always wins. Each is off until enabled is set (docs/adr/0032).
# git-c-read answers a Bash call made only of read-only git -C <dir>
# <subcommand> commands (status, log, diff, show, rev-parse, ls-files, and
# the listing forms of branch, remote and worktree) with no shell syntax
# beyond ; && || and quotes. The repo git finds from the dir must be a
# normal one whose work tree and git directory sit inside the session's
# own work tree or a roots entry, so a linked worktree needs its main
# checkout under a root too. roots is the safety boundary: those read
# commands still run code a repo's own .git/config names (core.fsmonitor,
# diff.external, textconv), so list only trees of clones and repos you
# made. A roots entry that is not absolute or ~/, does not resolve, or is
# /, home or above home is ignored with a doctor warning, never a config
# error.
allows:
  git-c-read:
    enabled: false
    roots:
      - ~/code/src

guards:
  git-push-main:
    enabled: true
    # Exempt whole repos from this guard by canonical host/owner/repo (or a
    # trailing /* org wildcard), matched against the push working dir's
    # origin remote. This is how one repo gets to push to its default branch
    # while every other repo stays fail-closed. An unresolved remote always
    # denies.
    allow_repos:
      - github.com/you/yourrepo

  large-read:
    enabled: true
    # Refuses a Read with no offset and no limit of a text file of
    # large_file_lines or more in a csl-indexed repo, and hands over the
    # csl_ask call for that file. Ranged reads of such a file pass until the
    # agent's Reads of it would cover ranged_read_share of its lines, and a
    # range of at most small_range_lines always passes. A file the reading
    # agent already edited or wrote in the session passes. Runs only where
    # the Claude settings wire belt hook read on PreToolUse (Read).
    # Share of the file's lines, above 0 and at most 1 (1 turns the ranged
    # rule off). 0 or unset means 0.5.
    ranged_read_share: 0.5
    # 0 or unset means 100; a negative value is a config error.
    small_range_lines: 100

  main-checkout:
    enabled: true
    # Keeps a repo's main checkout read-only: an Edit or Write of a file in
    # one, and a git command that changes one (commit, checkout or switch to
    # another branch, reset, merge, rebase, stash, ...), get the git worktree
    # add command for a linked worktree. Read-only git, worktree add and a
    # fast-forward pull of the default branch still run there. A linked
    # worktree is never judged. "hint" (the default) lets the call through
    # with the advice beside it; "deny" refuses it. A belt older than this
    # guard rejects both values, so ralph up before setting one.
    mode: hint
    # The directory the handed-over git worktree add command puts worktrees
    # under, as <worktree_root>/<repo>/<slug>. Default ~/.worktrees.
    worktree_root: ~/.worktrees
    # The command to hand over instead of git worktree add for the main
    # checkouts at or under path, where another tool makes the worktrees;
    # the longest matching path wins. Placeholders: {repo} (the checkout's
    # directory name), {checkout} (its absolute path), {slug} and {branch}
    # (printed as <slug> and <branch> for the agent). Any other lowercase
    # {name}, or an empty path or command, is a config error; shell braces
    # such as ${HOME} or {a,b} are left alone.
    worktree_commands:
      - path: ~/work
        command: mkwt new {slug} {repo}
    # Repos where direct work in the main checkout is the workflow: by
    # canonical host/owner/repo from the origin remote, and by checkout path
    # for a local store with no remote (a ~/ or absolute entry matches as a
    # directory prefix, anything else as a substring).
    allow_repos:
      - github.com/you/notes
    exclude_paths:
      - ~/.local/share/journal

  direct-deny-list:
    enabled: true
    # Denies a command the call runs itself when it runs a Claude settings
    # permissions.deny Bash(...) entry, read past global flags and wrappers.
    # It reads no extra_patterns. "soft" turns a denial into a warn event.
    mode: hard

  script-deny-list:
    enabled: true
    # "soft" downgrades every denial to a warn event on the events service
    # and lets the command proceed (the rollout setting for tuning new
    # patterns before they block). "hard" (the default) blocks. Only
    # direct-deny-list, script-deny-list, publish-internal-names, git-discard
    # and file-discard read a mode here; setting it elsewhere is an error.
    mode: hard
    # Extra patterns denied inside scripts, beyond the Claude settings
    # permissions.deny Bash(...) entries (which are read live, never copied).
    # A re: prefix compiles the rest as a case-insensitive regex, for flag
    # reordering and wildcards the literal form cannot express.
    extra_patterns:
      - rm -rf
      - "re:git\\s+push\\s.*--force"
    # Skip trusted script locations. A ~/ or absolute entry is matched as a
    # directory prefix; anything else as a substring of the script path.
    exclude_paths:
      - ~/trusted/scripts

  write-internal-names:
    enabled: true
    # Repos allowed to carry internal names despite a github.com remote
    # (canonical host/owner/repo, matched against the target file's origin
    # remote): a private companion repo whose purpose is internal config.
    allow_repos:
      - github.com/you/private-companion
    # Paths where internal references are deliberate. A ~/ or absolute entry
    # is matched as a directory prefix; anything else as a substring of the
    # target file path.
    exclude_paths:
      - ~/notes
    # The blocked-name list itself lives in the top-level internal_names
    # section, not here.

hints:
  agent-memory:
    enabled: true
  prefer-csl:
    enabled: true
  read-size:
    enabled: true
    # Speaks once per file per agent per session, after a Read or a
    # csl_read without a range pulls in a file of large_file_lines or more
    # in a csl-indexed repo, for file types csl_outline has symbols for.
  commit-policy:
    enabled: true
    # Opt-outs for this hint only; a repo whose main is committed to
    # directly by design belongs on the top-level direct_main_repos list
    # instead. (allow_repos under hints: is a validation error; the
    # exempt-vs-opt-out key is scoped per kind.)
    exclude_repos:
      - github.com/you/experiments
  lint-policy:
    enabled: true
    # Speaks only for repos whose root .belt.yaml declares a
    # hints.lint-policy.message: that message is the whole advice, relayed
    # once per session per repo after a git commit there.
  moondb-inflight:
    enabled: true
    # Session start: lists the files of the checkout that other sessions
    # edited and no commit has taken yet, when git status shows them dirty.
  humanizer-check:
    enabled: true
    # Publishing tools another check already scans (exact names): they
    # neither fire the nudge nor spend it.
    exclude_tools:
      - mcp__gh_com__create_pull_request
  em-dash:
    enabled: true
  subagent-silent:
    enabled: true
    # SubagentStop: keeps a subagent running one more turn when it ends
    # its turn with a background command it started still running, once
    # per command and never when a stop hook already kept it running.`

func configDocCmd(paths pathsFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "config",
		Short: "Show the current effective config",
		Long: `Show which config file belt loaded and every setting in effect after
defaults and fallbacks are applied: what this binary runs with, not what
the file happens to spell out.

belt reads ~/.config/belt/config.yaml (or $XDG_CONFIG_HOME/belt/config.yaml);
--config and $BELT_CONFIG relocate it. A legacy config.toml beside the default
file is read only when the YAML file is absent. A present-but-broken file of
either format doesn't fall back to the other one and doesn't fall back to
the defaults either: the hooks deny every guarded tool call until it parses,
and this command prints the defaults only so the reference stays readable
while the file is broken. Every value prints resolved, defaults included.
claude_deny is the one section that isn't a config.yaml key: the Bash deny
patterns are read live from the Claude settings and shown here because the
direct-deny-list and script-deny-list guards enforce them.

Every setting:

` + configReference + `

Pair it with doctor: doctor shows the state belt resolved, config shows which
file and key to change.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := paths()
			if err != nil {
				return err
			}
			return runConfigDoc(cmd.OutOrStdout(), p)
		},
	}
}

// runConfigDoc prints where belt's config surfaces live and the settings in
// effect. A broken config file is reported in the header status and still
// prints the built-in defaults: the command has to stay useful when the file
// it describes is the thing that is wrong. Those defaults are not what belt
// is enforcing in that state — the hooks are denying everything — so the
// header says so.
func runConfigDoc(w io.Writer, p config.Paths) error {
	cfg, _ := config.LoadFrom(p)
	f, src := config.ReadFile(p)
	fmt.Fprintf(w, "config file:  %s (%s)\n", src.Path, loadStatus(src.Err))
	switch {
	case src.Legacy:
		fmt.Fprintf(w, "              (legacy TOML format — rename it to %s)\n", p.BeltYAML)
	case p.BeltTOML != "":
		fmt.Fprintf(
			w,
			"              (legacy fallback %s, read only when this file is absent)\n",
			p.BeltTOML,
		)
	default:
		fmt.Fprintln(w, "              (relocated by --config or $"+config.EnvConfig+
			"; no legacy TOML fallback applies)")
	}
	if src.Broken() {
		fmt.Fprintln(w, "              belt hook DENIES every guarded tool call until this parses;"+
			" the values below are the defaults, not what is being enforced")
	}
	incs, _ := config.ReadIncludes(f.InternalNames.Include)
	for _, inc := range incs {
		fmt.Fprintf(w, "include:      %s  (%s)\n", inc.Path, includeStatus(inc))
	}
	if cfg.ClaudeSettings.ReadEnabled() {
		fmt.Fprintf(w, "also read:    %s  (%s — permissions.deny Bash entries)\n",
			strings.Join(p.ClaudeSettings, " + "), pathStatus(p.ClaudeSettings...))
	} else {
		fmt.Fprintln(w, "also read:    nothing — claude_settings.enabled: false skips the Claude settings files")
	}
	for _, warn := range unknownToggleWarnings(cfg) {
		fmt.Fprintf(w, "warning:      %s\n", warn)
	}

	fmt.Fprintln(w)
	return encodeYAML(w, resolveEffective(cfg))
}

// encodeYAML writes v at the 2-space indent the config files themselves use,
// so the output can go straight back into one.
func encodeYAML(w io.Writer, v any) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode effective config: %w", err)
	}
	return enc.Close()
}

// effectiveConfig is the full resolved config in the shape of
// ~/.config/belt/config.yaml with every default made explicit:
// claude_settings prints its resolved enabled state. ClaudeDeny is the one
// section that is not a config.yaml key: the Bash deny patterns read live
// from the Claude settings. It is included because the direct-deny-list and
// script-deny-list guards enforce them and no other command lists them.
type effectiveConfig struct {
	InternalNames  config.InternalNames          `yaml:"internal_names"`
	ClaudeSettings config.ClaudeSettings         `yaml:"claude_settings"`
	GitIdentity    []config.GitIdentity          `yaml:"git_identity,omitempty"`
	CommitGuards   []config.CommitGuard          `yaml:"commit_guards,omitempty"`
	CustomGuards   map[string]config.CustomGuard `yaml:"custom_guards,omitempty"`
	CustomHints    map[string]config.CustomHint  `yaml:"custom_hints,omitempty"`
	Ledger         config.Ledger                 `yaml:"ledger"`
	Watch          config.Watch                  `yaml:"watch"`
	Allows         map[string]config.Allow       `yaml:"allows"`
	LargeFileLines int                           `yaml:"large_file_lines"`
	Guards         map[string]config.Toggle      `yaml:"guards"`
	Hints          map[string]config.Toggle      `yaml:"hints"`
	ClaudeDeny     []string                      `yaml:"claude_deny"`
}

// resolveEffective materializes every registered guard and hint with the
// enabled state belt would actually use, so a missing config file prints the
// armed defaults instead of an empty document.
func resolveEffective(cfg config.Config) effectiveConfig {
	guards := guard.All(cfg)
	hints := hint.All(cfg)
	claudeRead := cfg.ClaudeSettings.ReadEnabled()
	e := effectiveConfig{
		InternalNames:  cfg.Names,
		ClaudeSettings: config.ClaudeSettings{Enabled: &claudeRead},
		GitIdentity:    cfg.GitIdentity,
		CommitGuards:   cfg.CommitGuards,
		CustomGuards:   cfg.CustomGuards,
		CustomHints:    effectiveCustomHints(cfg),
		Ledger:         effectiveLedger(cfg.Ledger),
		Watch:          effectiveWatch(cfg.Watch),
		LargeFileLines: cfg.LargeFileThreshold(),
		Guards:         make(map[string]config.Toggle, len(guards)),
		Hints:          make(map[string]config.Toggle, len(hints)),
		ClaudeDeny:     cfg.ClaudeDeny,
	}
	e.Allows = make(map[string]config.Allow)
	for _, a := range guard.Allows(cfg) {
		e.Allows[a.ID()] = config.Allow{
			Enabled: cfg.AllowEnabled(a.ID()),
			Roots:   cfg.Allows[a.ID()].RootDirs(),
		}
	}
	for _, g := range guards {
		if _, ok := g.(*guard.Custom); ok {
			continue // rendered under custom_guards with their full definition
		}
		t := withEnabled(cfg.Guards[g.ID()], cfg.GuardEnabled(g.ID()))
		if g.ID() == guard.LargeReadID {
			t.RangedReadShare, t.SmallRangeLines = t.RangedShare(), t.SmallRange()
		}
		e.Guards[g.ID()] = t
	}
	for _, h := range hints {
		if _, ok := h.(*hint.Custom); ok {
			continue // rendered under custom_hints, resolved by effectiveCustomHints
		}
		e.Hints[h.ID()] = withEnabled(cfg.Hints[h.ID()], cfg.HintEnabled(h.ID()))
	}
	return e
}

// effectiveLedger and effectiveWatch print every lifecycle value resolved,
// defaults made explicit, so an absent section shows what belt runs with.
func effectiveLedger(l config.Ledger) config.Ledger {
	on := l.On()
	return config.Ledger{Enabled: &on, Source: l.SourceName(), AgentTypes: l.AgentTypes}
}

func effectiveWatch(w config.Watch) config.Watch {
	return config.Watch{
		Enabled:        w.Enabled,
		PollIntervalMS: int(w.PollInterval() / time.Millisecond),
		MaxWaitS:       int(w.MaxWait() / time.Second),
		Source:         w.SourceName(),
	}
}

// effectiveCustomHints resolves each custom hint the way the built-ins are
// resolved under hints: enabled pinned to the state belt would use, the
// opt-outs merged from the entry and the hints: toggle of the same name
// (HintRepoExcluded reads both), and the budget made explicit. Without
// this a hints.<name> toggle on a custom hint would vanish from the view,
// since custom ids are skipped under hints: and the entry alone does not
// carry it.
func effectiveCustomHints(cfg config.Config) map[string]config.CustomHint {
	if len(cfg.CustomHints) == 0 {
		return nil
	}
	out := make(map[string]config.CustomHint, len(cfg.CustomHints))
	for id, ch := range cfg.CustomHints {
		on := cfg.HintEnabled(id)
		ch.Enabled = &on
		ch.ExcludeRepos = slices.Concat(ch.ExcludeRepos, cfg.Hints[id].ExcludeRepos)
		ch.TimeoutMS = int(ch.Timeout() / time.Millisecond)
		out[id] = ch
	}
	return out
}

// unknownToggleWarnings lists guard and hint keys the config file sets that
// no registered guard or hint answers to. A typo'd id configures nothing,
// and resolveEffective keys off the registry — without the warning the entry
// would vanish from the output with the guard still armed.
func unknownToggleWarnings(cfg config.Config) []string {
	warns := unknownKeys(
		"guard",
		cfg.Guards,
		guard.All(cfg),
		func(g guard.Guard) string { return g.ID() },
	)
	warns = append(
		warns,
		unknownKeys(
			"hint",
			cfg.Hints,
			hint.All(cfg),
			func(h hint.Hint) string { return h.ID() },
		)...,
	)
	return warns
}

// unknownKeys reports the toggle keys with no registered counterpart, sorted
// so the warnings print in a stable order.
func unknownKeys[T any](
	kind string,
	toggles map[string]config.Toggle,
	registered []T,
	id func(T) string,
) []string {
	known := make(map[string]bool, len(registered))
	for _, r := range registered {
		known[id(r)] = true
	}
	var warns []string
	for key := range toggles {
		if !known[key] {
			warns = append(
				warns,
				fmt.Sprintf(
					"unknown %s %q in config file — no registered %s answers to it",
					kind,
					key,
					kind,
				),
			)
		}
	}
	sort.Strings(warns)
	return warns
}

// withEnabled pins a toggle's implicit default to an explicit value, so an
// omitted `enabled` prints as the true/false belt resolved it to.
func withEnabled(t config.Toggle, on bool) config.Toggle {
	t.Enabled = &on
	return t
}

// loadStatus renders what happened when the config file was read, in the
// vocabulary every `<tool> config` header uses.
func loadStatus(err error) string {
	switch {
	case err == nil:
		return "loaded"
	case os.IsNotExist(err):
		return "missing, defaults in use"
	default:
		return "parse error: " + err.Error()
	}
}

// includeStatus renders one internal_names.include entry's state in the
// header vocabulary. Missing and broken both mean every hook is denying;
// the word says which fix applies.
func includeStatus(inc config.Include) string {
	switch {
	case inc.Err == nil:
		return "loaded"
	case inc.Missing():
		return "MISSING, every belt hook denies until it exists or is removed from internal_names.include"
	default:
		return "BROKEN, every belt hook denies until it parses: " + inc.Err.Error()
	}
}

// pathStatus reports whether a surface belt only reads is there. Presence is
// all this check performs, so "present" is all it claims.
func pathStatus(paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return "present"
		}
	}
	return "missing"
}
