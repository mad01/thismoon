package hook

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// emitted is one event a test runner archived.
type emitted struct {
	level, title string
	tags         map[string]string
}

// stopRunner is the hint entrypoint with load injected and every event it
// would archive collected. HOME points away from the machine, so the seen
// store starts empty.
func stopRunner(t *testing.T, load Load) (runner, *[]emitted) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	var events []emitted
	return runner{
		load: load,
		emit: func(ev notify.Event) {
			events = append(events, emitted{ev.Level, ev.Title, ev.Tags})
		},
	}, &events
}

// stopPayload is the SubagentStop payload of the recorded stop
// (testdata/subagentstop-background-running.json), pointed at the recorded
// subagent transcript the hint package tests read. The payload was rebuilt
// from what the ledger recorded for that stop (session, agent, transcript,
// cwd, final message) in the shape the hooks reference documents; the raw
// payload itself was not captured.
func stopPayload(t *testing.T, edit func(p map[string]any)) string {
	t.Helper()
	transcript, err := filepath.Abs(
		filepath.Join("..", "hint", "testdata", "subagent-silent-transcript.jsonl"),
	)
	if err != nil {
		t.Fatal(err)
	}
	return fixture(t, "subagentstop-background-running.json", func(p map[string]any) {
		p["agent_transcript_path"] = transcript
		if edit != nil {
			edit(p)
		}
	})
}

// TestRunHintSubagentStopHoldsTheSilentSubagent pins the recorded case end
// to end: the subagent ended its turn with its test run still in the
// background, and `belt hint subagent-stop` answers with SubagentStop
// additionalContext, which keeps the subagent running for one more turn.
func TestRunHintSubagentStopHoldsTheSilentSubagent(t *testing.T) {
	rn, events := stopRunner(t, defaults)
	var out bytes.Buffer
	rn.hints("subagent-stop", strings.NewReader(stopPayload(t, nil)), &out)

	var a adviceDecision
	if err := json.Unmarshal(out.Bytes(), &a); err != nil {
		t.Fatalf("decode advice from %q: %v", out.String(), err)
	}
	if a.HookSpecificOutput.HookEventName != "SubagentStop" {
		t.Errorf("hookEventName = %q, want SubagentStop", a.HookSpecificOutput.HookEventName)
	}
	text := a.HookSpecificOutput.AdditionalContext
	if !strings.HasPrefix(text, "belt[subagent-silent]: ") ||
		!strings.Contains(text, "`bgnsdjn3l`") {
		t.Errorf("additionalContext = %q, want subagent-silent naming bgnsdjn3l", text)
	}
	if len(*events) != 1 || (*events)[0].level != "info" ||
		(*events)[0].tags["agent_id"] != "aworker-559f22bf71ca14e3" {
		t.Errorf("events = %+v, want one info event tagged with the subagent", *events)
	}

	out.Reset()
	rn.hints("subagent-stop", strings.NewReader(stopPayload(t, nil)), &out)
	if out.Len() != 0 {
		t.Errorf("second stop on the same command: stdout = %q, want nothing", out.String())
	}
}

// TestRunHintSubagentStopLetsTheSubagentStop pins every path where the
// entrypoint must write nothing, since any output keeps the subagent
// running: a stop chain a stop hook already continued, a transcript that is
// gone, a broken config, and a panic.
func TestRunHintSubagentStopLetsTheSubagentStop(t *testing.T) {
	tests := []struct {
		name      string
		load      Load
		edit      func(p map[string]any)
		wantEvent string // the title of the one event it leaves, "" for none
	}{
		{
			name: "stop_hook_active",
			load: defaults,
			edit: func(p map[string]any) { p["stop_hook_active"] = true },
		},
		{
			name: "a transcript that is gone",
			load: defaults,
			edit: func(p map[string]any) { p["agent_transcript_path"] = "/nonexistent/agent.jsonl" },
		},
		{
			name: "a mistyped transcript path",
			load: defaults,
			edit: func(p map[string]any) { p["agent_transcript_path"] = 42 },
		},
		{
			name:      "a config belt cannot read",
			load:      failing,
			wantEvent: "skipped the hints (unreadable config)",
		},
		{
			name:      "a panic",
			load:      func() (config.Config, error) { panic("boom") },
			wantEvent: "belt hint failed",
		},
		{
			name: "the hint switched off",
			load: func() (config.Config, error) {
				off := false
				return config.Config{
					Hints: map[string]config.Toggle{"subagent-silent": {Enabled: &off}},
				}, nil
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rn, events := stopRunner(t, tt.load)
			var out bytes.Buffer
			rn.hints("subagent-stop", strings.NewReader(stopPayload(t, tt.edit)), &out)
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", out.String())
			}
			switch {
			case tt.wantEvent == "" && len(*events) != 0:
				t.Errorf("events = %+v, want none", *events)
			case tt.wantEvent != "" && (len(*events) != 1 || (*events)[0].title != tt.wantEvent):
				t.Errorf("events = %+v, want one titled %q", *events, tt.wantEvent)
			}
		})
	}
}

// TestRecordReadsTheFieldsTheHintShares pins that the ledger still records
// agent_transcript_path and stop_hook_active now that both decode in
// payload, beside the hint's fields.
func TestRecordReadsTheFieldsTheHintShares(t *testing.T) {
	var p recordPayload
	raw := stopPayload(t, func(p map[string]any) { p["stop_hook_active"] = true })
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	in := toLedgerInput(p)
	if !strings.HasSuffix(in.AgentTranscriptPath, "subagent-silent-transcript.jsonl") ||
		!in.StopHookActive {
		t.Errorf("ledger input = %+v, want the transcript path and stop_hook_active", in)
	}
}
