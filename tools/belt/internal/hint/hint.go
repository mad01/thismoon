// Package hint holds belt's advisory hints. A hint inspects one tool call
// after it ran and either says nothing (nil) or returns text the model reads
// alongside the tool result. Hints never block: there is no denial path in
// the interface, so an over-eager hint costs context and nothing else. Guards
// (internal/guard) are the blocking half of belt; see docs/adr/0008.
package hint

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// Event names match `belt hint <event>` and the hook matcher they are
// registered under. Bash, read, and external-text run on PostToolUse;
// session-start runs on SessionStart, where there is no tool call — the input
// carries only the session's cwd and id. subagent-start runs on
// SubagentStart, before a subagent's first prompt; its input adds the
// agent's id and type, and its advice lands in the subagent's context, not
// the parent's. The two start events alias the config constants because the config
// file names them (custom_hints.<name>.event) and validates them there: one
// source for what a legal custom-hint event is. subagent-stop runs on
// SubagentStop, when a subagent ends its turn; any advice there keeps the
// subagent running for one more turn, which is what subagent-silent is for
// (docs/adr/0008). No custom hint runs on it.
const (
	EventBash          = "bash"                        // matcher: Bash
	EventRead          = "read"                        // matcher: Read|mcp__csl__csl_read
	EventSessionStart  = config.HintEventSessionStart  // hook: SessionStart
	EventSubagentStart = config.HintEventSubagentStart // hook: SubagentStart
	EventSubagentStop  = "subagent-stop"               // hook: SubagentStop
	// matcher: the MCP tools that write human-read text off this machine.
	// Which tools those are is consuming-repo wiring (docs/adr/0006); belt
	// only drops the read-only calls a broad matcher would sweep in.
	EventExternalText = "external-text"
)

// Events lists every valid hint event. CLI validation and its error text read
// from here so a new event cannot be added to the constants above and then be
// silently rejected at the command line.
func Events() []string {
	return []string{
		EventBash, EventRead, EventSessionStart, EventSubagentStart, EventSubagentStop,
		EventExternalText,
	}
}

// Input carries the fields extracted from a hook payload.
type Input struct {
	Event          string
	Command        string // bash: the shell command that ran
	Cwd            string // the session working directory
	SessionID      string // used to suppress repeat advice within one session
	TranscriptPath string // external-text, custom hints: the session transcript JSONL on disk
	ToolName       string // external-text: the tool call that just ran
	// ToolInput carries the external-text tool call's input fields, so the
	// nudge can name the exact text that was published.
	ToolInput map[string]any
	// FilePath, Ranged and TotalLines describe a Read: the file asked for,
	// whether the call named an offset or a limit, and the whole file's line
	// count from the response (0 when the response did not carry one in a
	// known shape).
	FilePath   string
	Ranged     bool
	TotalLines int
	// CSLFile names the file a csl_read returned, taken from the response
	// because the call's repo input is a regex. It is zero for a Read. On a
	// csl_read, Ranged says whether the call named a start_line or an
	// end_line, and TotalLines is the count the response states.
	CSLFile CSLFile
	// AgentID and AgentType name the subagent the hook fired in, and are
	// empty in the main session. read-size keys its dedupe on AgentID;
	// otherwise they reach custom hints.
	AgentID   string
	AgentType string
	// AgentTranscriptPath and StopHookActive ride SubagentStop: the
	// subagent's own transcript, and whether a stop hook already kept the
	// subagent running in this stop chain. subagent-silent reads both.
	AgentTranscriptPath string
	StopHookActive      bool
	// Agent is the --agent value the entrypoint was given: the agent the
	// hook runs for, as its settings entry names it (AgentClaudeCode). It
	// is empty without the flag, and it is not the subagent (AgentID,
	// AgentType). agent-memory reads it.
	Agent string
}

// Advice is one hint's output: which hint spoke and what it said.
type Advice struct {
	Hint string
	Text string
	// SkipEvent keeps this advice off the events service. It is for context
	// a hint injects on every start, which carries no signal about the
	// session and would push guard history out of the events cap.
	SkipEvent bool
}

// KindFired is the events-service kind on a hint fire, so a feed reader can
// start on it. A custom hint that fails stays silent and posts its warning
// with no kind: that is belt's own error, not a fire.
const KindFired = "belt.hint.fired"

// Hint checks one tool call and optionally advises. Returning nil is the
// common case and must stay cheap — a hint runs on every matching tool call.
type Hint interface {
	ID() string
	Event() string
	Check(in Input) *Advice
}

