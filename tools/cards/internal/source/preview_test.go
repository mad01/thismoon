package source

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/input"
)

// testSettle is the settle of most Previews in these tests.
const testSettle = 20 * time.Millisecond

// previewed is a Preview under test with what it sent.
type previewed struct {
	*Preview
	rec *recorder
}

// startPreview returns a Preview with settle and timeout that records what
// it sends. The test's cleanup closes it.
func startPreview(t *testing.T, settle, timeout time.Duration) previewed {
	t.Helper()
	rec := newRecorder()
	p := newPreview(rec.send, settle, timeout)
	t.Cleanup(p.Close)
	return previewed{Preview: p, rec: rec}
}

// waitForText waits for the first message, which must be a TextMsg, and
// returns it.
func (p previewed) waitForText(t *testing.T) input.TextMsg {
	t.Helper()
	msgs := p.rec.waitFor(t, "a text", func(msgs []tea.Msg) bool { return len(msgs) > 0 })
	return texts(t, msgs)[0]
}

// closeAndTexts closes p and returns every TextMsg it sent.
func (p previewed) closeAndTexts(t *testing.T) []input.TextMsg {
	t.Helper()
	p.Close()
	return texts(t, p.rec.snapshot())
}

// texts returns msgs as TextMsgs, failing the test on any other message.
func texts(t *testing.T, msgs []tea.Msg) []input.TextMsg {
	t.Helper()
	out := make([]input.TextMsg, len(msgs))
	for i, m := range msgs {
		text, ok := m.(input.TextMsg)
		if !ok {
			t.Fatalf("message %d is %T, want only TextMsgs", i+1, m)
		}
		out[i] = text
	}
	return out
}

// checkTexts checks that got is one TextMsg per text in want, in order,
// none with an error.
func checkTexts(t *testing.T, got []input.TextMsg, want ...string) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(got); i++ {
		ok = got[i].Text == want[i] && got[i].Err == nil
	}
	if !ok {
		t.Errorf("texts = %+v, want %q without errors", got, want)
	}
}

// shArgv is an argv that runs script with sh, args as its $1 and on.
func shArgv(script string, args ...string) []string {
	return append([]string{"sh", "-c", script, "sh"}, args...)
}

// checkNoFile fails the test when path exists.
func checkNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists or cannot be checked (%v), want it missing", path, err)
	}
}

func TestPreviewShowSendsOutput(t *testing.T) {
	rec := newRecorder()
	p := NewPreview(rec.send)
	t.Cleanup(p.Close)
	p.Show(Request{Argv: []string{"printf", `one\ntwo\n`}})
	rec.waitFor(t, "a text", func(msgs []tea.Msg) bool { return len(msgs) > 0 })
	p.Close()
	checkTexts(t, texts(t, rec.snapshot()), "one\ntwo\n")
}

func TestPreviewEnvAndDirReachCommand(t *testing.T) {
	t.Setenv("CARDS_PREVIEW_BASE", "base")
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := startPreview(t, testSettle, waitLimit)
	p.Show(Request{
		Argv: shArgv(`printf '%s %s %s' "$CARDS_PREVIEW_BASE" "$CARDS_PREVIEW_ADDED" "$(pwd -P)"`),
		Env:  []string{"CARDS_PREVIEW_ADDED=added"},
		Dir:  dir,
	})
	checkTexts(t, []input.TextMsg{p.waitForText(t)}, "base added "+resolved)
}

func TestPreviewBurstRunsOnlyTheLast(t *testing.T) {
	dir := t.TempDir()
	p := startPreview(t, 100*time.Millisecond, waitLimit)
	for i := 1; i <= 5; i++ {
		argv := shArgv(`echo "$1" >>runs; printf '%s' "$1"`, strconv.Itoa(i))
		p.Show(Request{Argv: argv, Dir: dir})
	}
	p.waitForText(t)
	checkTexts(t, p.closeAndTexts(t), "5")
	if runs, err := os.ReadFile(filepath.Join(dir, "runs")); err != nil || string(runs) != "5\n" {
		t.Errorf("runs = %q %v, want only the last Show's", runs, err)
	}
}

