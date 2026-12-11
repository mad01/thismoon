package source

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/input"
	"github.com/mad01/thismoon/tools/cards/internal/protocol"
)

// waitLimit bounds every wait in these tests, generous for a loaded CI
// machine running with -race.
const waitLimit = 10 * time.Second

// recorder collects what a source sends, for a test to wait on.
type recorder struct {
	mu     sync.Mutex
	msgs   []tea.Msg
	notify chan struct{} // gets a value after a send, unless one is pending
}

func newRecorder() *recorder { return &recorder{notify: make(chan struct{}, 1)} }

func (r *recorder) send(msg tea.Msg) {
	r.mu.Lock()
	r.msgs = append(r.msgs, msg)
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

func (r *recorder) snapshot() []tea.Msg {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.msgs)
}

// waitFor waits until cond holds for the messages sent so far and returns
// them, failing the test after waitLimit.
func (r *recorder) waitFor(t *testing.T, what string, cond func([]tea.Msg) bool) []tea.Msg {
	t.Helper()
	deadline := time.NewTimer(waitLimit)
	defer deadline.Stop()
	for {
		msgs := r.snapshot()
		if cond(msgs) {
			return msgs
		}
		select {
		case <-r.notify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s; got %s", what, describe(msgs))
		}
	}
}

// waitForCards waits until the cards sent are exactly ids, in order.
func (r *recorder) waitForCards(t *testing.T, ids ...string) []tea.Msg {
	t.Helper()
	return r.waitFor(t, fmt.Sprintf("cards %v", ids), func(msgs []tea.Msg) bool {
		return slices.Equal(cardIDs(msgs), ids)
	})
}

// running is a Start call on its own goroutine.
type running struct {
	rec    *recorder
	cancel context.CancelFunc
	done   chan struct{}
	err    error // Start's result, set before done closes
}

// startAsync runs Start on its own goroutine. The test's cleanup cancels it
// and waits for it to return.
func startAsync(t *testing.T, spec Spec) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{rec: newRecorder(), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.err = Start(ctx, spec, r.rec.send)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(waitLimit):
			t.Error("Start did not return after its context was cancelled")
		}
	})
	return r
}

// wait waits for Start to return and returns its error.
func (r *running) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
		return r.err
	case <-time.After(waitLimit):
		t.Fatalf("Start did not return; got %s", describe(r.rec.snapshot()))
		return nil
	}
}

// stop cancels Start, waits for it to return and returns its error.
func (r *running) stop(t *testing.T) error {
	t.Helper()
	r.cancel()
	return r.wait(t)
}

// cardLine is a card message whose id and only line are id.
func cardLine(id string) string {
	return fmt.Sprintf(`{"type":"card","id":%q,"lines":[%q]}`, id, id)
}

// cardIDs returns the ids of the cards in msgs, in order.
func cardIDs(msgs []tea.Msg) []string {
	var ids []string
	for _, m := range msgs {
		if line, ok := m.(input.LineMsg); ok {
			if c, ok := line.Message.(protocol.Card); ok {
				ids = append(ids, c.ID)
			}
		}
	}
	return ids
}

// lineErrs returns the errors of the lines in msgs that did not decode.
func lineErrs(msgs []tea.Msg) []error {
	var errs []error
	for _, m := range msgs {
		if line, ok := m.(input.LineMsg); ok && line.Err != nil {
			errs = append(errs, line.Err)
		}
	}
	return errs
}

// ended reports whether msgs holds an EndMsg.
func ended(msgs []tea.Msg) bool {
	return slices.ContainsFunc(msgs, func(m tea.Msg) bool {
		_, ok := m.(input.EndMsg)
		return ok
	})
}

// checkEnd checks that msgs ends in the only EndMsg among them and that it
// carries want, the error Start returned.
func checkEnd(t *testing.T, msgs []tea.Msg, want error) {
	t.Helper()
	ends := 0
	for _, m := range msgs {
		if _, ok := m.(input.EndMsg); ok {
			ends++
		}
	}
	if ends != 1 {
		t.Fatalf("got %d EndMsgs, want 1: %s", ends, describe(msgs))
	}
	end, ok := msgs[len(msgs)-1].(input.EndMsg)
	if !ok {
		t.Fatalf("last message is %T, want the EndMsg: %s", msgs[len(msgs)-1], describe(msgs))
	}
	if !errors.Is(end.Err, want) {
		t.Errorf("EndMsg error = %v, want %v", end.Err, want)
	}
}

// describe lists msgs for a failure message.
func describe(msgs []tea.Msg) string {
	parts := make([]string, len(msgs))
	for i, m := range msgs {
		switch m := m.(type) {
		case input.LineMsg:
			parts[i] = fmt.Sprintf("line %d: %v %v", m.Line, m.Message, m.Err)
		case input.EndMsg:
			parts[i] = fmt.Sprintf("end: %v", m.Err)
		case input.FailMsg:
			parts[i] = fmt.Sprintf("fail: %v", m.Err)
		default:
			parts[i] = fmt.Sprintf("%T", m)
		}
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

// writeFile writes content to path, failing the test on an error.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// appendFile appends content to the file at path.
func appendFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

func TestStartRejectsBadSpec(t *testing.T) {
	cases := []struct {
		name string
		spec Spec
		want string
	}{
		{"neither", Spec{}, "set one of Run and Follow"},
		{"both", Spec{Run: []string{"true"}, Follow: "/tmp/f"}, "set only one"},
		{"run with last", Spec{Run: []string{"true"}, Last: 3}, "go with Follow"},
		{
			"run with through",
			Spec{Run: []string{"true"}, Through: []string{"cat"}},
			"go with Follow",
		},
		{"relative follow", Spec{Follow: "cards.jsonl"}, "not an absolute path"},
		{"negative last", Spec{Follow: "/tmp/f", Last: -1}, "below 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newRecorder()
			err := Start(context.Background(), tc.spec, rec.send)
			if !errors.Is(err, errBadSpec) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Start = %v, want a bad spec error with %q", err, tc.want)
			}
			if !strings.HasPrefix(err.Error(), "source: ") {
				t.Errorf("error %q has no package prefix", err)
			}
			checkEnd(t, rec.snapshot(), err)
		})
	}
}
