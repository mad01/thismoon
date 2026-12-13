package hook

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/guard"
	"github.com/mad01/thismoon/tools/belt/internal/hint"
	"github.com/mad01/thismoon/tools/belt/internal/ledger"
)

// The config load is injected, so hook-level tests cover the payload
// plumbing (unreadable payloads deny, field mapping) and the two config
// outcomes the entrypoint owns: defaults run the guards, an unreadable file
// denies.

// defaults is the load a machine with no config file gets.
func defaults() (config.Config, error) { return config.Config{}, nil }

// failing is the load a machine with a broken config file gets.
func failing() (config.Config, error) {
	return config.Config{}, errors.New(
		"config: parse /tmp/config.yaml: yaml: line 2: did not find expected key",
	)
}

// TestRunDeniesAMalformedPayload pins the exported entrypoint's wiring of
// the fail-closed payload rule; decode_test.go covers each failure shape.
func TestRunDeniesAMalformedPayload(t *testing.T) {
	var out bytes.Buffer
	Run("bash", defaults, strings.NewReader("not json"), &out)

	var d decision
	if err := json.Unmarshal(out.Bytes(), &d); err != nil {
		t.Fatalf("decode decision from %q: %v", out.String(), err)
	}
	if d.HookSpecificOutput.PermissionDecision != "deny" ||
		!strings.HasPrefix(d.HookSpecificOutput.PermissionDecisionReason, "belt[payload]:") {
		t.Errorf("decision = %+v, want a belt[payload] deny", d.HookSpecificOutput)
	}
}

