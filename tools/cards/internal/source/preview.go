package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/input"
)

// previewSettle is how long a Show waits for a newer one before its command
// runs. A Preview keeps it in a field, so tests can shorten it.
const previewSettle = 150 * time.Millisecond

// previewTimeout bounds one run of a preview command. A Preview keeps it in a
// field, so tests can shorten it.
const previewTimeout = 30 * time.Second

// maxPreviewBytes caps the standard output one run of a preview command
// gives.
const maxPreviewBytes = 1 << 20

// previewCutLine is the last line of the text of a run whose output passed
// maxPreviewBytes.
var previewCutLine = fmt.Sprintf("[output cut at %d MiB]\n", maxPreviewBytes>>20)

// errTookTooLong is why a preview run stopped at its timeout failed.
var errTookTooLong = errors.New("took too long")

// Request is the command a Preview runs for one card.
type Request struct {
	// Argv is the argv to start, with no shell added. Its standard input is
	// /dev/null. Empty means there is no card to show.
	Argv []string
	// Env is added to the process environment (os.Environ) of the command.
	Env []string
	// Dir is the working directory. Empty means the current one.
	Dir string
}

// Preview runs one command at a time for a text panel and sends each
// result as an input.TextMsg.
type Preview struct {
	send    func(tea.Msg)
	timeout time.Duration      // previewTimeout, shorter in tests
	wake    chan struct{}      // a Show came; holds one at most
	results chan previewResult // a run ended; holds one at most, as one runs at a time
	closing chan struct{}      // closed by Close
	wg      sync.WaitGroup     // the loop and the run going

	mu      sync.Mutex
	newest  shown              // the last Show
	stopRun context.CancelFunc // stops the run going; nil when none
	closed  bool

	// The loop owns these.
	pending settler // the Show in want, until its run starts; previewSettle, shorter in tests
	want    shown   // the Show the loop took last
	running bool
}

// shown is one Show or Fail: its request, or the error a Fail sends in
// place of a run, and its number, one more than the one before it.
type shown struct {
	req  Request
	fail error
	seq  uint64
}

// previewResult is what the run for the Show numbered seq gave.
type previewResult struct {
	seq uint64
	msg input.TextMsg
}

// NewPreview returns a Preview that sends through send. Call Close when done.
func NewPreview(send func(tea.Msg)) *Preview {
	return newPreview(send, previewSettle, previewTimeout)
}

// newPreview is NewPreview with the settle and the timeout given.
func newPreview(send func(tea.Msg), settle, timeout time.Duration) *Preview {
	p := &Preview{
		send:    send,
		timeout: timeout,
		wake:    make(chan struct{}, 1),
		results: make(chan previewResult, 1),
		closing: make(chan struct{}),
		pending: settler{settle: settle},
	}
	p.wg.Go(p.loop)
	return p
}

// Show asks for the output of req's command. It stops the run in progress,
// if any, whose result is then never sent: only the newest Show's result
// reaches send. After a settle of previewSettle with no newer Show, the
// command runs and its output is sent; a steady flow of Shows holds a run
// off settleCapFactor times that at most. A zero Request (no Argv) sends an
// empty input.TextMsg at once instead, unless a newer Show came first:
// there is no card to show.
//
// The output is the command's standard output read whole, invalid UTF-8
// replaced. Past maxPreviewBytes the command is stopped and the text ends
// with a line that says it was cut. A run that fails sends the text with
// the error, which names the command and ends with the last line of its
// stderr; a run past previewTimeout is stopped and fails with
// errTookTooLong.
//
// Show returns at once: it never waits for a command or for send.
func (p *Preview) Show(req Request) {
	p.replace(shown{
		req: Request{Argv: slices.Clone(req.Argv), Env: slices.Clone(req.Env), Dir: req.Dir},
	})
}

// Fail sends an input.TextMsg with err and no text at once, in place of a
// run, unless a newer Show or Fail came first. Like Show, it stops the run
// in progress, whose result is then never sent, and it returns at once.
func (p *Preview) Fail(err error) { p.replace(shown{fail: err}) }

