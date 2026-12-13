package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/guard"
	"github.com/mad01/thismoon/tools/belt/internal/hint"
)

// errDoctorWarnings is what `belt doctor` returns when its warnings section
// is non-empty: the process exits 1, so a provisioning check can gate on a
// belt that is armed but enforcing less than its config claims.
var errDoctorWarnings = errors.New("belt doctor: warnings present")

func doctorCmd(paths pathsFunc) *cobra.Command {
	return doctorCmdWith(paths, doctorProbes{
		moondb: liveMoondbProbe, events: liveEventsProbe, memory: liveMemoryProbe,
	})
}

// doctorProbes are the network checks doctor makes, injected so tests never
// dial a real port, plus the agent-memory measurement, injected so tests
// never read the real stores.
type doctorProbes struct {
	moondb moondbProbe
	events eventsProbe
	memory memoryProbe
}

// doctorCmdWith builds the doctor command around injectable probes, so the
// command's exit contract can be tested without dialing a port.
func doctorCmdWith(paths pathsFunc, probes doctorProbes) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Show the build and resolved config: surfaces loaded, guard/hint state, moondb reachability, blocked names",
		Long: `Show what belt is actually running with: which build is installed, which
config surface loaded (or didn't), which guards, allows and hints are enabled,
the matcher of the Claude settings entry that runs belt hint read,
whether the moondb serve instance the moondb-inflight hint queries is
reachable, the ledger and watch settings with the events service they
depend on, and the resolved blocked-name set the write-internal-names
guard matches against. Use it to answer "why did that check fire": a deny
names the guard, doctor names the build and the config behind it.

The report ends with a warnings section and exits 1 when it is not empty:
a broken config or include file (every hook is denying), a script guard
with no deny patterns to enforce, an internal-name guard with no names to
match, a toggle no registered guard, allow or hint answers to, an allows
root entry belt ignores, or an enabled
watcher that cannot work (events service unreachable, or a max wait at or
past the hook timeout), or an agent-memory index past its injection budget
(facts are dropped). A machine with no belt config at all warns about the
internal-name, script and toggle cases by design.

A belt hint read matcher that lets no csl_read through gets a WARNING line
in the hook wiring section instead. It leaves the exit status alone:
read-size is advisory, so the gap costs a nudge, not a guard. An
agent-memory index near its budget gets the same kind of WARNING line in
the agent memory section: every fact still reaches the session.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := paths()
			if err != nil {
				return err
			}
			if warns := runDoctor(cmd.OutOrStdout(), p, probes); len(warns) > 0 {
				return errDoctorWarnings
			}
			return nil
		},
	}
}

// moondbProbe reports moondb serve reachability for the doctor report: the
// base URL the moondb-inflight hint queries and the probe error. Injected so
// tests never dial the real port.
type moondbProbe func() (base string, err error)

// liveMoondbProbe probes the same moondb serve instance the hint queries.
func liveMoondbProbe() (string, error) {
	base := hint.MoondbBaseURL()
	return base, hint.MoondbProbe(base)
}

// printMoondb renders the moondb section. An unreachable moondb is no
// warning: the hint it backs is advisory and stays silent.
func printMoondb(w io.Writer, probe moondbProbe) {
	base, err := probe()
	fmt.Fprintln(w, "\nmoondb serve, backs the moondb-inflight hint:")
	fmt.Fprintf(w, "  %s  %s\n", base, moondbNote(err))
}

func moondbNote(err error) string {
	switch {
	case errors.Is(err, hint.ErrMoondbNoInflight):
		return "reachable, but older than this belt (no /api/inflight): " +
			"moondb-inflight stays silent until moondb is upgraded"
	case err != nil:
		return fmt.Sprintf("UNREACHABLE (%v): moondb-inflight stays silent", err)
	default:
		return "reachable"
	}
}

// doctorReport is everything one doctor run resolved, read once and shared
// by the section printers. The config file is read twice, by LoadFrom and
// ReadFile, because the report needs the source and per-include states that
// Config does not carry; both reads see the same file.
type doctorReport struct {
	cfg  config.Config
	p    config.Paths
	src  config.Source
	incs []config.Include
}

func newDoctorReport(p config.Paths) doctorReport {
	cfg, _ := config.LoadFrom(p)
	f, src := config.ReadFile(p)
	incs, _ := config.ReadIncludes(f.InternalNames.Include)
	return doctorReport{cfg: cfg, p: p, src: src, incs: incs}
}

// runDoctor prints the report and returns the warnings it ends with: the
// states where belt is armed but enforcing less than the config claims, or
// denying everything. The load error is reported in the config-surfaces
// section rather than aborting: doctor is what someone runs to find out why
// belt is denying everything, so it has to survive the config that caused
// it.
func runDoctor(w io.Writer, p config.Paths, probes doctorProbes) []string {
	r := newDoctorReport(p)
	cfg := r.cfg

	printBuild(w)
	warns := r.printConfigSurfaces(w)

	fmt.Fprintln(w, "\nguards:")
	var customs []*guard.Custom
	for _, g := range guard.All(cfg) {
		if c, ok := g.(*guard.Custom); ok {
			customs = append(customs, c)
			continue
		}
		fmt.Fprintf(
			w,
			"  %-22s %-7s %s%s%s\n",
			g.ID(),
			g.Event(),
			enabledWord(cfg.GuardEnabled(g.ID())),
			toggleNote(cfg.Guards[g.ID()]),
			ruleNote(cfg, g.ID()),
		)
	}

	printCustomGuards(w, cfg, customs)
	warns = append(warns, printAllows(w, cfg)...)

	fmt.Fprintln(
		w,
		"\noverrides — rules naming one stop applying while it is active (belt override set|extend|clear <name>):",
	)
	if overrides := config.Overrides(); len(overrides) > 0 {
		now := time.Now()
		for _, o := range overrides {
			fmt.Fprintf(w, "  %s  %s\n", o.Name, overrideStatus(o, now))
		}
	} else {
		fmt.Fprintln(w, "  (none set)")
	}

	fmt.Fprintln(w, "\nhints:")
	var customHints []*hint.Custom
	for _, h := range hint.All(cfg) {
		if c, ok := h.(*hint.Custom); ok {
			customHints = append(customHints, c)
			continue
		}
		fmt.Fprintf(w, "  %-22s %-7s %s%s\n",
			h.ID(), h.Event(), enabledWord(cfg.HintEnabled(h.ID())), toggleNote(cfg.Hints[h.ID()]))
	}

	printCustomHints(w, cfg, customHints)
	warns = append(warns, printAgentMemory(w, cfg, probes.memory)...)
	printHookWiring(w, cfg, p)
	printStopWiring(w, cfg, p)

	printMoondb(w, probes.moondb)
	// A broken config leaves watch at its disabled default, so this section
	// cannot add a warning describing defaults on top of the BROKEN one.
	warns = append(warns, printLifecycle(w, cfg, probes.events)...)

	nameWarns := r.printBlockedNames(w)
	if !r.src.Broken() {
		// A broken config zeroes the name set; the BROKEN warning already
		// covers that, and a second one would describe the defaults.
		warns = append(warns, nameWarns...)
	}
	warns = append(warns, unknownToggleWarnings(cfg)...)

	fmt.Fprintln(w, "\nwarnings:")
	if len(warns) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, warn := range warns {
		fmt.Fprintf(w, "  %s\n", warn)
	}
	return warns
}

// printConfigSurfaces renders where each config surface was found and what
// it yielded, and returns the warnings that section produces: a broken
// config or include (the hooks are denying everything) and a script guard
// with no deny patterns to enforce.
func (r doctorReport) printConfigSurfaces(w io.Writer) []string {
	cfg, p, src, incs := r.cfg, r.p, r.src, r.incs
	var warns []string

	fmt.Fprintln(w, "config surfaces:")
	fmt.Fprintf(w, "  belt         %s\n", beltConfigLine(src))
	if src.Broken() {
		warns = append(warns, fmt.Sprintf(
			"config %s is BROKEN: every belt hook denies until it parses", src.Path,
		))
	}
	fmt.Fprintf(w, "  names        %s\n", namesNote(cfg, len(incs)))
	for _, inc := range incs {
		fmt.Fprintf(w, "  include      %s\n", includeLine(inc))
		if inc.Err != nil {
			warns = append(warns, includeWarning(inc))
		}
	}
	fmt.Fprintf(w, "  claude deny  %s\n", claudeDenyNote(cfg, p))
	if (cfg.GuardEnabled(guard.ScriptDenyListID) || cfg.GuardEnabled(guard.DirectDenyListID)) &&
		cfg.ClaudeSettings.ReadEnabled() && len(cfg.ClaudeDeny) == 0 {
		warns = append(
			warns,
			"script-deny-list and direct-deny-list have no Bash deny patterns from the Claude settings;"+
				" check permissions.deny in ~/.claude/settings.json",
		)
	}
	if n := len(cfg.DirectMainRepos); n > 0 {
		fmt.Fprintf(
			w,
			"  global       direct_main_repos: %d  (read by git-push-main + commit-policy only)\n",
			n,
		)
	}
	if cfg.HasPublicRepos() {
		fmt.Fprintf(w, "  global       public_repos: %d  (internal names blocked there by"+
			" write-internal-names + publish-internal-names, allowed everywhere else)\n",
			len(cfg.PublicRepos))
	} else {
		fmt.Fprintln(w, "  global       public_repos: unset  (legacy rule: every github.com repo"+
			" is public-bound for write-internal-names + publish-internal-names)")
	}
	return warns
}

// printBlockedNames renders the resolved name set both internal-name guards
// match, and warns when an enabled guard has nothing to match: armed and
// checking nothing is the state doctor exists to expose.
func (r doctorReport) printBlockedNames(w io.Writer) []string {
	cfg := r.cfg
	names := guard.BlockedNames(cfg.Names)
	sort.Strings(names)
	fmt.Fprintf(
		w,
		"\nblocked names (%d) — write-internal-names and publish-internal-names"+
			" deny these in public-bound repos:\n",
		len(names),
	)
	for _, n := range names {
		fmt.Fprintf(w, "  %s\n", n)
	}
	if len(names) > 0 {
		return nil
	}
	fmt.Fprintln(w, "  (none — without an internal_names section in the belt config"+
		" both guards allow every write and publish)")
	if !cfg.GuardEnabled(guard.WriteInternalNamesID) &&
		!cfg.GuardEnabled(guard.PublishInternalNamesID) {
		return nil
	}
	return []string{"write-internal-names and publish-internal-names have no names to match;" +
		" set internal_names (blocked_words, workspace_dirs, or include) in the belt config"}
}

// printBuild reports which build of belt is answering. It comes first because
// every line after it describes what *this* binary resolved — a doctor run
// against a stale binary is the failure mode the section exists to expose.
func printBuild(w io.Writer) {
	info := buildinfo.Get()
	fmt.Fprintln(w, "build:")
	fmt.Fprintf(w, "  %-12s %s\n", "version", info.Version)
	fmt.Fprintf(w, "  %-12s %s\n", "commit", orUnknown(info.Commit))
	fmt.Fprintf(w, "  %-12s %s\n", "tag", orUnknown(info.Tag))
	fmt.Fprintf(w, "  %-12s %s\n", "build time", orUnknown(info.BuildTime))
	fmt.Fprintln(w)
}

// orUnknown renders a build metadata field the build did not inject.
func orUnknown(s string) string {
	if s == "" {
		return "(unknown)"
	}
	return s
}

// beltConfigLine reports which belt config file is in effect, spelling out
// what `belt config` puts in its header status. A broken file is the loudest
// line doctor prints: the hooks are denying every tool call while it stands,
// and the rest of this report describes the defaults, not what belt is
// enforcing.
func beltConfigLine(src config.Source) string {
	switch {
	case src.Err == nil && src.Legacy:
		return src.Path + "  loaded (legacy TOML — rename to config.yaml)"
	case src.Err == nil:
		return src.Path + "  loaded"
	case os.IsNotExist(src.Err):
		return src.Path + "  missing — defaults, everything enabled"
	default:
		return fmt.Sprintf(
			"%s\n               BROKEN (%v)\n               belt hook DENIES every guarded tool call until this parses;"+
				" the state below is the defaults, not what is being enforced",
			src.Path,
			src.Err,
		)
	}
}

// namesNote reports the internal-name inputs. The belt config's own
// internal_names section is the only source (docs/adr/0010), with the names
// files it lists under include already merged in, so an empty result is
// called out for what it means: the guard has nothing to match.
func namesNote(cfg config.Config, includes int) string {
	if len(cfg.Names.WorkspaceDirs)+len(cfg.Names.BlockedWords) == 0 {
		return "none (internal_names unset or empty) — write-internal-names has no names to match"
	}
	return fmt.Sprintf(
		"workspace dirs: %d, blocked words: %d, allowlist: %d, includes: %d"+
			"  (from belt config internal_names)",
		len(cfg.Names.WorkspaceDirs),
		len(cfg.Names.BlockedWords),
		len(cfg.Names.Allowlist),
		includes,
	)
}

// includeLine reports one internal_names.include entry the way
// beltConfigLine reports the config file: loaded with its counts, missing,
// or broken. The last two are the config-error state, so the line says what
// the hooks are doing about it.
func includeLine(inc config.Include) string {
	switch {
	case inc.Err == nil:
		return fmt.Sprintf(
			"%s  loaded (blocked words: %d, allowlist: %d, allow phrases: %d)",
			inc.Path,
			len(inc.Names.BlockedWords),
			len(inc.Names.Allowlist),
			len(inc.Names.AllowPhrases),
		)
	case inc.Missing():
		return inc.Path + "  MISSING — every belt hook denies until it exists or is removed" +
			" from internal_names.include"
	default:
		return fmt.Sprintf("%s  BROKEN (%v)", inc.Path, inc.Err)
	}
}

// includeWarning is the warnings-section twin of a failed includeLine.
func includeWarning(inc config.Include) string {
	if inc.Missing() {
		return fmt.Sprintf("include %s is MISSING: every belt hook denies until it exists"+
			" or is removed from internal_names.include", inc.Path)
	}
	return fmt.Sprintf("include %s is BROKEN (%v): every belt hook denies until it parses",
		inc.Path, inc.Err)
}

// claudeDenyNote reports the Claude settings read: the files and pattern
// count when the claude_settings gate allows it, or the disabled state and
// what the two deny-list guards are left with.
func claudeDenyNote(cfg config.Config, p config.Paths) string {
	if !cfg.ClaudeSettings.ReadEnabled() {
		return "disabled (claude_settings.enabled: false) — script-deny-list matches extra_patterns only," +
			" direct-deny-list has nothing to read"
	}
	files := strings.Join(p.ClaudeSettings, " + ")
	if len(cfg.ClaudeDeny) == 0 {
		return files + "  0 bash deny patterns — script-deny-list enforces nothing beyond extra_patterns," +
			" direct-deny-list nothing at all"
	}
	return fmt.Sprintf(
		"%s  %d bash deny patterns (belt config lists them)",
		files,
		len(cfg.ClaudeDeny),
	)
}

// ruleNote reports how many config rules feed the rule-driven guards — a
// rule-less git-identity or commit-guard is enabled yet checks nothing, and
// that must be visible. rm-temp needs toss-bin instead: without it on PATH
// the guard stays silent.
func ruleNote(cfg config.Config, id string) string {
	switch id {
	case guard.DirectDenyListID:
		if !cfg.ClaudeSettings.ReadEnabled() {
			return "  (claude_settings.enabled: false, no deny list to read: guard is a no-op)"
		}
		return countNote("Bash deny entries from the Claude settings", len(cfg.ClaudeDeny))
	case guard.GitIdentityID:
		return countNote("git_identity rules", len(cfg.GitIdentity))
	case guard.CommitGuardID:
		return countNote("commit_guards rules", len(cfg.CommitGuards))
	case guard.RmTempID:
		return reachabilityNote([]string{guard.TossBin}, "guard is a no-op")
	case guard.LargeReadID:
		t := cfg.Guards[guard.LargeReadID]
		return fmt.Sprintf(
			"  (large_file_lines: %d, ranged_read_share: %g, small_range_lines: %d)",
			cfg.LargeFileThreshold(), t.RangedShare(), t.SmallRange())
	case guard.MainCheckoutID:
		t := cfg.Guards[guard.MainCheckoutID]
		mode := config.ModeHint
		if t.Denies() {
			mode = config.ModeDeny
		}
		return fmt.Sprintf(
			"  (mode: %s, worktree_root: %s, worktree_commands: %d, exempt: %d repos, %d paths)",
			mode, t.WorktreeRootOrDefault(), len(t.WorktreeCommands),
			len(t.AllowRepos), len(t.ExcludePaths))
	}
	return ""
}

func countNote(what string, n int) string {
	if n == 0 {
		return fmt.Sprintf("  (no %s — guard is a no-op)", what)
	}
	return fmt.Sprintf("  (%s: %d)", what, n)
}

// printCustomGuards renders the config-registered external guards with the
// one health fact belt can check for them: whether the command resolves on
// PATH.
func printCustomGuards(w io.Writer, cfg config.Config, customs []*guard.Custom) {
	fmt.Fprintln(w, "\ncustom guards — external commands from custom_guards in the belt config:")
	if len(customs) == 0 {
		fmt.Fprintln(w, "  (none configured)")
		return
	}
	for _, c := range customs {
		cg := c.Config()
		mode := config.ModeHard
		if cg.Soft() {
			mode = config.ModeSoft
		}
		// c.Event() rather than cg.Event: the event the guard registered
		// under is what decides whether it ever runs.
		fmt.Fprintf(w, "  %-22s %-7s %-5s %-9s command: %s%s%s\n",
			c.ID(), c.Event(), mode, enabledWord(cfg.GuardEnabled(c.ID())),
			strings.Join(cg.Command, " "), matchNote(cg.Match),
			reachabilityNote(cg.Command, "guard allows with a warn event"))
	}
}

// printCustomHints renders the config-registered external hints beside the
// built-ins, each with its agent_types gate and opt-out count, plus the
// same health fact doctor checks for custom guards:
// whether the command resolves to something executable. An unreachable
// command means the hint warns and stays silent on every session, which is
// indistinguishable from a hint with nothing to say.
func printCustomHints(w io.Writer, cfg config.Config, customs []*hint.Custom) {
	fmt.Fprintln(w, "\ncustom hints — external commands from custom_hints in the belt config:")
	if len(customs) == 0 {
		fmt.Fprintln(w, "  (none configured)")
		return
	}
	for _, c := range customs {
		ch := c.Config()
		fmt.Fprintf(w, "  %-22s %-14s %-9s budget: %s  command: %s%s%s%s%s\n",
			c.ID(), c.Event(), enabledWord(cfg.HintEnabled(c.ID())), c.Timeout(),
			strings.Join(ch.Command, " "), agentTypesNote(ch.AgentTypes),
			excludeReposNote(cfg, c.ID()), skipEventNote(ch.SkipEvent),
			reachabilityNote(ch.Command, "hint stays silent with a warn event"))
	}
}

// skipEventNote marks a hint whose fires stay off the events service, so a
// quiet timeline is not read as a hint that never runs.
func skipEventNote(skip bool) string {
	if !skip {
		return ""
	}
	return "  (skip_event: fires post no event)"
}

// agentTypesNote names the subagent types a gated hint runs for, so the
// line shows why the hint stays quiet for every other spawn.
func agentTypesNote(agentTypes []string) string {
	if len(agentTypes) == 0 {
		return ""
	}
	return "  (agent_types: " + strings.Join(agentTypes, ", ") + ")"
}

// excludeReposNote counts the repos opted out of a custom hint across both
// places the list may sit, so the line matches what HintRepoExcluded reads.
func excludeReposNote(cfg config.Config, id string) string {
	n := len(cfg.CustomHints[id].ExcludeRepos) + len(cfg.Hints[id].ExcludeRepos)
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("  (exclude_repos: %d)", n)
}

func matchNote(match string) string {
	if match == "" {
		return ""
	}
	return fmt.Sprintf("  match: %q", match)
}

// reachabilityNote flags a command that cannot run: an absolute path that
// is missing or not executable, or a bare name PATH cannot resolve. The
// consequence names what the owner then does on every call, since for a
// guard that is "check nothing" and for a hint "say nothing".
func reachabilityNote(command []string, consequence string) string {
	if len(command) == 0 {
		return "  MISCONFIGURED (empty command — " + consequence + ")"
	}
	if _, err := exec.LookPath(command[0]); err != nil {
		// The LookPath error already quotes the command and says why: not
		// on PATH, missing, or not executable.
		return fmt.Sprintf("  UNREACHABLE (%v — %s)", err, consequence)
	}
	return ""
}

func enabledWord(on bool) string {
	if on {
		return "enabled"
	}
	return "DISABLED"
}

// toggleNote summarizes the non-empty knobs of a toggle, so doctor shows at a
// glance which guard carries an allowlist or exclusions.
func toggleNote(t config.Toggle) string {
	var parts []string
	if n := len(t.AllowRepos); n > 0 {
		parts = append(parts, fmt.Sprintf("allow_repos: %d", n))
	}
	if n := len(t.ExcludeRepos); n > 0 {
		parts = append(parts, fmt.Sprintf("exclude_repos: %d", n))
	}
	if n := len(t.ExcludeTools); n > 0 {
		parts = append(parts, fmt.Sprintf("exclude_tools: %d", n))
	}
	if n := len(t.ExcludePaths); n > 0 {
		parts = append(parts, fmt.Sprintf("exclude_paths: %d", n))
	}
	if n := len(t.ExtraPatterns); n > 0 {
		parts = append(parts, fmt.Sprintf("extra_patterns: %d", n))
	}
	if len(parts) == 0 {
		return ""
	}
	return "  (" + strings.Join(parts, ", ") + ")"
}