// TestRunDeniesOnUnreadableConfig pins the fail-closed entrypoint: belt
// cannot tell "no rules" from "the rules did not load", so it blocks and says
// which file to fix rather than letting the call through unguarded.
func TestRunDeniesOnUnreadableConfig(t *testing.T) {
	var out bytes.Buffer
	Run(
		"bash",
		failing,
		strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"ls"}}`),
		&out,
	)

	var d decision
	if err := json.Unmarshal(out.Bytes(), &d); err != nil {
		t.Fatalf("decode decision from %q: %v", out.String(), err)
	}
	if d.HookSpecificOutput.PermissionDecision != "deny" {
		t.Errorf("permissionDecision = %q, want deny", d.HookSpecificOutput.PermissionDecision)
	}
	reason := d.HookSpecificOutput.PermissionDecisionReason
	for _, want := range []string{"belt[config]:", "/tmp/config.yaml", "belt doctor"} {
		if !strings.Contains(reason, want) {
			t.Errorf("deny reason %q does not mention %q", reason, want)
		}
	}
}

// TestRunHintAdvisesOnUnreadableConfig: a hint has no denial path, so the
// same failure has to arrive as advice on the events guards never see.
func TestRunHintAdvisesOnUnreadableConfig(t *testing.T) {
	var out bytes.Buffer
	RunHint("bash", "", failing, strings.NewReader(`{"tool_name":"Bash"}`), &out)

	var a adviceDecision
	if err := json.Unmarshal(out.Bytes(), &a); err != nil {
		t.Fatalf("decode advice from %q: %v", out.String(), err)
	}
	if !strings.Contains(a.HookSpecificOutput.AdditionalContext, "belt[config]:") {
		t.Errorf("advice = %q, want the config failure", a.HookSpecificOutput.AdditionalContext)
	}
}

func TestToInputBash(t *testing.T) {
	in := toInput("bash", payload{
		ToolInput: map[string]any{"command": "git push"},
		Cwd:       "/x",
	})
	if in.Command != "git push" || in.Cwd != "/x" || in.Event != "bash" {
		t.Errorf("unexpected input: %+v", in)
	}
}

func TestToInputWrite(t *testing.T) {
	in := toInput("write", payload{
		ToolInput: map[string]any{"file_path": "/repo/a.md", "content": "hello"},
	})
	if in.FilePath != "/repo/a.md" || in.Content != "hello" {
		t.Errorf("unexpected input: %+v", in)
	}
}

func TestToInputEditUsesNewString(t *testing.T) {
	in := toInput("write", payload{
		ToolInput: map[string]any{"file_path": "/repo/a.go", "new_string": "changed"},
	})
	if in.Content != "changed" {
		t.Errorf("Edit new_string not mapped: %+v", in)
	}
}

func TestToInputExternalTextCarriesTheWholeCall(t *testing.T) {
	in := toInput("external-text", payload{
		ToolName:  "mcp__gh_com__create_pull_request",
		ToolInput: map[string]any{"owner": "o", "repo": "r", "body": "text"},
		Cwd:       "/x",
	})
	if in.ToolName != "mcp__gh_com__create_pull_request" || in.Cwd != "/x" {
		t.Errorf("unexpected input: %+v", in)
	}
	if body, _ := in.ToolInput["body"].(string); body != "text" {
		t.Errorf("tool input not mapped: %+v", in.ToolInput)
	}
}

func TestDecisionShape(t *testing.T) {
	d := decision{HookSpecificOutput: hookOutput{
		HookEventName:            "PreToolUse",
		PermissionDecision:       "deny",
		PermissionDecisionReason: "belt[x]: nope",
	}}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hookSpecificOutput", "hookEventName", "permissionDecision", "permissionDecisionReason"} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("decision JSON missing %q: %s", key, raw)
		}
	}
}

// subagentPayload is a tool call made inside a subagent: the session fields
// plus the agent identity Claude Code adds there.
var subagentPayload = payload{
	ToolInput:      map[string]any{"command": "ls"},
	Cwd:            "/x",
	SessionID:      "s1",
	TranscriptPath: "/t.jsonl",
	AgentID:        "agent-abc123",
	AgentType:      "Explore",
}

// TestToHintInputCarriesSessionFields covers every hint event: the session
// and agent fields are not event-specific, so no event's switch case may
// drop them.
func TestToHintInputCarriesSessionFields(t *testing.T) {
	for _, event := range hint.Events() {
		t.Run(event, func(t *testing.T) {
			in := toHintInput(event, subagentPayload)
			if in.SessionID != "s1" || in.TranscriptPath != "/t.jsonl" || in.Cwd != "/x" ||
				in.AgentID != "agent-abc123" || in.AgentType != "Explore" {
				t.Errorf("unexpected hint input: %+v", in)
			}
		})
	}
}

func TestToInputCarriesSessionFields(t *testing.T) {
	for _, event := range guard.Events() {
		t.Run(event, func(t *testing.T) {
			in := toInput(event, subagentPayload)
			if in.SessionID != "s1" || in.AgentID != "agent-abc123" ||
				in.AgentType != "Explore" || in.Cwd != "/x" {
				t.Errorf("unexpected guard input: %+v", in)
			}
		})
	}
}

func TestWithSession(t *testing.T) {
	tests := []struct {
		name string
		p    payload
		want map[string]string
	}{
		{"no session adds nothing", payload{}, map[string]string{"guard": "g"}},
		{
			"main session adds only its id",
			payload{SessionID: "s1"},
			map[string]string{"guard": "g", "session_id": "s1"},
		},
		{
			"subagent adds its identity",
			subagentPayload,
			map[string]string{
				"guard": "g", "session_id": "s1", "agent_id": "agent-abc123", "agent_type": "Explore",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := withSession(map[string]string{"guard": "g"}, tt.p)
			if !maps.Equal(got, tt.want) {
				t.Errorf("withSession() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestRunDeniesDespiteMistypedOptionalFields pins that a field no guard
// reads never decides the call. A payload that fails the guard decode is
// denied with belt[payload], so a mistyped identity or lifecycle key must
// not fail it: the lifecycle fields live in recordPayload out of its reach,
// and the session and agent fields decode leniently. The push below is
// denied with no config, and the deny has to come from git-push-main,
// proving the guard ran, whatever rides along with it.
func TestRunDeniesDespiteMistypedOptionalFields(t *testing.T) {
	tests := []struct {
		name  string
		extra string
	}{
		{
			"lifecycle fields",
			`"reason":{"nested":true},"trigger":7,"stop_hook_active":"yes","task_id":[1]`,
		},
		{"numeric agent_id", `"agent_id":7`},
		{"object agent_type", `"agent_type":{"name":"Explore"}`},
		{"both agent fields mistyped", `"agent_id":[1,2],"agent_type":false`},
		{"numeric session_id", `"session_id":7`},
		{"object transcript_path", `"transcript_path":{"p":"/t.jsonl"}`},
		{"null cwd", `"cwd":null`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := `{"tool_name":"Bash","tool_input":{"command":"git push origin main"},` +
				tt.extra + `}`
			var out bytes.Buffer
			Run("bash", defaults, strings.NewReader(raw), &out)

			var d decision
			if err := json.Unmarshal(out.Bytes(), &d); err != nil {
				t.Fatalf("decode decision from %q: %v", out.String(), err)
			}
			if d.HookSpecificOutput.PermissionDecision != "deny" {
				t.Errorf(
					"permissionDecision = %q, want deny",
					d.HookSpecificOutput.PermissionDecision,
				)
			}
			reason := d.HookSpecificOutput.PermissionDecisionReason
			if !strings.HasPrefix(reason, "belt[git-push-main]:") {
				t.Errorf("deny reason = %q, want it from git-push-main", reason)
			}
		})
	}
}

// TestLenientStringKeepsOnlyStrings: a mistyped agent field is dropped to
// empty while a string survives, so a subagent's real identity still
// arrives.
func TestLenientStringKeepsOnlyStrings(t *testing.T) {
	var p payload
	raw := `{"session_id":"s1","agent_id":"agent-abc123","agent_type":7}`
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("decode error = %v, want none", err)
	}
	if p.AgentID != "agent-abc123" || p.AgentType != "" {
		t.Errorf(
			"agent_id, agent_type = %q, %q, want %q, \"\"",
			p.AgentID,
			p.AgentType,
			"agent-abc123",
		)
	}
}

// TestRecordSwallowsPanics pins the recover that makes the record path's
// exit 0 structural: a panic in the entry builder must neither escape
// (which would exit 2 and block the event) nor print a trace the model
// would read. Without the recover this test crashes the test binary. The
// panic is reported instead, under the source the config names.
func TestRecordSwallowsPanics(t *testing.T) {
	tests := []struct {
		name       string
		load       Load
		wantSource string
	}{
		{"defaults", defaults, ledger.Source},
		{
			"ledger.source is honored",
			func() (config.Config, error) {
				return config.Config{Ledger: config.Ledger{Source: "custom-ledger"}}, nil
			},
			"custom-ledger",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var posted []notify.Event
			rc := recorder{
				load: tt.load,
				build: func(string, recordPayload, error, recordEnv) notify.Event {
					panic("builder bug")
				},
				emit: func(ev notify.Event) { posted = append(posted, ev) },
			}
			got := captureStdio(t, func() {
				rc.run(ledger.EventSubagentStop, strings.NewReader(`{"session_id":"s1"}`))
			})
			if got != "" {
				t.Errorf("record wrote %q after a panic, want nothing", got)
			}
			if len(posted) != 1 || posted[0].Title != "belt record failed" ||
				posted[0].Source != tt.wantSource || posted[0].Message != "builder bug" {
				t.Errorf("posted %+v, want one panic report under %s", posted, tt.wantSource)
			}
		})
	}
}

// panickingReader stands in for a stdin whose read blows up.
type panickingReader struct{}

func (panickingReader) Read([]byte) (int, error) { panic("read bug") }

// TestDisabledLedgerPostsNothingEvenOnAPanic: once the config says the
// ledger is off, not even a panic report may post. The only work left on
// that path is draining stdin, so the panic comes from the read.
func TestDisabledLedgerPostsNothingEvenOnAPanic(t *testing.T) {
	off := false
	rc := recorder{
		load: func() (config.Config, error) {
			return config.Config{Ledger: config.Ledger{Enabled: &off}}, nil
		},
		build: buildEntry,
		emit:  func(ev notify.Event) { t.Errorf("a disabled ledger posted %+v", ev) },
	}
	got := captureStdio(t, func() { rc.run(ledger.EventSubagentStop, panickingReader{}) })
	if got != "" {
		t.Errorf("record wrote %q, want nothing", got)
	}
}

// TestDisabledLedgerDrainsStdin: a disabled ledger still reads the whole
// payload, so a producer writing a large SubagentStop payload never hits a
// closed pipe.
func TestDisabledLedgerDrainsStdin(t *testing.T) {
	off := false
	rc := recorder{
		load: func() (config.Config, error) {
			return config.Config{Ledger: config.Ledger{Enabled: &off}}, nil
		},
		build: buildEntry,
		emit:  func(notify.Event) {},
	}
	payload := strings.NewReader(`{"last_assistant_message":"` + strings.Repeat("x", 1<<20) + `"}`)
	rc.run(ledger.EventSubagentStop, payload)
	if left := payload.Len(); left != 0 {
		t.Errorf("%d payload bytes left unread, want all of it drained", left)
	}
}

// TestRecorderFollowsTheLedgerConfig pins what the config may decide for a
// record: whether it posts and under which source. A config belt cannot
// read records with the defaults and says so on the entry.
func TestRecorderFollowsTheLedgerConfig(t *testing.T) {
	off := false
	tests := []struct {
		name       string
		load       Load
		wantPosted bool
		wantSource string
		wantConfig string
	}{
		{"defaults post under belt-ledger", defaults, true, ledger.Source, ""},
		{
			"ledger.source replaces the source",
			func() (config.Config, error) {
				return config.Config{Ledger: config.Ledger{Source: "custom-ledger"}}, nil
			},
			true, "custom-ledger", "",
		},
		{
			"ledger.enabled false posts nothing",
			func() (config.Config, error) {
				return config.Config{Ledger: config.Ledger{Enabled: &off}}, nil
			},
			false, "", "",
		},
		{
			"broken config records with the defaults",
			failing,
			true, ledger.Source, "unreadable, recorded with the defaults",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var posted []notify.Event
			rc := recorder{
				load:  tt.load,
				build: buildEntry,
				emit:  func(ev notify.Event) { posted = append(posted, ev) },
			}
			rc.run(
				ledger.EventSessionEnd,
				strings.NewReader(`{"session_id":"s1","reason":"clear"}`),
			)
			if got := len(posted) == 1; got != tt.wantPosted {
				t.Fatalf("posted %d entries, want posted %v", len(posted), tt.wantPosted)
			}
			if !tt.wantPosted {
				return
			}
			ev := posted[0]
			if ev.Source != tt.wantSource || ev.Title != "session ended (clear)" {
				t.Errorf("entry = source %q, title %q", ev.Source, ev.Title)
			}
			if got := ev.Tags[configTag]; got != tt.wantConfig {
				t.Errorf("config tag = %q, want %q", got, tt.wantConfig)
			}
		})
	}
}

func TestToLedgerInput(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want ledger.Input
	}{
		{
			name: "subagent stop",
			raw: `{
				"session_id": "s1",
				"transcript_path": "/t/session.jsonl",
				"cwd": "/x",
				"hook_event_name": "SubagentStop",
				"stop_hook_active": true,
				"agent_id": "def456",
				"agent_type": "Explore",
				"agent_transcript_path": "/t/agent-def456.jsonl",
				"last_assistant_message": "Analysis complete.",
				"task_id": "task-001",
				"task_subject": "Implement auth",
				"teammate_name": "implementer",
				"trigger": "auto",
				"reason": "clear"
			}`,
			want: ledger.Input{
				SessionID:            "s1",
				TranscriptPath:       "/t/session.jsonl",
				Cwd:                  "/x",
				AgentID:              "def456",
				AgentType:            "Explore",
				AgentTranscriptPath:  "/t/agent-def456.jsonl",
				LastAssistantMessage: "Analysis complete.",
				StopHookActive:       true,
				TaskID:               "task-001",
				TaskSubject:          "Implement auth",
				TeammateName:         "implementer",
				Trigger:              "auto",
				Reason:               "clear",
			},
		},
		{
			name: "permission denied",
			raw: `{
				"session_id": "s1",
				"hook_event_name": "PermissionDenied",
				"tool_name": "Bash",
				"tool_input": {"command": "rm -rf /tmp/build"},
				"tool_use_id": "toolu_01ABC",
				"reason": "[Irreversible Local Destruction]"
			}`,
			want: ledger.Input{
				SessionID: "s1",
				ToolName:  "Bash",
				ToolUseID: "toolu_01ABC",
				Reason:    "[Irreversible Local Destruction]",
			},
		},
		{
			name: "notification",
			raw: `{
				"session_id": "s1",
				"hook_event_name": "Notification",
				"message": "Claude needs your permission",
				"title": "Permission needed",
				"notification_type": "permission_prompt"
			}`,
			want: ledger.Input{
				SessionID:           "s1",
				NotificationType:    "permission_prompt",
				NotificationTitle:   "Permission needed",
				NotificationMessage: "Claude needs your permission",
			},
		},
		{
			name: "stop failure",
			raw: `{
				"session_id": "abc123",
				"transcript_path": "/t/session.jsonl",
				"cwd": "/x",
				"hook_event_name": "StopFailure",
				"error": "rate_limit",
				"error_details": "429 Too Many Requests",
				"last_assistant_message": "API Error: Rate limit reached"
			}`,
			want: ledger.Input{
				SessionID:            "abc123",
				TranscriptPath:       "/t/session.jsonl",
				Cwd:                  "/x",
				LastAssistantMessage: "API Error: Rate limit reached",
				Error:                "rate_limit",
				ErrorDetails:         "429 Too Many Requests",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var p recordPayload
			if err := json.Unmarshal([]byte(tt.raw), &p); err != nil {
				t.Fatal(err)
			}
			if got := toLedgerInput(p); got != tt.want {
				t.Errorf("toLedgerInput() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestRunRecordWritesNothing pins the record path's output contract on
// every event: whatever the payload, and with a config belt cannot read,
// nothing reaches stdout or stderr, because any output on SubagentStop
// keeps the subagent running. The process streams are captured, since
// RunRecord takes no writer to check.
func TestRunRecordWritesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	payloads := map[string]string{
		"full payload": `{"session_id":"s1","cwd":"` + cwd + `","agent_id":"a1",` +
			`"agent_type":"Explore","last_assistant_message":"done"}`,
		"empty stdin":       "",
		"malformed payload": "not json",
		"wrong field type":  `{"session_id":"s1","stop_hook_active":"yes"}`,
	}
	for _, event := range ledger.Events() {
		for name, raw := range payloads {
			t.Run(event+"/"+name, func(t *testing.T) {
				got := captureStdio(t, func() { RunRecord(event, failing, strings.NewReader(raw)) })
				if got != "" {
					t.Errorf("RunRecord(%s) wrote %q, want nothing", event, got)
				}
			})
		}
	}
}

// captureStdio runs fn with the process stdout and stderr pointed at one
// pipe and returns everything written to either.
func captureStdio(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()
	read := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		read <- string(b)
	}()
	fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return <-read
}

// TestRunHintSessionStartRunsCustomHints pins the wiring every harness
// shares: a custom hint registered on session-start rides `belt hint
// session-start` and lands in the SessionStart additionalContext envelope
// with the usual prefix. Any harness that wires that entry (Claude Code
// today, Codex once its hooks file carries it) gets the hint with no extra
// wiring. HOME and the events URL are pointed away from the machine so the
// built-in session-start hints stay silent and nothing is archived.
func TestRunHintSessionStartRunsCustomHints(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("EVENTS_BASE_URL", "http://127.0.0.1:1")
	dir := t.TempDir()
	script := filepath.Join(dir, "journal.sh")
	body := "#!/bin/sh\necho 'yesterday: 2 open actions'\necho '  - review the release PR'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	load := func() (config.Config, error) {
		return config.Config{CustomHints: map[string]config.CustomHint{
			"daily-journal": {
				Event:     "session-start",
				Command:   []string{script},
				TimeoutMS: 10_000, // a fresh script's first launch can be slow under load
			},
		}}, nil
	}
	p, err := json.Marshal(map[string]string{"session_id": "s1", "cwd": dir})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	RunHint("session-start", "", load, bytes.NewReader(p), &out)

	var a adviceDecision
	if err := json.Unmarshal(out.Bytes(), &a); err != nil {
		t.Fatalf("decode advice from %q: %v", out.String(), err)
	}
	if a.HookSpecificOutput.HookEventName != "SessionStart" {
		t.Errorf("hookEventName = %q, want SessionStart", a.HookSpecificOutput.HookEventName)
	}
	want := "belt[daily-journal]: yesterday: 2 open actions\n  - review the release PR"
	if got := a.HookSpecificOutput.AdditionalContext; !strings.Contains(got, want) {
		t.Errorf("additionalContext = %q, want it to contain %q", got, want)
	}
}

