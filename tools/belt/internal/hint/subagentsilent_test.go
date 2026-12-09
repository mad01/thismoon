package hint

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// silentTranscript is a real subagent transcript, cut to the lines that
// matter, with every path, name and id rewritten. The subagent started
// three background commands: bzy0ogy26 (a foreground run moved to the
// background at its timeout, then reported done by a task notification),
// blsbtg8zx (run_in_background, then stopped with TaskStop) and bgnsdjn3l
// (run_in_background, never reported). It then ended its turn with "Gates
// are still running in the background; I'll report once they finish." No
// notice for bgnsdjn3l ever reached the transcript.
const silentTranscript = "testdata/subagent-silent-transcript.jsonl"

// silentInput is the SubagentStop input for that stop.
func silentInput(t *testing.T, transcript string) Input {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // keeps the seen file out of the real cache
	return Input{
		Event:               EventSubagentStop,
		SessionID:           "5e0c2a4d-7b1f-4c3e-9a2d-0f6b8e1c4d21",
		AgentID:             "aworker-559f22bf71ca14e3",
		AgentType:           "worker",
		AgentTranscriptPath: transcript,
	}
}

// withLines copies the recorded transcript and appends lines to it.
func withLines(t *testing.T, lines ...string) string {
	t.Helper()
	raw, err := os.ReadFile(silentTranscript)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	body := string(raw) + strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunningBackgroundTasksOnTheRecordedStop(t *testing.T) {
	got, err := runningBackgroundTasks(silentTranscript)
	if err != nil {
		t.Fatal(err)
	}
	want := []backgroundTask{{ID: "bgnsdjn3l", Description: "Run make test and make lint"}}
	if !slices.Equal(got, want) {
		t.Errorf("runningBackgroundTasks = %+v, want %+v", got, want)
	}
}

func TestSubagentSilentHoldsTheRecordedStop(t *testing.T) {
	got := NewSubagentSilent().Check(silentInput(t, silentTranscript))
	if got == nil {
		t.Fatal("Check = nil, want advice: bgnsdjn3l was still running at the stop")
	}
	for _, want := range []string{
		"`bgnsdjn3l` (Run make test and make lint)",
		"Nothing wakes a subagent",
		"in the foreground",
		"last message",
	} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("advice = %q, want it to hold %q", got.Text, want)
		}
	}
	for _, ended := range []string{"bzy0ogy26", "blsbtg8zx"} {
		if strings.Contains(got.Text, ended) {
			t.Errorf("advice names %s, which ended before the stop: %q", ended, got.Text)
		}
	}
}

func TestSubagentSilentSpeaksOncePerCommand(t *testing.T) {
	h := NewSubagentSilent()
	in := silentInput(t, silentTranscript)
	if h.Check(in) == nil {
		t.Fatal("first stop: Check = nil, want advice")
	}
	if got := h.Check(in); got != nil {
		t.Errorf("second stop with the same command still running = %q, want nil", got.Text)
	}
	in.AgentID = "another-agent"
	if h.Check(in) == nil {
		t.Error("another subagent's stop: Check = nil, want advice of its own")
	}
	started := withLines(
		t,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_new","name":"Bash","input":{"command":"make test","description":"Rerun the tests","run_in_background":true}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_new","type":"tool_result","content":"Command running in background with ID: b2nd0ne1."}]},"toolUseResult":{"backgroundTaskId":"b2nd0ne1"}}`,
	)
	in = silentInput(t, started)
	h.Check(in) // announces bgnsdjn3l and b2nd0ne1
	in.AgentTranscriptPath = withLines(
		t,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_3rd","name":"Bash","input":{"command":"make lint","run_in_background":true}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_3rd","type":"tool_result","content":"Command running in background with ID: b3rd0ne1."}]},"toolUseResult":{"backgroundTaskId":"b3rd0ne1"}}`,
	)
	got := h.Check(in)
	if got == nil || !strings.Contains(got.Text, "`b3rd0ne1` (make lint)") ||
		strings.Contains(got.Text, "bgnsdjn3l") {
		t.Errorf("a new command after the first advice = %v, want advice naming only b3rd0ne1", got)
	}
}