func TestPreviewShowStopsRunInProgress(t *testing.T) {
	dir := t.TempDir()
	p := startPreview(t, testSettle, waitLimit)
	// The old run's shell outlives its SIGTERM a moment, and the new run
	// says whether it started while that shell was still there.
	old := `trap 'sleep 0.3; exit 0' TERM; echo $$ >pid; sleep 60 | cat`
	p.Show(Request{Argv: shArgv(old), Dir: dir})
	pgid := waitForPID(t, filepath.Join(dir, "pid"))

	check := `if kill -0 "$(cat pid)" 2>/dev/null; then printf overlap; else printf new; fi`
	p.Show(Request{Argv: shArgv(check), Dir: dir})
	p.waitForText(t)
	checkTexts(t, p.closeAndTexts(t), "new")
	waitGroupGone(t, pgid)
}

func TestPreviewZeroRequestClearsAtOnce(t *testing.T) {
	dir := t.TempDir()
	// With a settle this long only a text sent at once can arrive.
	p := startPreview(t, time.Hour, waitLimit)
	p.Show(Request{Argv: shArgv(`: >ran`), Dir: dir})
	p.Show(Request{})
	p.waitForText(t)
	checkTexts(t, p.closeAndTexts(t), "")
	checkNoFile(t, filepath.Join(dir, "ran"))
}

func TestPreviewZeroRequestStopsRun(t *testing.T) {
	dir := t.TempDir()
	p := startPreview(t, testSettle, waitLimit)
	p.Show(Request{Argv: shArgv(`echo $$ >pid; sleep 60 | cat`), Dir: dir})
	pgid := waitForPID(t, filepath.Join(dir, "pid"))
	p.Show(Request{})
	p.waitForText(t)
	waitGroupGone(t, pgid)
	checkTexts(t, p.closeAndTexts(t), "")
}

// checkFailed checks that got is the one TextMsg of a Fail with want: the
// error and no text.
func checkFailed(t *testing.T, got []input.TextMsg, want error) {
	t.Helper()
	if len(got) != 1 || got[0].Text != "" || !errors.Is(got[0].Err, want) {
		t.Errorf("texts = %+v, want one with error %v and no text", got, want)
	}
}

func TestPreviewFailSendsItsErrorAtOnceWithoutARun(t *testing.T) {
	dir := t.TempDir()
	refused := errors.New("refused")
	// With a settle this long only a text sent at once can arrive.
	p := startPreview(t, time.Hour, waitLimit)
	p.Show(Request{Argv: shArgv(`: >ran`), Dir: dir})
	p.Fail(refused)
	p.waitForText(t)
	checkFailed(t, p.closeAndTexts(t), refused)
	checkNoFile(t, filepath.Join(dir, "ran"))
}

func TestPreviewFailStopsRun(t *testing.T) {
	dir := t.TempDir()
	refused := errors.New("refused")
	p := startPreview(t, testSettle, waitLimit)
	p.Show(Request{Argv: shArgv(`echo $$ >pid; sleep 60 | cat`), Dir: dir})
	pgid := waitForPID(t, filepath.Join(dir, "pid"))
	p.Fail(refused)
	p.waitForText(t)
	waitGroupGone(t, pgid)
	checkFailed(t, p.closeAndTexts(t), refused)
}

func TestPreviewFailedRunSendsTextAndError(t *testing.T) {
	p := startPreview(t, testSettle, waitLimit)
	p.Show(Request{Argv: shArgv(`printf partial; echo early >&2; echo broke >&2; exit 3`)})
	got := p.waitForText(t)
	var exitErr *exec.ExitError
	if got.Text != "partial" || !errors.As(got.Err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("got %q %v, want the output and an exit error with status 3", got.Text, got.Err)
	}
	if msg := got.Err.Error(); !strings.HasPrefix(msg, "source: sh -c") ||
		!strings.HasSuffix(msg, ": broke") {
		t.Errorf("error %q, want the command named and the last stderr line at the end", msg)
	}
}

func TestPreviewCommandThatCannotStart(t *testing.T) {
	const name = "cards-preview-test-no-such-program"
	p := startPreview(t, testSettle, waitLimit)
	p.Show(Request{Argv: []string{name}})
	got := p.waitForText(t)
	if got.Text != "" || !errors.Is(got.Err, exec.ErrNotFound) ||
		!strings.Contains(got.Err.Error(), "start "+name) {
		t.Errorf("got %q %v, want no text and a start error naming %s", got.Text, got.Err, name)
	}
}

