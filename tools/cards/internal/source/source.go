// Package source starts the input of one board panel: a command whose
// standard output is the card lines, or a file followed the way tail -F
// follows one, its lines optionally piped through a filter command. The
// command runs once, or again after it ends (Restart), or again whenever a
// trigger fires (Refresh): a changed file or folder, a line from a command
// that keeps running, or a timer. The lines go through input.Read, so a
// panel gets the same input.LineMsg and input.EndMsg messages stdin gives,
// plus an input.FailMsg for a failure the input outlives. A Preview starts
// the input of a text panel instead: a command run for the card under
// another panel's cursor, once that cursor has settled, its whole output
// sent as one input.TextMsg; a newer card stops the run for the old one.
// The package is an I/O edge: it starts processes, reads files and watches
// folders, and knows nothing of panels or drawing.
package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"time"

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
	// Dir is the working directory for Run, Through and the trigger
	// streams of Refresh. Empty means the current one.
	Dir string
	// Restart goes with Run: start the command again this long after it
	// ends, cleanly or not. Zero runs it once.
	Restart time.Duration
	// Refresh goes with Run: run the command again when a trigger fires.
	// Nil runs it once.
	Refresh *Refresh
}

// Refresh says what runs a Run command again. At least one trigger is set.
type Refresh struct {
	// Changed is absolute paths of files and folders. A write, create,
	// remove or rename of a file, or of any name directly in a folder, is a
	// trigger. A file need not exist yet, but its folder must.
	Changed []string
	// Streams is argvs of commands that keep running, started in Dir with
	// no shell added. Each line one prints on its standard output is a
	// trigger.
	Streams [][]string
	// Every is the time between timer triggers. Zero means no timer.
	Every time.Duration
	// Settle makes a burst of triggers give one run: the run starts once no
	// trigger came for Settle, and at the latest settleCapFactor times
	// Settle after the first. Zero runs at once.
	Settle time.Duration
}

// errBadSpec marks a Spec that breaks its rules, which is the caller's bug.
var errBadSpec = errors.New("source: bad spec")

// Start reads the lines of spec into send, each as an input.LineMsg, then
// sends one input.EndMsg as its last message and returns the error that
// EndMsg carries. It blocks until the input ends or ctx is done, so the
// caller runs it in a goroutine. It calls send from one goroutine at a time,
// and send must return, as tea.Program.Send does.
//
// With Restart the command starts again Restart after each time it ends.
// With Refresh it runs once at start and again after each settled trigger,
// never two at once: triggers that come during a run give one more run once
// it ends. A trigger stream that ends is started again after
// streamRestartDelay. Either way a run that fails, and a trigger stream that
// ends, send an input.FailMsg, and the input goes on.
//
// The error is ctx's error when ctx is done, however the input ended.
// Otherwise it is:
//   - for a bad spec, what is wrong with it; nothing is started;
//   - for Run, nil on a clean exit, else an error naming the command that
//     ends with the last line of its stderr, when it wrote one;
//   - for Run with Restart, none: it ends only when ctx is done;
//   - for Run with Refresh, which ends only when ctx is done unless the
//     watch of Changed fails, that failure;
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
	case follow && (s.Restart != 0 || s.Refresh != nil):
		return fmt.Errorf("%w: Restart and Refresh go with Run, not Follow", errBadSpec)
	case follow && !filepath.IsAbs(s.Follow):
		return fmt.Errorf("%w: Follow %q is not an absolute path", errBadSpec, s.Follow)
	case s.Last < 0:
		return fmt.Errorf("%w: Last %d is below 0", errBadSpec, s.Last)
	case s.Restart < 0:
		return fmt.Errorf("%w: Restart %v is below 0", errBadSpec, s.Restart)
	case s.Restart > 0 && s.Refresh != nil:
		return fmt.Errorf("%w: set only one of Restart and Refresh", errBadSpec)
	case s.Refresh != nil:
		return s.Refresh.check()
	}
	return nil
}

// check reports the first rule r breaks.
func (r *Refresh) check() error {
	switch {
	case len(r.Changed) == 0 && len(r.Streams) == 0 && r.Every == 0:
		return fmt.Errorf("%w: Refresh has no trigger: set Changed, Streams or Every", errBadSpec)
	case r.Every < 0:
		return fmt.Errorf("%w: Every %v is below 0", errBadSpec, r.Every)
	case r.Settle < 0:
		return fmt.Errorf("%w: Settle %v is below 0", errBadSpec, r.Settle)
	case slices.ContainsFunc(r.Streams, func(argv []string) bool { return len(argv) == 0 }):
		return fmt.Errorf("%w: a Streams argv is empty", errBadSpec)
	}
	for _, path := range r.Changed {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%w: Changed %q is not an absolute path", errBadSpec, path)
		}
	}
	return nil
}

// start runs the kind of source s names until it ends.
func (s Spec) start(ctx context.Context, send func(tea.Msg)) error {
	switch {
	case s.Refresh != nil:
		return refresh(ctx, s, send)
	case s.Restart > 0:
		return restart(ctx, s, send)
	case len(s.Run) > 0:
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
