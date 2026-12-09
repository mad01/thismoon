package hint

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// SubagentSilentID identifies the subagent-silent hint.
const SubagentSilentID = "subagent-silent"

// SubagentSilent catches a subagent that ends its turn while a background
// command it started is still running. Claude Code wakes nobody when that
// command ends after the turn, so a "I'll report once it finishes" is a
// promise nothing keeps: the parent waits for a report that never comes,
// and a failed test run goes unseen. On SubagentStop any additionalContext
// keeps the subagent running for one more turn, so this hint's advice is
// the refusal: it names the commands and asks for a foreground wait and the
// report as the last message.
//
// It is a hint about lost work, not a safety guard, so it fails open on
// everything: a missing, unreadable or oversized transcript, or one it
// cannot parse, is silence, and a subagent is never held on belt's own
// trouble. It speaks at most once per stop chain (never when
// stop_hook_active says a stop hook already kept the subagent running) and
// at most once per background command per subagent (the seen store), so it
// cannot loop.
type SubagentSilent struct{}

func NewSubagentSilent() *SubagentSilent { return &SubagentSilent{} }

func (*SubagentSilent) ID() string    { return SubagentSilentID }
func (*SubagentSilent) Event() string { return EventSubagentStop }

// Check reads the subagent's own transcript for background commands that
// have no end recorded, and advises when one is still running.
func (h *SubagentSilent) Check(in Input) *Advice {
	if in.StopHookActive || in.AgentTranscriptPath == "" {
		return nil
	}
	running, err := runningBackgroundTasks(in.AgentTranscriptPath)
	if err != nil {
		return nil // fail open: a transcript belt cannot read never holds a subagent
	}
	running = h.unannounced(in, running)
	if len(running) == 0 {
		return nil
	}
	return &Advice{Hint: h.ID(), Text: subagentSilentAdvice(running)}
}

// unannounced drops the commands this hint already named for this subagent
// and records the rest, so a subagent that ignores the advice can still
// stop the second time. Without a session id there is no store, and
// stop_hook_active alone bounds the hint to once per stop chain.
func (h *SubagentSilent) unannounced(in Input, running []backgroundTask) []backgroundTask {
	path := seen.path(in.SessionID)
	if path == "" {
		return running
	}
	marked := seen.load(path)
	var out []backgroundTask
	var ids []string
	for _, t := range running {
		id := h.ID() + ":" + in.AgentID + ":" + t.ID
		if marked[id] {
			continue
		}
		out = append(out, t)
		ids = append(ids, id)
	}
	if len(ids) > 0 {
		seen.record(path, ids)
	}
	return out
}

// subagentSilentListed caps how many commands the advice names; the rest
// are counted.
const subagentSilentListed = 3

// subagentSilentDescription caps one command's description in the advice.
const subagentSilentDescription = 120