func TestPreviewCutsOutputAtCap(t *testing.T) {
	dir := t.TempDir()
	p := startPreview(t, testSettle, waitLimit)
	p.Show(Request{Argv: shArgv(`echo $$ >pid; yes cards`), Dir: dir})
	got := p.waitForText(t)
	waitGroupGone(t, waitForPID(t, filepath.Join(dir, "pid")))
	if got.Err != nil {
		t.Errorf("error = %v, want none for a cut output", got.Err)
	}
	body, cut := strings.CutSuffix(got.Text, "\n"+previewCutLine)
	if !cut || !strings.HasPrefix(body, "cards\ncards\n") {
		t.Fatalf("text of %d bytes does not end with the cut line", len(got.Text))
	}
	if len(body) != maxPreviewBytes {
		t.Errorf("kept %d bytes of output, want %d", len(body), maxPreviewBytes)
	}
}

func TestPreviewTimeoutStopsRun(t *testing.T) {
	dir := t.TempDir()
	p := startPreview(t, testSettle, 200*time.Millisecond)
	script := `echo $$ >pid; printf partial; echo waiting >&2; sleep 60 | cat`
	p.Show(Request{Argv: shArgv(script), Dir: dir})
	got := p.waitForText(t)
	if got.Text != "partial" || !errors.Is(got.Err, errTookTooLong) {
		t.Fatalf("got %q %v, want the output and errTookTooLong", got.Text, got.Err)
	}
	if msg := got.Err.Error(); !strings.HasPrefix(msg, "source: sh -c") ||
		!strings.HasSuffix(msg, ": waiting") {
		t.Errorf("error %q, want the command named and the last stderr line at the end", msg)
	}
	waitGroupGone(t, waitForPID(t, filepath.Join(dir, "pid")))
}

func TestPreviewReplacesInvalidUTF8(t *testing.T) {
	p := startPreview(t, testSettle, waitLimit)
	p.Show(Request{Argv: []string{"printf", `a\377b\n`}})
	checkTexts(t, []input.TextMsg{p.waitForText(t)}, "a�b\n")
}

func TestPreviewCloseStopsRunAndSends(t *testing.T) {
	dir := t.TempDir()
	rec := newRecorder()
	var closed atomic.Bool
	p := newPreview(func(msg tea.Msg) {
		if closed.Load() {
			t.Errorf("sent %T after Close returned", msg)
		}
		rec.send(msg)
	}, testSettle, waitLimit)
	p.Show(Request{Argv: shArgv(`echo $$ >pid; sleep 60 | cat`), Dir: dir})
	pgid := waitForPID(t, filepath.Join(dir, "pid"))

	began := time.Now()
	p.Close()
	closed.Store(true)
	if took := time.Since(began); took > stopGrace+time.Second {
		t.Errorf("Close took %v", took)
	}
	waitGroupGone(t, pgid)
	if msgs := rec.snapshot(); len(msgs) > 0 {
		t.Errorf("got %s, want nothing", describe(msgs))
	}
}

func TestPreviewShowAfterCloseDoesNothing(t *testing.T) {
	dir := t.TempDir()
	p := startPreview(t, testSettle, waitLimit)
	p.Close()
	p.Show(Request{Argv: shArgv(`: >ran`), Dir: dir})
	p.Show(Request{})
	p.Close() // a second Close returns too
	// Give a run that should not start the time it would take.
	time.Sleep(5 * testSettle)
	if msgs := p.rec.snapshot(); len(msgs) > 0 {
		t.Errorf("got %s, want nothing", describe(msgs))
	}
	checkNoFile(t, filepath.Join(dir, "ran"))
}

func TestPreviewShowDoesNotWaitForSend(t *testing.T) {
	rec := newRecorder()
	sending := make(chan struct{}, 1)
	release := make(chan struct{})
	p := newPreview(func(msg tea.Msg) {
		select {
		case sending <- struct{}{}:
		default:
		}
		<-release
		rec.send(msg)
	}, testSettle, waitLimit)
	t.Cleanup(p.Close)
	// Cleanups run last first: the send goes on before Close waits for it.
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)

	p.Show(Request{Argv: []string{"printf", "a"}})
	select {
	case <-sending:
	case <-time.After(waitLimit):
		t.Fatal("no send started")
	}
	shown := make(chan struct{})
	go func() {
		defer close(shown)
		p.Show(Request{Argv: []string{"printf", "b"}})
		p.Show(Request{})
	}()
	select {
	case <-shown:
	case <-time.After(waitLimit):
		t.Fatal("Show waited for the send in progress")
	}
	unblock()
	rec.waitFor(t, "two texts", func(msgs []tea.Msg) bool { return len(msgs) == 2 })
	// The send in progress ends; b never runs, as the zero Request came
	// before the loop took it.
	checkTexts(t, texts(t, rec.snapshot()), "a", "")
}