// TestRunHintSessionStartArchivesNoMemoryInjection: the agent-memory index
// rides every session start and carries no signal, so it reaches the
// session but not the events service, and so does a custom hint set to
// skip_event. Any other custom hint on the same event is still archived.
func TestRunHintSessionStartArchivesNoMemoryInjection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	index := filepath.Join(home, ".config", "agent-memory", "MEMORY.md")
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte("- [a.md](a.md) — draft, never send\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	load := func() (config.Config, error) {
		return config.Config{CustomHints: map[string]config.CustomHint{
			"journal": {
				Event:   "session-start",
				Command: []string{"sh", "-c", "echo two open actions"},
			},
			"brief": {
				Event: "session-start", Command: []string{"sh", "-c", "echo the brief"}, SkipEvent: true,
			},
		}}, nil
	}

	var out bytes.Buffer
	var a archived
	runner{
		load: load,
		emit: a.emit,
	}.hints(
		"session-start",
		strings.NewReader(`{"session_id":"s1"}`),
		&out,
	)

	for _, want := range []string{
		"belt[agent-memory]:", "draft, never send", "belt[journal]: two open actions", "belt[brief]: the brief",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("advice %q is missing %q", out.String(), want)
		}
	}
	if len(a.events) != 1 || a.events[0].Tags["hint"] != "journal" {
		t.Errorf("archived %+v, want only the journal hint's event", a.events)
	}
	wantKind(t, a, "info", "belt.hint.fired")
}
