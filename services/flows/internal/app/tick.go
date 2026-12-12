package app

import (
	"context"
	"time"
)

// TickRetry is how long a tick loop waits after Tick returned an error
// before it ticks again, unless a run falls due or a poke comes first.
// Tick names a run it could not advance, and that run is due at once, so
// ticking again without a pause would spin on a store fault.
const TickRetry = 30 * time.Second

// ticker is what a tick loop drives: a workflow.Engine.
type ticker interface {
	Tick(ctx context.Context) (next time.Time, err error)
}

// tickLoop advances the runs of one workflow until its context ends.
type tickLoop struct {
	name  string
	eng   ticker
	poke  <-chan struct{}
	clock Clock
	logf  func(format string, args ...any)
}

// run ticks, then waits for the earliest of: the next wake time Tick
// returned, a poke, or TickRetry after an error. A zero wake time with no
// error waits for a poke alone. An error is logged once until Tick returns
// another error or none, so a lasting fault does not flood the log.
func (l tickLoop) run(ctx context.Context) {
	var lastErr string
	for ctx.Err() == nil {
		next, err := l.eng.Tick(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if msg := err.Error(); msg != lastErr {
				l.logf("flows: workflow %s: %v", l.name, err)
				lastErr = msg
			}
			if retry := l.clock.Now().Add(TickRetry); next.IsZero() || retry.Before(next) {
				next = retry
			}
		} else {
			lastErr = ""
		}
		l.sleep(ctx, next)
	}
}

// sleep returns when the clock reaches until (never, for a zero until), a
// poke comes or ctx ends.
func (l tickLoop) sleep(ctx context.Context, until time.Time) {
	var alarm <-chan struct{}
	if !until.IsZero() {
		ch, stop := l.clock.Alarm(until)
		defer stop()
		alarm = ch
	}
	select {
	case <-ctx.Done():
	case <-l.poke:
	case <-alarm:
	}
}