// replace makes next the newest Show, numbered one past the one before it,
// stops the run in progress and wakes the loop. After Close it does nothing.
func (p *Preview) replace(next shown) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	next.seq = p.newest.seq + 1
	p.newest = next
	if p.stopRun != nil {
		p.stopRun()
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Close stops the run in progress and waits for every goroutine of p, so
// nothing is sent once it returns. Show after Close does nothing. A send in
// progress holds Close up, so call it where send returns, such as after the
// program it sends to has ended, not from that program's update loop.
func (p *Preview) Close() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		if p.stopRun != nil {
			p.stopRun()
		}
		close(p.closing)
	}
	p.mu.Unlock()
	p.wg.Wait()
}

// loop takes Shows and ended runs until Close. It is the only goroutine
// that calls send.
func (p *Preview) loop() {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		due := p.next(timer)
		select {
		case <-p.closing:
			return
		case <-p.wake:
			p.take()
		case res := <-p.results:
			p.ran(res)
		case <-due:
		}
	}
}

// take takes the newest Show. A Fail sends its error and a zero Request
// sends the empty text, and both drop the pending one; any other is pending
// until it settles.
func (p *Preview) take() {
	p.mu.Lock()
	p.want = p.newest
	p.mu.Unlock()
	if p.want.fail != nil || len(p.want.req.Argv) == 0 {
		p.pending.clear()
		p.deliver(p.want.seq, input.TextMsg{Err: p.want.fail})
		return
	}
	p.pending.trigger(time.Now())
}

// next starts the run for the Show in want once it has settled and no run
// is going. Otherwise it returns a channel that gets a value when the Show
// has settled, or nil when no Show is pending or a run is going.
func (p *Preview) next(timer *time.Timer) <-chan time.Time {
	if p.running {
		return nil
	}
	wait, now := p.pending.due(timer)
	if now {
		p.pending.clear()
		p.startRun(p.want)
	}
	return wait
}

// startRun runs the command of want on a goroutine of its own, unless a
// newer Show came, whose take is then due, or p is closed. The result goes
// to p.results.
func (p *Preview) startRun(want shown) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || want.seq != p.newest.seq {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	p.stopRun = stop
	p.running = true
	p.wg.Go(func() {
		defer stop()
		p.results <- previewResult{seq: want.seq, msg: runText(ctx, want.req, p.timeout)}
	})
}

// ran takes the result of the run that ended and sends it, unless a newer
// Show came.
func (p *Preview) ran(res previewResult) {
	p.running = false
	p.mu.Lock()
	p.stopRun = nil
	p.mu.Unlock()
	p.deliver(res.seq, res.msg)
}

// deliver sends msg when it is for the newest Show and p is not closed.
func (p *Preview) deliver(seq uint64, msg input.TextMsg) {
	p.mu.Lock()
	fresh := seq == p.newest.seq && !p.closed
	p.mu.Unlock()
	if fresh {
		p.send(msg)
	}
}

// runText runs req's command and returns its standard output as a TextMsg,
// as Show says. When ctx is done it stops the command.
func runText(ctx context.Context, req Request, timeout time.Duration) input.TextMsg {
	c := command{argv: req.Argv, dir: req.Dir, env: req.Env}
	name := commandName(c.argv)
	timed, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	running, stop := context.WithCancel(timed)
	defer stop()

	var out []byte
	end, err := c.runReading(running, func(r io.Reader) error {
		var readErr error
		out, readErr = io.ReadAll(io.LimitReader(r, maxPreviewBytes+1))
		if len(out) > maxPreviewBytes {
			stop() // the rest is not wanted
		}
		return readErr
	})
	if err != nil {
		return input.TextMsg{Err: startError(name, err)}
	}
	text := previewText(out)
	if len(out) > maxPreviewBytes {
		return input.TextMsg{Text: text} // the cut stopped it, not a failure
	}
	if errors.Is(timed.Err(), context.DeadlineExceeded) && end.failure() != nil {
		// Say why it was stopped, not the signal that stopped it.
		end.waitErr = fmt.Errorf("%w, stopped after %v", errTookTooLong, timeout)
	}
	return input.TextMsg{Text: text, Err: exitError(name, end)}
}

// previewText is out as text, each invalid UTF-8 sequence replaced by
// U+FFFD. Output past maxPreviewBytes is cut there and ends with
// previewCutLine.
func previewText(out []byte) string {
	if len(out) <= maxPreviewBytes {
		return strings.ToValidUTF8(string(out), "�")
	}
	text := strings.ToValidUTF8(string(out[:maxPreviewBytes]), "�")
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + previewCutLine
}