// subagentSilentAdvice names the running commands and the way out.
func subagentSilentAdvice(running []backgroundTask) string {
	var b strings.Builder
	if len(running) == 1 {
		b.WriteString(
			"this subagent is ending its turn while a background command it started is still running: ",
		)
	} else {
		fmt.Fprintf(&b, "this subagent is ending its turn while %d background commands it started are still running: ",
			len(running))
	}
	for i, t := range running {
		if i == subagentSilentListed {
			fmt.Fprintf(&b, ", and %d more", len(running)-i)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("`" + t.ID + "`")
		if t.Description != "" {
			b.WriteString(" (" + truncateRunes(t.Description, subagentSilentDescription) + ")")
		}
	}
	b.WriteString(". Nothing wakes a subagent when a background command ends after its turn, " +
		"so a report promised for later never arrives and the parent waits on it. " +
		"Wait for the command in the foreground now (run it again in the foreground if needed), " +
		"then send the report as your last message. This reminder fires once per command.")
	return b.String()
}

// backgroundTask is one background command a transcript shows started:
// its task id and the description its Bash call gave.
type backgroundTask struct {
	ID          string
	Description string
}

// maxTranscriptBytes bounds the transcript read. A SubagentStop hook holds
// the subagent's stop until it returns, so a transcript past this size is
// skipped (silence) rather than read.
const maxTranscriptBytes = 64 << 20

// errTranscriptTooLarge is the fail-open reason for a transcript past
// maxTranscriptBytes.
var errTranscriptTooLarge = errors.New("transcript too large")

// runningBackgroundTasks reads a session transcript (JSONL) and returns the
// background commands it shows started that have no end recorded, in the
// order they started. The signals are the ones Claude Code writes:
//
//   - start: a tool result whose toolUseResult carries a backgroundTaskId,
//     for a Bash call made with run_in_background and for one moved to the
//     background when it ran past its timeout;
//   - end: a <task-notification> naming the task id, in whatever entry
//     carries it (a user message, a queued_command attachment, a queue
//     operation), or a TaskStop (KillShell before it) call on the id whose
//     result is not an error.
//
// A line that does not decode is skipped. Any read error, and a transcript
// past maxTranscriptBytes, returns an error, which the caller reads as
// silence.
func runningBackgroundTasks(path string) ([]backgroundTask, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var s transcriptScan
	s.init()
	r := bufio.NewReader(io.LimitReader(f, maxTranscriptBytes+1))
	read := 0
	for {
		line, err := r.ReadBytes('\n')
		read += len(line)
		if read > maxTranscriptBytes {
			return nil, errTranscriptTooLarge
		}
		s.line(line)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return s.running(), nil
}

// transcriptScan collects, line by line, what runningBackgroundTasks
// needs: the Bash calls' descriptions and the stop calls by tool use id,
// the tasks started in order, and the tasks that ended.
type transcriptScan struct {
	descriptions map[string]string // Bash tool use id -> description
	stopCalls    map[string]string // TaskStop tool use id -> task id
	started      []backgroundTask
	ended        map[string]bool
}

func (s *transcriptScan) init() {
	s.descriptions = map[string]string{}
	s.stopCalls = map[string]string{}
	s.ended = map[string]bool{}
}

// transcriptMarkers are the byte strings a line must hold to matter: a
// tool call or result, a background start, or a task notification. A line
// with none is skipped before it is decoded.
var transcriptMarkers = [][]byte{
	[]byte(`"tool_use"`), []byte(`"tool_result"`), []byte(`backgroundTaskId`), []byte(`<task-id>`),
}

// transcriptEntry is the part of one transcript line the scan reads. Every
// field but type is raw, so an entry of an unexpected shape costs only
// that field, not the line.
type transcriptEntry struct {
	Type          string          `json:"type"`
	Message       json.RawMessage `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	Attachment    json.RawMessage `json:"attachment"`
	Content       json.RawMessage `json:"content"`
}

// contentBlock is one block of a message's content array.
type contentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     map[string]any `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	IsError   bool           `json:"is_error"`
}

func (s *transcriptScan) line(raw []byte) {
	if !containsAny(raw, transcriptMarkers) {
		return
	}
	var e transcriptEntry
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	role, text, blocks := messageContent(e.Message)
	if e.Type == "assistant" || role == "assistant" {
		// The model's own words never end a task, even when they quote a
		// notification; only its tool calls count.
		s.calls(blocks)
		return
	}
	s.results(e.ToolUseResult, blocks)
	for _, t := range []string{text, attachmentPrompt(e.Attachment), rawString(e.Content)} {
		s.notified(t)
	}
	for _, b := range blocks {
		if b.Type == "text" {
			s.notified(b.Text)
		}
	}
}

// calls records what an assistant message's tool calls say: a Bash call's
// description, and the task a TaskStop or KillShell call stops.
func (s *transcriptScan) calls(blocks []contentBlock) {
	for _, b := range blocks {
		if b.Type != "tool_use" {
			continue
		}
		switch b.Name {
		case "Bash":
			s.descriptions[b.ID] = bashDescription(b.Input)
		case "TaskStop", "KillShell":
			for _, key := range []string{"task_id", "shell_id"} {
				if id, ok := b.Input[key].(string); ok && taskIDPattern.MatchString(id) {
					s.stopCalls[b.ID] = id
					break
				}
			}
		}
	}
}

// results records a stop call's successful result, and a background start:
// the toolUseResult a tool result line carries, described by the Bash call
// it answers.
func (s *transcriptScan) results(toolUseResult json.RawMessage, blocks []contentBlock) {
	toolUseID := ""
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		toolUseID = b.ToolUseID
		if id, ok := s.stopCalls[b.ToolUseID]; ok && !b.IsError {
			s.ended[id] = true
		}
	}
	var res struct {
		BackgroundTaskID string `json:"backgroundTaskId"`
	}
	if json.Unmarshal(toolUseResult, &res) == nil &&
		taskIDPattern.MatchString(res.BackgroundTaskID) {
		s.started = append(s.started, backgroundTask{
			ID:          res.BackgroundTaskID,
			Description: s.descriptions[toolUseID],
		})
	}
}

// taskNotificationID reads the task id out of a task notification. A
// notification is only ever sent once the task ended (completed, failed,
// killed or stopped), so any one counts as the end.
var taskNotificationID = regexp.MustCompile(`<task-id>([A-Za-z0-9_-]+)</task-id>`)

// taskIDPattern is the shape of a task id belt accepts, which also keeps
// a seen-store line to one line.
var taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// notified marks the tasks a task notification in text names as ended.
func (s *transcriptScan) notified(text string) {
	if !strings.Contains(text, "<task-notification>") {
		return
	}
	for _, m := range taskNotificationID.FindAllStringSubmatch(text, -1) {
		s.ended[m[1]] = true
	}
}

// running is the started tasks with no end recorded, in start order.
func (s *transcriptScan) running() []backgroundTask {
	var out []backgroundTask
	for _, t := range s.started {
		if !s.ended[t.ID] {
			out = append(out, t)
			s.ended[t.ID] = true // a task id listed twice is named once
		}
	}
	return out
}

// messageContent reads a message's role and splits its content into its
// string form or its blocks; a message of another shape has neither.
func messageContent(raw json.RawMessage) (role, text string, blocks []contentBlock) {
	var msg struct {
		Role    json.RawMessage `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return "", "", nil
	}
	role = rawString(msg.Role)
	if text = rawString(msg.Content); text != "" {
		return role, text, nil
	}
	_ = json.Unmarshal(msg.Content, &blocks)
	return role, "", blocks
}

// attachmentPrompt is the prompt a queued_command attachment carries.
func attachmentPrompt(raw json.RawMessage) string {
	var a struct {
		Prompt json.RawMessage `json:"prompt"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return ""
	}
	return rawString(a.Prompt)
}

// rawString is a raw JSON value read as a string, "" for any other value.
func rawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// bashDescription is the description a Bash call gave, or its command's
// first line when it gave none.
func bashDescription(input map[string]any) string {
	if d, ok := input["description"].(string); ok && strings.TrimSpace(d) != "" {
		return strings.TrimSpace(d)
	}
	cmd, _ := input["command"].(string)
	first, _, _ := strings.Cut(strings.TrimSpace(cmd), "\n")
	return first
}

func containsAny(raw []byte, markers [][]byte) bool {
	for _, m := range markers {
		if bytes.Contains(raw, m) {
			return true
		}
	}
	return false
}
