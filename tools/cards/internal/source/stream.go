package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/input"
)

// streamRestartDelay is how long after a trigger stream ends it starts
// again. A variable only so tests can shorten it.
var streamRestartDelay = 5 * time.Second

// streamReadChunk is the most read from a trigger stream at once.
const streamReadChunk = 4 << 10

// triggerStream is a command of a Refresh that keeps running. Each line it
// prints on its standard output is a trigger; the text is not used.
type triggerStream struct {
	cmd   command
	delay time.Duration // from its end to its next start
}

// run keeps s running until ctx is done, calling fire for its lines. Each
// time s ends, or fails to start, run sends an input.FailMsg that says so
// and starts it again after delay.
func (s triggerStream) run(ctx context.Context, fire func(), send func(tea.Msg)) {
	for {
		err := s.once(ctx, fire)
		if ctx.Err() != nil {
			return
		}
		send(input.FailMsg{Err: err})
		if !sleep(ctx, s.delay) {
			return
		}
	}
}

// once runs s to its end and returns an error naming s that says it ended,
// with why when it failed, or why it did not start.
func (s triggerStream) once(ctx context.Context, fire func()) error {
	name := commandName(s.cmd.argv)
	end, err := s.cmd.runReading(ctx, func(r io.Reader) error { return readTriggers(r, fire) })
	if err != nil {
		return fmt.Errorf("source: start trigger %s: %w", name, err)
	}
	if cause := end.failure(); cause != nil {
		return fmt.Errorf("source: trigger %s ended: %w", name, cause)
	}
	if end.readErr != nil {
		return fmt.Errorf("source: trigger %s ended: read: %w", name, end.readErr)
	}
	return fmt.Errorf("source: trigger %s ended", name)
}

// readTriggers calls fire for the complete lines r yields, until r ends:
// nil at its end, else the read error. Triggers close together give one
// run anyway, so a read that ends lines calls fire once.
func readTriggers(r io.Reader, fire func()) error {
	buf := make([]byte, streamReadChunk)
	for {
		n, err := r.Read(buf)
		if bytes.IndexByte(buf[:n], '\n') >= 0 {
			fire()
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
