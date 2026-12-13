// Package guard holds belt's guard implementations. A guard inspects one
// tool-call input and either allows it (nil) or denies it with a reason the
// model reads. Guards for the same event run in registration order; the first
// denial wins.
package guard

import (
	"fmt"
	"maps"
	"slices"

	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// Event names match `belt hook <event>` and the settings.json matcher they
// are registered under. They are aliases of the config constants: the config
// file names the same events for custom guards, and validating them there
// means one source for what a legal event is.
const (
	EventBash  = config.EventBash  // matcher: Bash
	EventWrite = config.EventWrite // matcher: Write|Edit
	// matcher: the MCP tools that publish to a public code host (the
	// consuming repo picks them, docs/adr/0006).
	EventExternalText = config.EventExternalText
	// matcher: Read. Not a config constant: no custom guard registers on
	// it, so the config file never names it.
	EventRead = "read"
)

// Events lists every valid guard event. CLI validation and its error text
// read from here so a new event cannot be added above and then be silently
// rejected at the command line.
func Events() []string {
	return []string{EventBash, EventWrite, EventExternalText, EventRead}
}

// Input carries the fields extracted from a PreToolUse payload.
type Input struct {
	Event    string
	Command  string // bash: the shell command about to run
	Cwd      string // bash: the session working directory
	FilePath string // write: target file
	Content  string // write: content being written (Write content / Edit new_string)
	ToolName string // external-text and bash: the tool about to run
	// ToolInput carries the tool call's input fields. For external-text,
	// every string in it is text that is about to leave the machine; for
	// bash, only the allows read it; for read, large-read reads the offset
	// and limit numbers from it.
	ToolInput map[string]any
	// Ranged and TranscriptPath describe a Read (read event, FilePath names
	// the file): whether the call named an offset or a limit, and the
	// session transcript, where large-read looks for an earlier edit of the
	// file and the lines earlier Reads of it returned. A `belt check`
	// dry-run is never ranged, and its transcript is the one --transcript
	// names, if any.
	Ranged         bool
	TranscriptPath string
	// SessionID names the Claude Code session making the call. AgentID and
	// AgentType name the subagent inside it, and are empty for a call made
	// by the main session. No built-in guard reads them: they reach custom
	// guards, and are "" in a `belt check` dry-run.
	SessionID string
	AgentID   string
	AgentType string
}

// Identity names who made a hook call: the Claude Code session and, inside
// a subagent, the agent. A field is "" when the payload did not carry it.
// It lives here because every belt package that reports identity (hook,
// hint, guard) already imports this one.
type Identity struct {
	SessionID string
	AgentID   string
	AgentType string
}

// AddTo copies the set fields into m under the hook payload's own key names
// and leaves the empty ones out. Adding only what is set keeps the keys
// additive: a consumer written before they existed sees nothing new on a
// call that carries none.
func (id Identity) AddTo(m map[string]string) {
	for _, kv := range [...][2]string{
		{"session_id", id.SessionID},
		{"agent_id", id.AgentID},
		{"agent_type", id.AgentType},
	} {
		if kv[1] != "" {
			m[kv[0]] = kv[1]
		}
	}
}

// Denial is a blocked tool call: which guard fired and why.
type Denial struct {
	Guard  string
	Reason string
}

// Reasonf builds a denial with the guard id prefixed so a block is always
// attributable to the guard that fired.
func Reasonf(id, format string, args ...any) *Denial {
	return &Denial{Guard: id, Reason: fmt.Sprintf("belt[%s]: ", id) + fmt.Sprintf(format, args...)}
}

// Guard checks one input against one rule.
type Guard interface {
	ID() string
	Event() string
	Check(in Input) *Denial
}

// All returns every registered guard, enabled or not, in registration order.
// Introspection (belt doctor) needs the disabled ones too: a guard filtered
// out of ForEvent looks identical to one that never existed. Built-in guards
// run first in fixed order; custom guards follow, alphabetical by name so
// the order is deterministic across runs.
func All(cfg config.Config) []Guard {
	guards := []Guard{
		NewGitPushMain(cfg),
		NewGitDiscard(cfg),
		NewGitIdentity(cfg),
		NewCommitGuard(cfg),
		// Before script-deny-list, so a deny-listed command run directly or
		// behind a wrapper gets this guard's ask-the-user text.
		NewDirectDenyList(cfg),
		NewScriptDenyList(cfg),
		NewWriteInternalNames(cfg),
		// One id on two events: the bash half watches git push, git commit,
		// branch and tag creation, and gh; the external-text half watches
		// the gh MCP tools (docs/adr/0008).
		NewPublishInternalNames(cfg, EventBash),
		NewPublishInternalNames(cfg, EventExternalText),
		NewRmTemp(),
		// After rm-temp, so an rm whose targets are all temp keeps rm-temp's
		// toss-bin --temp-only handover: the first denial wins.
		NewFileDiscard(cfg),
		NewLargeRead(cfg),
		// One id on two events as well: Edit and Write of a file in a main
		// checkout, and the git commands that change one.
		NewMainCheckout(cfg, EventBash),
		NewMainCheckout(cfg, EventWrite),
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.CustomGuards)) {
		guards = append(guards, NewCustom(name, cfg.CustomGuards[name]))
	}
	return guards
}

// ForEvent returns the enabled guards for an event, in fixed order.
func ForEvent(event string, cfg config.Config) []Guard {
	var out []Guard
	for _, g := range All(cfg) {
		if g.Event() == event && cfg.GuardEnabled(g.ID()) {
			out = append(out, g)
		}
	}
	return out
}

// Run checks the input against every enabled guard for its event and returns
// the first denial, or nil when all guards allow. RunClean also says whether
// the pass was clean.
func Run(in Input, cfg config.Config) *Denial {
	d, _ := RunClean(in, cfg)
	return d
}