// All returns every registered hint, enabled or not, in registration order.
// Introspection (belt doctor) needs the disabled ones too. Built-in hints
// come first in fixed order; custom hints follow, alphabetical by name so
// the order is deterministic across runs.
func All(cfg config.Config) []Hint {
	hints := []Hint{
		NewAgentMemory(cfg),
		NewCommitPolicy(cfg),
		NewLintPolicy(cfg),
		NewMoondbInflight(cfg),
		NewHumanizer(cfg),
		// One id on two events: MCP publishing calls and gh publishing
		// commands (docs/adr/0008).
		NewEmDash(cfg, EventExternalText),
		NewEmDash(cfg, EventBash),
		NewPreferCSL(cfg),
		NewReadSize(cfg),
		NewSubagentSilent(),
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.CustomHints)) {
		hints = append(hints, NewCustom(name, cfg))
	}
	return hints
}

// ForEvent returns the enabled hints for an event, in fixed order.
func ForEvent(event string, cfg config.Config) []Hint {
	var out []Hint
	for _, h := range All(cfg) {
		if h.Event() == event && cfg.HintEnabled(h.ID()) {
			out = append(out, h)
		}
	}
	return out
}

// Run collects advice from every enabled hint for the input's event. Unlike
// guards, where the first denial wins, every hint gets to speak: they advise
// on different things and suppressing the second because the first fired
// would drop information for no benefit.
func Run(in Input, cfg config.Config) []Advice {
	var out []Advice
	for _, h := range ForEvent(in.Event, cfg) {
		if a := h.Check(in); a != nil {
			out = append(out, *a)
		}
	}
	return out
}

// hintLinePrefix starts the line Render writes for each hint, belt[<id>]:.
const hintLinePrefix = "belt["

// quotedLinePrefix goes in front of a line of a hint's text that would
// otherwise read as a hint line of its own.
const quotedLinePrefix = "> "

// Render joins advice into the single block that goes into
// hookSpecificOutput.additionalContext. Returns "" when there is nothing to
// say, which the caller treats as "emit no JSON at all". Each hint's text
// goes through quoteHintLines, so only Render starts a hint line.
func Render(advice []Advice) string {
	if len(advice) == 0 {
		return ""
	}
	var b strings.Builder
	for i, a := range advice {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(hintLinePrefix)
		b.WriteString(a.Hint)
		b.WriteString("]: ")
		b.WriteString(quoteHintLines(a.Text))
	}
	return b.String()
}

// quoteHintLines puts quotedLinePrefix in front of each line of a hint's
// text, after its first, that reads as a hint line: one that starts with
// belt[, in any case, once white space, control and format characters are
// skipped. Agents read such a line as a directive from the user's own
// tooling, and a hint's text can carry what a repo or checkout controls (a
// file name, a repo's message, a custom hint's output), so that text must
// not start one (docs/adr/0012). The quoted line keeps every byte, so the
// reader still sees what the text said. Text with no such line, which is
// every hint's own wording, comes back as it was.
func quoteHintLines(text string) string {
	var b strings.Builder
	done := 0 // text[:done] is in b
	for i, r := range text {
		if !isLineBreak(r) {
			continue
		}
		start := i + utf8.RuneLen(r)
		if !readsAsHintLine(text[start:]) {
			continue
		}
		b.WriteString(text[done:start])
		b.WriteString(quotedLinePrefix)
		done = start
	}
	if done == 0 {
		return text
	}
	b.WriteString(text[done:])
	return b.String()
}

// readsAsHintLine reports whether the line at the start of rest reads as a
// hint line. It skips every leading rune that is not a visible ASCII
// character, not only white space and control and format characters: many
// other runes show as nothing (Hangul fillers, combining marks, the braille
// blank), and quoting a line too often costs nothing.
// The leading runes it skips never include a line break, so an empty line
// is judged on its own and not by the line after it.
func readsAsHintLine(rest string) bool {
	rest = strings.TrimLeftFunc(rest, func(r rune) bool {
		return !isLineBreak(r) && (r <= ' ' || r > '~')
	})
	return len(rest) >= len(hintLinePrefix) &&
		strings.EqualFold(rest[:len(hintLinePrefix)], hintLinePrefix)
}

// isLineBreak reports whether r ends a line for a reader of the block: \n,
// and every other rune Python's str.splitlines splits at (\r, \v, \f, the
// file, group and record separators, U+0085, U+2028 and U+2029), since a
// terminal or a model can show any of them as a new line.
func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

// printablePath prints a path as it is, or quoted as Go quotes a string
// when it holds a character that is not printable: a line break, a control
// or format character, a space other than U+0020. A file or directory name
// can hold any of them, and a hint names a path on a line of its own.
// Quoting keeps the exact name, so the reader can still tell which file is
// meant, where folding would turn "a\nb" into the name of another file,
// "a b".
func printablePath(p string) string {
	if !printable(p) {
		return strconv.Quote(p)
	}
	return p
}

// printable reports whether every rune in s is printable (unicode.IsPrint).
func printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}
