// Package hook adapts Claude Code hook payloads to belt's four concepts.
// PreToolUse payloads become guard inputs and guard denials become deny
// decisions; when no guard denies, an allow's approval becomes an allow
// decision. PostToolUse, SessionStart and SubagentStart payloads become
// hint inputs and hint advice becomes added context. Lifecycle payloads
// (subagents, tasks, compaction, session end, failed turns) become ledger
// entries and print nothing at all. Every entrypoint exits 0: a hook must
// not break tool calls, or steer a session, on its own bugs. A payload belt
// cannot read is denied on the guard path, like a config belt cannot read:
// no guard can check a call it cannot see (see decodePayload).
package hook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/gitloc"
	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/guard"
	"github.com/mad01/thismoon/tools/belt/internal/hint"
	"github.com/mad01/thismoon/tools/belt/internal/ledger"
)

// payload is the subset of the hook payload belt reads. ToolName, ToolInput,
// and ToolResponse are only populated on PreToolUse/PostToolUse; the session
// fields ride every hook event. The typed fields are the ones the guards
// read, and a value of another JSON type fails the decode, which denies the
// call (see decodePayload).
type payload struct {
	ToolName     string          `json:"tool_name"`
	ToolInput    map[string]any  `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
	Cwd          string          `json:"cwd"`
	// The session fields ride every event, and AgentID and AgentType every
	// event that fires inside a subagent (its tool calls included) and the
	// subagent lifecycle events; both are empty in the main session. They
	// decode leniently (see lenientString).
	SessionID      lenientString `json:"session_id"`
	TranscriptPath lenientString `json:"transcript_path"`
	AgentID        lenientString `json:"agent_id"`
	AgentType      lenientString `json:"agent_type"`
	// AgentTranscriptPath and StopHookActive ride SubagentStop: the
	// subagent's own transcript, and whether a stop hook already kept it
	// running. The subagent-stop hint and the ledger read both, so they sit
	// here rather than in recordPayload, and decode leniently
	// (docs/adr/0042).
	AgentTranscriptPath lenientString `json:"agent_transcript_path"`
	StopHookActive      lenientBool   `json:"stop_hook_active"`
}

// lenientString is a payload field that keeps a JSON string and ignores any
// other JSON value, leaving the field empty instead of failing the whole
// payload decode. Every field payload gains for something other than a
// guard decision decodes this way (docs/adr/0042).
type lenientString string

// UnmarshalJSON keeps a string value and drops anything else. It never
// returns an error: the decoder has already checked the value is valid JSON.
func (s *lenientString) UnmarshalJSON(raw []byte) error {
	var v string
	if json.Unmarshal(raw, &v) == nil {
		*s = lenientString(v)
	}
	return nil
}

// lenientBool is lenientString for a JSON bool: it keeps true or false and
// reads any other value as false.
type lenientBool bool

// UnmarshalJSON keeps a bool value and drops anything else. It never
// returns an error, for the same reason lenientString's does not.
func (b *lenientBool) UnmarshalJSON(raw []byte) error {
	var v bool
	if json.Unmarshal(raw, &v) == nil {
		*b = lenientBool(v)
	}
	return nil
}

// recordPayload is what the ledger reads from a lifecycle event: the shared
// fields plus the ones only lifecycle events carry. They live here rather
// than in payload, out of the guard decode's reach (docs/adr/0042). Each
// is set only by the events that carry it: SubagentStop the last assistant
// message (its transcript and stop_hook_active ride payload),
// TaskCompleted the task fields, TaskCompleted and
// TeammateIdle the teammate name, PermissionDenied the tool use id and a
// reason (beside the shared tool_name), Notification the message, title
// and type, PreCompact and PostCompact the trigger, SessionEnd a reason,
// StopFailure the error type and details beside last_assistant_message.
type recordPayload struct {
	payload
	LastAssistantMessage string `json:"last_assistant_message"`
	TaskID               string `json:"task_id"`
	TaskSubject          string `json:"task_subject"`
	TeammateName         string `json:"teammate_name"`
	ToolUseID            string `json:"tool_use_id"`
	Message              string `json:"message"`
	Title                string `json:"title"`
	NotificationType     string `json:"notification_type"`
	Trigger              string `json:"trigger"`
	Reason               string `json:"reason"`
	Error                string `json:"error"`
	ErrorDetails         string `json:"error_details"`
}

// Record budgets. SubagentStart holds the subagent's first turn until its
// hooks return, and SessionEnd gives all of its hooks 1.5 s in total, so
// each step of a record is bounded: placing the event in git (two git
// processes a stalled filesystem could hold) and the ledger POST, for which
// the one-second default emit budget is too generous. Together they stay
// inside SessionEnd's total.
const (
	locateBudget = time.Second
	recordBudget = 300 * time.Millisecond
)

type decision struct {
	HookSpecificOutput hookOutput `json:"hookSpecificOutput"`
}

type hookOutput struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

type adviceDecision struct {
	HookSpecificOutput adviceOutput `json:"hookSpecificOutput"`
}

type adviceOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// Load resolves belt's config for one hook invocation. It is injected so
// the caller owns where the config comes from (--config, BELT_CONFIG, the
// default path) and the hook owns what to do when it cannot be read.
type Load func() (config.Config, error)

// ConfigDenyID labels the denial a broken config produces, in the same
// belt[<id>] form the guards use.
const ConfigDenyID = "config"

// emitFunc archives one event to the events service.
type emitFunc func(ev notify.Event)

// beltEvent is an event under source belt. A guard or hint fire passes its
// kind; belt's own errors pass none, because they can fire on every hook
// call and a kind would hold each one for a week.
func beltEvent(level, kind, title, message string, tags map[string]string) notify.Event {
	return notify.Event{
		Source: "belt", Level: level, Kind: kind, Title: title, Message: message, Tags: tags,
	}
}

// runner is the guard and hint entrypoints with their effects injected: the
// config load and the event emit, so a test can see what a run would
// archive (notify posts nothing under go test).
type runner struct {
	load Load
	emit emitFunc
	// agent is the hint entrypoint's --agent value, copied into hint.Input.
	// The guards never read it.
	agent string
}

// Run reads a payload from r, runs the guards for event, and writes a deny
// decision to w when one fires. When none fires, an enabled allow may write
// an allow decision instead. It never returns an error: the decision is the
// only output, and it travels as data.
//
// Two failures deny before any guard runs, because a guard that cannot see
// its input or its rules would allow while reporting nothing at all. A
// payload belt cannot read (not a JSON object, or a field the guards read
// arriving with the wrong JSON type, see decodePayload) denies with
// belt[payload]. A config belt cannot read denies with belt[config]: every
// guard's rules live in that file, so continuing would run
// write-internal-names with no names and the commit guards with no rules
// (docs/adr/0010). Both denies are loud on purpose: a wedged session with
// a clear reason beats a session that quietly stopped being guarded.
func Run(event string, load Load, r io.Reader, w io.Writer) {
	runner{load: load, emit: notify.EmitSync}.guards(event, r, w)
}

func (rn runner) guards(event string, r io.Reader, w io.Writer) {
	p, err := decodePayload(r, guardInputFields[event])
	if err != nil {
		d := payloadDenial(err)
		rn.emit(beltEvent(
			"warn",
			"",
			"blocked a tool call (unreadable payload)",
			d.Reason,
			withSession(map[string]string{
				"guard": d.Guard, "event": event, decodeErrorTag: err.Error(),
			}, p),
		))
		writeDeny(w, d)
		return
	}
	cfg, err := rn.load()
	if err != nil {
		d := configDenial(err)
		rn.emit(beltEvent(
			"error",
			"",
			"blocked every tool call (unreadable config)",
			d.Reason,
			withSession(map[string]string{"guard": d.Guard, "event": event}, p),
		))
		writeDeny(w, d)
		return
	}
	in := toInput(event, p)
	d, clean, advice := guard.RunAdvised(in, cfg)
	if d == nil {
		if len(advice) > 0 {
			rn.adviseGuarded(event, p, advice, w)
			return
		}
		// The allows run only here, once every guard passed cleanly and none
		// gave advice. A deny always wins, and an approval posts no event
		// (docs/adr/0032).
		if !clean {
			return
		}
		if a := guard.Approve(in, cfg); a != nil {
			writeAllow(w, a)
		}
		return
	}
	rn.emit(beltEvent(
		"warn",
		guard.KindDenied,
		fmt.Sprintf("blocked %s (%s)", p.ToolName, d.Guard),
		d.Reason,
		withSession(map[string]string{"guard": d.Guard, "event": event}, p),
	))
	writeDeny(w, d)
}

// adviseGuarded lets a call through with the advice guards in hint mode
// gave: no permission decision, so Claude Code's own permission check still
// runs, and the advice as PreToolUse additionalContext, which the model
// reads beside the call's result. Each piece is archived as a hint fire is.
func (rn runner) adviseGuarded(event string, p payload, advice []guard.Advice, w io.Writer) {
	texts := make([]string, 0, len(advice))
	for _, a := range advice {
		rn.emit(beltEvent(
			"info",
			guard.KindAdvised,
			hintTitle(p.ToolName, a.Guard),
			a.Text,
			withSession(map[string]string{"guard": a.Guard, "event": event}, p),
		))
		texts = append(texts, a.Text)
	}
	_ = json.NewEncoder(w).Encode(adviceDecision{
		HookSpecificOutput: adviceOutput{
			HookEventName:     "PreToolUse",
			AdditionalContext: strings.Join(texts, "\n\n"),
		},
	})
}

// withSession adds who made the call to an event's tags: the session id
// and, inside a subagent, the agent id and type. Empty values stay off, so
// a main-session event gains only session_id.
func withSession(tags map[string]string, p payload) map[string]string {
	p.identity().AddTo(tags)
	return tags
}

// hintTitle names a hint fire on the events timeline: the tool call it
// advised on, when there was one. Start events carry no tool.
func hintTitle(tool, hintID string) string {
	if tool == "" {
		return fmt.Sprintf("hinted (%s)", hintID)
	}
	return fmt.Sprintf("hinted %s (%s)", tool, hintID)
}

// identity is who made the call this payload describes.
func (p payload) identity() guard.Identity {
	return guard.Identity{
		SessionID: string(p.SessionID),
		AgentID:   string(p.AgentID),
		AgentType: string(p.AgentType),
	}
}

// writeDeny emits the deny decision. It travels in the JSON with exit 0: a
// non-zero exit is a hook error, which Claude Code reports and then lets the
// tool call through.
func writeDeny(w io.Writer, d *guard.Denial) {
	_ = json.NewEncoder(w).Encode(decision{
		HookSpecificOutput: hookOutput{
			HookEventName:            "PreToolUse",
			PermissionDecision:       "deny",
			PermissionDecisionReason: d.Reason,
		},
	})
}

// writeAllow emits an allow decision, in the same envelope as a deny. Per
// the Claude Code hooks documentation, a hook allow skips the permission
// prompt and does not override a settings deny or ask rule.
func writeAllow(w io.Writer, a *guard.Approval) {
	_ = json.NewEncoder(w).Encode(decision{
		HookSpecificOutput: hookOutput{
			HookEventName:            "PreToolUse",
			PermissionDecision:       "allow",
			PermissionDecisionReason: a.Reason,
		},
	})
}

// configDenial explains a config belt could not load, naming the file (the
// wrapped error carries the path) and the two ways out.
func configDenial(err error) *guard.Denial {
	return guard.Reasonf(
		ConfigDenyID,
		"belt cannot read its config, so every guarded tool call is blocked until it is fixed: %v. "+
			"Run `belt doctor` to see what belt resolved, then fix the file (or move it aside to fall back to the defaults).",
		err,
	)
}

// RunHint reads a hook payload from r, runs the hints for event, and writes
// any advice as additionalContext. Silence is the common case: when no hint
// fires, nothing is written at all, so the model sees no extra context. Most
// hint events ride PostToolUse; the start events ride SessionStart and
// SubagentStart, and the emitted hookEventName must match the hook that
// invoked belt or Claude Code drops the output (see hintAdviceByEvent).
//
// A payload belt cannot read (see decodePayload) runs no hint and writes
// nothing: a hint has no denial path (docs/adr/0008), and the tool call it
// would advise on has already run. It leaves a warn event naming the decode
// error instead, so the silence is visible on the timeline.
//
// agent is the --agent value the settings entry passes ("" without one).
// It reaches the hints as hint.Input.Agent; belt never infers it.
func RunHint(event, agent string, load Load, r io.Reader, w io.Writer) {
	runner{load: load, emit: notify.EmitSync, agent: agent}.hints(event, r, w)
}

func (rn runner) hints(event string, r io.Reader, w io.Writer) {
	holdsStop := hintAdviceFor(event).holdsStop
	if holdsStop {
		defer rn.recoverHint(event)
	}
	p, err := decodePayload(r, hintInputFields[event])
	if err != nil {
		rn.emit(beltEvent(
			"warn",
			"",
			"skipped the hints (unreadable payload)",
			"belt could not read the hook payload, so no hint ran: "+err.Error(),
			withSession(map[string]string{"event": event, decodeErrorTag: err.Error()}, p),
		))
		return
	}
	cfg, err := rn.load()
	if err != nil {
		if holdsStop {
			// Advice here keeps the agent running, so the config notice
			// would hold every subagent at every stop. The guards already
			// deny every tool call with the reason; this event stays quiet.
			rn.emit(beltEvent("warn", "", "skipped the hints (unreadable config)", err.Error(),
				withSession(map[string]string{"event": event}, p)))
			return
		}
		// A hint has no denial path, so a broken config travels as advice:
		// the guards are already blocking every tool call, and this says why
		// on the events (a read or a session start) they never see.
		writeAdvice(w, event, configDenial(err).Reason)
		return
	}
	in := toHintInput(event, p)
	in.Agent = rn.agent
	advice := hint.Run(in, cfg)
	text := hint.Render(advice)
	if text == "" {
		return
	}
	for _, a := range advice {
		if a.SkipEvent {
			continue
		}
		rn.emit(beltEvent(
			"info",
			hint.KindFired,
			hintTitle(p.ToolName, a.Hint),
			a.Text,
			withSession(map[string]string{"hint": a.Hint, "event": event}, p),
		))
	}
	writeAdvice(w, event, text)
}

// recoverHint swallows a panic on an event whose exit code steers the
// agent: an escaped panic exits 2 with a stack trace on stderr, which
// SubagentStop reads as "keep running" and hands to the model. The hints
// fail open instead and leave an error event. It is deferred directly, so
// its recover sees the panic; a second panic from the emit is dropped too.
func (rn runner) recoverHint(event string) {
	v := recover()
	if v == nil {
		return
	}
	defer func() { _ = recover() }()
	rn.emit(
		beltEvent(
			"error",
			"",
			"belt hint failed",
			fmt.Sprint(v),
			map[string]string{"event": event},
		),
	)
}

// RunRecord reads a lifecycle hook payload from r and records the event to
// the events ledger. It takes no writer, so the record path prints nothing
// and fails nothing (docs/adr/0024). The config decides only whether and
// where entries post (ledger.enabled, ledger.source) and which model and
// effort a subagent-start entry carries (ledger.agent_types); a broken
// config file records with the defaults. A missing or unreadable payload
// is still recorded, at warn level, from whatever fields arrived. That
// entry is the warn event for the payload: the record path can neither
// deny nor print, and with ledger.enabled false it posts nothing at all, a
// payload warning included. The session and agent fields
// decode leniently here too (recordPayload embeds payload), so a mistyped
// session_id or transcript_path is dropped silently and the entry stays at
// info with no warning.
func RunRecord(event string, load Load, r io.Reader) {
	newRecorder(load).run(event, r)
}

// entrypointEnv is the variable Claude Code sets for its hooks to say how
// the agent was started: "cli" for an interactive terminal session,
// "sdk-cli" for `claude -p`.
const entrypointEnv = "CLAUDE_CODE_ENTRYPOINT"

// newRecorder is the record path with its real effects: the git lookup in
// buildEntry, the ledger POST, and the entrypoint read from the environment.
func newRecorder(load Load) recorder {
	return recorder{
		load:       load,
		build:      buildEntry,
		emit:       postEntry,
		entrypoint: os.Getenv(entrypointEnv),
	}
}

// recordEnv is what a record knows beside its payload: ledger.agent_types
// from the config in effect, and the entrypoint the hook's environment
// names.
type recordEnv struct {
	declared   config.AgentTypes
	entrypoint string
}

// entryBuilder turns a decoded lifecycle payload into its ledger entry.
type entryBuilder func(event string, p recordPayload, decodeErr error, env recordEnv) notify.Event

// recorder is the record path with its effects injected, so a test can see
// the entry that would post, and prove a panic is swallowed. entrypoint is
// read once at the edge (newRecorder); a test sets it directly.
type recorder struct {
	load       Load
	build      entryBuilder
	emit       func(notify.Event)
	entrypoint string
}

// configTag marks an entry recorded with the defaults because the config
// could not be read, so the fallback is visible in the timeline.
const configTag = "config"

// run records one event. Its deferred recover is what makes "prints
// nothing, exits 0" hold for bugs too: an escaped panic exits 2 with a
// stack trace on stderr, which blocks TaskCompleted, TeammateIdle,
// PreCompact and SubagentStop and hands the trace to the model
// (docs/adr/0024). The panic report follows the ledger settings once the
// config has loaded, so a disabled ledger posts nothing at all; before that
// it uses the defaults.
func (rc recorder) run(event string, r io.Reader) {
	var settings config.Ledger // the defaults until the config loads
	defer func() {
		if v := recover(); v != nil && settings.On() {
			rc.reportPanic(event, settings.SourceName(), v)
		}
	}()
	cfg, cfgErr := rc.load() // on error cfg holds the defaults: record anyway
	settings = cfg.Ledger
	if !settings.On() {
		// Read the payload anyway: a producer still writing a large one
		// (a long final message on SubagentStop) would fail on a closed pipe.
		_, _ = io.Copy(io.Discard, r)
		return
	}
	var p recordPayload
	decodeErr := json.NewDecoder(r).Decode(&p)
	ev := rc.build(event, p, decodeErr, recordEnv{
		declared:   settings.AgentTypes,
		entrypoint: rc.entrypoint,
	})
	ev.Source = settings.SourceName()
	if cfgErr != nil {
		if ev.Tags == nil {
			ev.Tags = map[string]string{}
		}
		ev.Tags[configTag] = "unreadable, recorded with the defaults"
	}
	rc.emit(ev)
}

func postEntry(ev notify.Event) {
	notify.EmitSyncWithin(recordBudget, ev)
}

// buildEntry places the event's working directory in git, under
// locateBudget, and builds the entry.
func buildEntry(event string, p recordPayload, decodeErr error, env recordEnv) notify.Event {
	in := toLedgerInput(p)
	in.Entrypoint = env.entrypoint
	if decodeErr != nil {
		in.PayloadError = decodeErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), locateBudget)
	defer cancel()
	return ledger.Build(event, in, gitloc.LocationAt(ctx, p.Cwd), env.declared)
}

// reportPanic records a swallowed panic under source, so a broken record
// path shows in the timeline instead of as missing entries. It recovers on
// its own account: a second panic from the emit is dropped as well.
func (rc recorder) reportPanic(event, source string, v any) {
	defer func() { _ = recover() }()
	rc.emit(notify.Event{
		Source:  source,
		Level:   "error",
		Title:   "belt record failed",
		Message: fmt.Sprint(v),
		Tags:    map[string]string{"event": event},
	})
}

func toLedgerInput(p recordPayload) ledger.Input {
	return ledger.Input{
		SessionID:            string(p.SessionID),
		TranscriptPath:       string(p.TranscriptPath),
		Cwd:                  p.Cwd,
		AgentID:              string(p.AgentID),
		AgentType:            string(p.AgentType),
		AgentTranscriptPath:  string(p.AgentTranscriptPath),
		LastAssistantMessage: p.LastAssistantMessage,
		StopHookActive:       bool(p.StopHookActive),
		TaskID:               p.TaskID,
		TaskSubject:          p.TaskSubject,
		TeammateName:         p.TeammateName,
		ToolName:             p.ToolName,
		ToolUseID:            p.ToolUseID,
		Reason:               p.Reason,
		NotificationType:     p.NotificationType,
		NotificationTitle:    p.Title,
		NotificationMessage:  p.Message,
		Trigger:              p.Trigger,
		Error:                p.Error,
		ErrorDetails:         p.ErrorDetails,
	}
}

// writeAdvice emits advice in the form the invoking hook event accepts.
func writeAdvice(w io.Writer, event, text string) {
	_ = json.NewEncoder(w).Encode(adviceDecision{
		HookSpecificOutput: adviceOutput{
			HookEventName:     hintAdviceFor(event).hookEvent,
			AdditionalContext: text,
		},
	})
}

// hintAdvice is how one hint event's advice must travel: the Claude Code
// hook the event is registered under, whose name the JSON envelope has to
// carry or Claude Code drops the output. holdsStop marks a hook where any
// output keeps the agent running and exit 2 does the same: only a hint's
// own advice may be written there, and a panic must not escape.
type hintAdvice struct {
	hookEvent string
	holdsStop bool
}

// hintAdviceByEvent lists the hint events that do not ride PostToolUse.
var hintAdviceByEvent = map[string]hintAdvice{
	hint.EventSessionStart:  {hookEvent: "SessionStart"},
	hint.EventSubagentStart: {hookEvent: "SubagentStart"},
	hint.EventSubagentStop:  {hookEvent: "SubagentStop", holdsStop: true},
}

// hintAdviceFor maps a hint event to how its advice travels; every event
// not in the table rides PostToolUse.
func hintAdviceFor(event string) hintAdvice {
	if out, ok := hintAdviceByEvent[event]; ok {
		return out
	}
	return hintAdvice{hookEvent: "PostToolUse"}
}

// toHintInput maps a hint payload onto the shared hint input. A bash
// command carries only what it ran; a read (Read or csl_read) carries the
// file, whether it asked for a range, and the file's line count from the
// response; an external-text call is identified by the tool that made it.
// A start event carries only the session fields every event has, and
// subagent-stop adds the subagent's transcript and stop_hook_active.
func toHintInput(event string, p payload) hint.Input {
	in := hint.Input{
		Event:               event,
		Cwd:                 p.Cwd,
		SessionID:           string(p.SessionID),
		TranscriptPath:      string(p.TranscriptPath),
		AgentID:             string(p.AgentID),
		AgentType:           string(p.AgentType),
		AgentTranscriptPath: string(p.AgentTranscriptPath),
		StopHookActive:      bool(p.StopHookActive),
	}
	switch event {
	case hint.EventBash:
		if s, ok := p.ToolInput["command"].(string); ok {
			in.Command = s
		}
	case hint.EventRead:
		readHintInput(&in, p)
	case hint.EventExternalText:
		in.ToolName = p.ToolName
		in.ToolInput = p.ToolInput
	}
	return in
}

// readHintInput fills in what a read carries. A Read names its file in
// tool_input and its line count in the response. A csl_read names its
// repo as a regex in tool_input, so the file and the line count both come
// from the response. Any non-null offset or limit counts as a range, a
// mistyped one included: reading it as ranged keeps the hint quiet, not
// wrong. csl_read's start_line and end_line follow the same rule, except
// that csl reads a 0 as omitted, so a 0 counts as no range.
func readHintInput(in *hint.Input, p payload) {
	if hint.IsCSLRead(p.ToolName) {
		in.CSLFile, in.TotalLines = hint.CSLReadFile(p.ToolResponse)
		in.Ranged = rangeBound(p.ToolInput["start_line"]) || rangeBound(p.ToolInput["end_line"])
		return
	}
	if s, ok := p.ToolInput["file_path"].(string); ok {
		in.FilePath = s
	}
	in.Ranged = p.ToolInput["offset"] != nil || p.ToolInput["limit"] != nil
	in.TotalLines = hint.ReadTotalLines(p.ToolResponse)
}

// rangeBound reports whether a csl_read start_line or end_line value names
// a bound: anything but null and the number 0.
func rangeBound(v any) bool {
	n, isNumber := v.(float64)
	return v != nil && (!isNumber || n != 0)
}

// toInput maps tool-specific payload fields onto the shared guard input.
// Write carries `content`; Edit carries `new_string` — the new text is what
// can leak, so that is what gets scanned. An external-text call carries its
// whole input: the guard decides which fields are text.
func toInput(event string, p payload) guard.Input {
	in := guard.Input{
		Event:     event,
		Cwd:       p.Cwd,
		SessionID: string(p.SessionID),
		AgentID:   string(p.AgentID),
		AgentType: string(p.AgentType),
	}
	str := func(key string) string {
		s, _ := p.ToolInput[key].(string)
		return s
	}
	switch event {
	case guard.EventBash:
		in.Command = str("command")
		// The allows read the tool and its whole input: an approval is for
		// a Bash call that runs sandboxed in the foreground (guard.Approve).
		in.ToolName = p.ToolName
		in.ToolInput = p.ToolInput
	case guard.EventWrite:
		in.FilePath = str("file_path")
		in.Content = str("content")
		if in.Content == "" {
			in.Content = str("new_string")
		}
	case guard.EventExternalText:
		in.ToolName = p.ToolName
		in.ToolInput = p.ToolInput
	case guard.EventRead:
		// offset and limit are JSON numbers; any non-null one names a range,
		// the rule the read hint follows (readHintInput). large-read reads
		// their values from ToolInput (docs/adr/0042).
		in.FilePath = str("file_path")
		in.Ranged = p.ToolInput["offset"] != nil || p.ToolInput["limit"] != nil
		in.TranscriptPath = string(p.TranscriptPath)
		in.ToolInput = p.ToolInput
	}
	return in
}