func TestSubagentSilentStaysQuiet(t *testing.T) {
	notice := func(entry string) string {
		return strings.ReplaceAll(
			entry,
			"NOTICE",
			`<task-notification>\n<task-id>bgnsdjn3l</task-id>\n<status>failed</status>\n<summary>Background command \"Run make test and make lint\" failed with exit code 2</summary>\n</task-notification>`,
		)
	}
	tests := []struct {
		name string
		in   func(t *testing.T) Input
	}{
		{"a stop hook already kept the subagent running", func(t *testing.T) Input {
			in := silentInput(t, silentTranscript)
			in.StopHookActive = true
			return in
		}},
		{"no transcript path", func(t *testing.T) Input { return silentInput(t, "") }},
		{"a transcript that is not there", func(t *testing.T) Input {
			return silentInput(t, filepath.Join(t.TempDir(), "gone.jsonl"))
		}},
		{"a transcript that is a directory", func(t *testing.T) Input {
			return silentInput(t, t.TempDir())
		}},
		{"a transcript of junk", func(t *testing.T) Input {
			path := filepath.Join(t.TempDir(), "junk.jsonl")
			if err := os.WriteFile(path, []byte("not json\n{\"type\":7}\n\x00\x01\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return silentInput(t, path)
		}},
		{"the notice arrived as a user message", func(t *testing.T) Input {
			return silentInput(
				t,
				withLines(
					t,
					notice(`{"type":"user","message":{"role":"user","content":"NOTICE"}}`),
				),
			)
		}},
		{"the notice arrived as a queued command", func(t *testing.T) Input {
			return silentInput(t, withLines(t, notice(
				`{"type":"attachment","attachment":{"type":"queued_command","prompt":"NOTICE","commandMode":"task-notification"}}`,
			)))
		}},
		{"the notice is queued", func(t *testing.T) Input {
			return silentInput(
				t,
				withLines(
					t,
					notice(`{"type":"queue-operation","operation":"enqueue","content":"NOTICE"}`),
				),
			)
		}},
		{"the command was stopped", func(t *testing.T) Input {
			return silentInput(t, withLines(
				t,
				`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_stop","name":"TaskStop","input":{"task_id":"bgnsdjn3l"}}]}}`,
				`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_stop","type":"tool_result","content":"Successfully stopped task: bgnsdjn3l"}]}}`,
			))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewSubagentSilent().Check(tt.in(t)); got != nil {
				t.Errorf("Check = %q, want nil", got.Text)
			}
		})
	}
}

func TestSubagentSilentIgnoresWhatDoesNotEndACommand(t *testing.T) {
	tests := []struct {
		name string
		line []string
	}{
		{"the model quotes a notice", []string{
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"<task-notification>\n<task-id>bgnsdjn3l</task-id>\n</task-notification>"}]}}`,
		}},
		{"a tool result prints a notice", []string{
			`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_x","type":"tool_result","content":"<task-notification>\n<task-id>bgnsdjn3l</task-id>\n</task-notification>"}]}}`,
		}},
		{"a stop call that failed", []string{
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_stop","name":"TaskStop","input":{"task_id":"bgnsdjn3l"}}]}}`,
			`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_stop","type":"tool_result","content":"No task found","is_error":true}]}}`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewSubagentSilent().Check(silentInput(t, withLines(t, tt.line...)))
			if got == nil || !strings.Contains(got.Text, "bgnsdjn3l") {
				t.Errorf("Check = %v, want advice naming bgnsdjn3l", got)
			}
		})
	}
}

func TestSubagentSilentAdviceCapsTheList(t *testing.T) {
	var running []backgroundTask
	for _, id := range []string{"a1", "b2", "c3", "d4", "e5"} {
		running = append(running, backgroundTask{ID: id})
	}
	got := subagentSilentAdvice(running)
	if !strings.Contains(got, "5 background commands") ||
		!strings.Contains(got, "`c3`, and 2 more.") ||
		strings.Contains(got, "d4") {
		t.Errorf("advice = %q, want three ids named and the other two counted", got)
	}
}
