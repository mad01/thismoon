package source

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/input"
	"github.com/mad01/thismoon/tools/cards/internal/protocol"
)

// runToEnd runs Start for spec to its end and returns what it sent and its
// error.
func runToEnd(t *testing.T, spec Spec) ([]tea.Msg, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	rec := newRecorder()
	err := Start(ctx, spec, rec.send)
	msgs := rec.snapshot()
	checkEnd(t, msgs, err)
	return msgs, err
}

func TestRunPassesLinesThenEnds(t *testing.T) {
	msgs, err := runToEnd(
		t,
		Spec{Run: []string{"printf", `%s\n%s\n`, cardLine("a"), cardLine("b")}},
	)
	if err != nil {
		t.Fatalf("Start = %v, want nil", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("got %s, want two lines and the end", describe(msgs))
	}
	for i, id := range []string{"a", "b"} {
		m, ok := msgs[i].(input.LineMsg)
		if c, isCard := m.Message.(protocol.Card); !ok || m.Line != i+1 || !isCard || c.ID != id {
			t.Errorf(
				"message %d = %s, want line %d with card %s",
				i+1,
				describe(msgs[i:i+1]),
				i+1,
				id,
			)
		}
	}
}

func TestRunPassesBadLineAndGoesOn(t *testing.T) {
	msgs, err := runToEnd(t, Spec{Run: []string{"printf", `not json\n%s\n`, cardLine("a")}})
	if err != nil {
		t.Fatalf("Start = %v, want nil", err)
	}
	if m, ok := msgs[0].(input.LineMsg); !ok || m.Line != 1 ||
		!errors.Is(m.Err, protocol.ErrBadJSON) {
		t.Errorf("message 1 = %s, want line 1 with ErrBadJSON", describe(msgs[:1]))
	}
	if ids := cardIDs(msgs); len(ids) != 1 || ids[0] != "a" {
		t.Errorf("cards = %v, want [a] after the bad line", ids)
	}
}

func TestRunStartsInDir(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cards.jsonl"), cardLine("here")+"\n")
	msgs, err := runToEnd(t, Spec{Run: []string{"cat", "cards.jsonl"}, Dir: dir})
	if err != nil {
		t.Fatalf("Start = %v, want nil", err)
	}
	if ids := cardIDs(msgs); len(ids) != 1 || ids[0] != "here" {
		t.Errorf("cards = %v, want [here]", ids)
	}
}

func TestRunFailureNamesCommandAndStderr(t *testing.T) {
	script := `echo early >&2; echo "it broke" >&2; exit 3`
	_, err := runToEnd(t, Spec{Run: []string{"sh", "-c", script}})
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("Start = %v, want an exit error with status 3", err)
	}
	if got := err.Error(); !strings.HasPrefix(got, `source: sh -c "echo early`) ||
		!strings.HasSuffix(got, ": it broke") {
		t.Errorf("error %q, want the command named and the last stderr line at the end", got)
	}
}

func TestRunMissingProgram(t *testing.T) {
	const name = "cards-source-test-no-such-program"
	msgs, err := runToEnd(t, Spec{Run: []string{name}})
	if !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "start "+name) {
		t.Fatalf("Start = %v, want a start error naming %s", err, name)
	}
	if len(msgs) != 1 {
		t.Errorf("got %s, want only the end", describe(msgs))
	}
}

func TestRunCancelStopsProcessGroup(t *testing.T) {
	// The first card's id is the shell's pid, which is its process group.
	script := `echo "{\"type\":\"card\",\"id\":\"$$\",\"lines\":[\"x\"]}"; sleep 60 | cat`
	r := startAsync(t, Spec{Run: []string{"sh", "-c", script}})
	msgs := r.rec.waitFor(t, "the first card", func(msgs []tea.Msg) bool {
		return len(cardIDs(msgs)) == 1
	})
	pgid, err := strconv.Atoi(cardIDs(msgs)[0])
	if err != nil {
		t.Fatal(err)
	}

	began := time.Now()
	err = r.stop(t)
	if took := time.Since(began); took > stopGrace+time.Second {
		t.Errorf("Start took %v to return after cancel", took)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want context.Canceled", err)
	}
	checkEnd(t, r.rec.snapshot(), err)
	waitGroupGone(t, pgid)
}

// waitGroupGone waits until no process is left in process group pgid. Its
// members may stay zombies for a moment until init reaps them.
func waitGroupGone(t *testing.T, pgid int) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(waitLimit)
	for syscall.Kill(-pgid, 0) == nil {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("process group %d still has processes", pgid)
		}
	}
}

func TestStderrTailKeepsLastLine(t *testing.T) {
	var s stderrTail
	_, _ = s.Write([]byte(strings.Repeat("noise\n", 200)))
	_, _ = s.Write([]byte("the last one\n"))
	_, _ = s.Write([]byte("  \n\n"))
	if got := s.lastLine(); got != "the last one" {
		t.Errorf("lastLine = %q, want %q", got, "the last one")
	}
	if len(s.buf) > stderrTailBytes {
		t.Errorf("kept %d bytes, want at most %d", len(s.buf), stderrTailBytes)
	}

	var long stderrTail
	_, _ = long.Write([]byte(strings.Repeat("x", 3*stderrTailBytes) + "end"))
	if got := long.lastLine(); len(got) != stderrTailBytes || !strings.HasSuffix(got, "end") {
		t.Errorf("lastLine of a long line = %d bytes, want its last %d", len(got), stderrTailBytes)
	}
}

func TestCommandName(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"cat"}, "cat"},
		{[]string{"sh", "-c", "exit 3"}, `sh -c "exit 3"`},
		{[]string{"printf", ""}, `printf ""`},
		{[]string{strings.Repeat("ab", 40)}, strings.Repeat("ab", 30) + "..."},
		{[]string{"a" + strings.Repeat("é", 40)}, "a" + strings.Repeat("é", 29) + "..."},
	}
	for _, tc := range cases {
		if got := commandName(tc.argv); got != tc.want {
			t.Errorf("commandName(%q) = %q, want %q", tc.argv, got, tc.want)
		}
	}
}
