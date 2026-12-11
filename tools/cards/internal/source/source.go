// Package source starts the input of one board panel: a command whose
// standard output is the card lines, or a file followed the way tail -F
// follows one, its lines optionally piped through a filter command. The
// lines go through input.Read, so a panel gets the same input.LineMsg and
// input.EndMsg messages stdin gives. The package is an I/O edge: it starts
// processes and reads files, and knows nothing of panels or drawing.
package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/input"
)

// Spec says where one panel's lines come from. Exactly one of Run and
// Follow is set.
type Spec struct {
	// Run is the argv to start, with no shell added. Its standard output is
	// the lines; its standard input is /dev/null.
	Run []string
	// Follow is the absolute path of a file to follow.
	Follow string
	// Last is how many complete lines of the file as it is Follow starts
	// with: 0 means none, only the lines appended later.
	Last int
	// Through is optional and goes with Follow: an argv the followed lines
	// are piped through, whose standard output is then the lines.
	Through []string
	// Dir is the working directory for Run and Through. Empty means the
	// current one.
	Dir string
}

// errBadSpec marks a Spec that breaks its rules, which is the caller's bug.
var errBadSpec = errors.New("source: bad spec")

// Start reads the lines of spec into send, each as an input.LineMsg, then
// sends one input.EndMsg as its last message and returns the error that
// EndMsg carries. It blocks until the input ends or ctx is done, so the
// caller runs it in a goroutine. It calls send only on its own goroutine,
// and send must return, as tea.Program.Send does.
//
// The error is ctx's error when ctx is done, however the input ended.
// Otherwise it is:
//   - for a bad spec, what is wrong with it; nothing is started;
//   - for Run, nil on a clean exit, else an error naming the command that
//     ends with the last line of its stderr, when it wrote one;
//   - for Follow, which ends only when ctx is done unless something fails,
//     the failure: the watch, a read, or the Through command ending, which
//     reads as for Run.
//
// When ctx is done Start stops the commands it started, with every process
// they started: SIGTERM, then SIGKILL after stopGrace. No goroutine it
// starts outlives it.
func Start(ctx context.Context, spec Spec, send func(tea.Msg)) error {
	err := spec.check()
	if err == nil {
		err = spec.start(ctx, send)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}
	send(input.EndMsg{Err: err})
	return err
}

// check reports the first rule s breaks.
func (s Spec) check() error {
	run, follow := len(s.Run) > 0, s.Follow != ""
	switch {
	case !run && !follow:
		return fmt.Errorf("%w: set one of Run and Follow", errBadSpec)
	case run && follow:
		return fmt.Errorf("%w: set only one of Run and Follow", errBadSpec)
	case run && (s.Last != 0 || len(s.Through) > 0):
		return fmt.Errorf("%w: Last and Through go with Follow, not Run", errBadSpec)
	case follow && !filepath.IsAbs(s.Follow):
		return fmt.Errorf("%w: Follow %q is not an absolute path", errBadSpec, s.Follow)
	case s.Last < 0:
		return fmt.Errorf("%w: Last %d is below 0", errBadSpec, s.Last)
	}
	return nil
}

// start runs the kind of source s names until it ends.
func (s Spec) start(ctx context.Context, send func(tea.Msg)) error {
	if len(s.Run) > 0 {
		return command{argv: s.Run, dir: s.Dir}.run(ctx, send)
	}
	return follow(ctx, s, send)
}

// readLines decodes the lines of r with input.Read, passing each LineMsg on
// to send. It keeps the EndMsg back and returns the read error it carried,
// so the caller sends the one EndMsg once it knows how the source ended.
func readLines(r io.Reader, send func(tea.Msg)) error {
	var readErr error
	input.Read(r, func(msg tea.Msg) {
		if end, ok := msg.(input.EndMsg); ok {
			readErr = end.Err
			return
		}
		send(msg)
	})
	return readErr
}
