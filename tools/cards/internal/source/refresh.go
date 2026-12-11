package source

import (
	"context"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/fsnotify/fsnotify"

	"github.com/mad01/thismoon/tools/cards/internal/input"
)

// settleCapFactor bounds the wait Settle gives: a run is due at the latest
// this many times Settle after the first trigger it is for, so a steady flow
// of triggers cannot hold it off.
const settleCapFactor = 10

// restart runs spec.Run, then again spec.Restart after each time it ends,
// until ctx is done, which returns nil. A run that fails sends an
// input.FailMsg. The wait starts when a run ends, so a command that fails at
// once does not spin.
func restart(ctx context.Context, spec Spec, send func(tea.Msg)) error {
	c := command{argv: spec.Run, dir: spec.Dir}
	for {
		if err := c.run(ctx, send); err != nil && ctx.Err() == nil {
			send(input.FailMsg{Err: err})
		}
		if !sleep(ctx, spec.Restart) {
			return nil
		}
	}
}

// refresh runs spec.Run once, then again after each settled trigger of
// spec.Refresh, until ctx is done, which returns nil, or the watch of
// Changed fails. The runs and the trigger streams send from goroutines of
// their own, so send goes through oneAtATime.
func refresh(ctx context.Context, spec Spec, send func(tea.Msg)) error {
	var wg sync.WaitGroup
	defer wg.Wait() // runs after cancel, which stops what wg waits for
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	send = oneAtATime(send)

	r := &refresher{
		cmd:    command{argv: spec.Run, dir: spec.Dir},
		send:   send,
		wg:     &wg,
		settle: settler{settle: spec.Refresh.Settle},
		fired:  make(chan struct{}, 1),
		ran:    make(chan struct{}, 1),
	}
	// The watch starts before the first run, so no change falls between
	// what the run reads and the watch.
	if len(spec.Refresh.Changed) > 0 {
		changes, err := watchChanges(spec.Refresh.Changed)
		if err != nil {
			return err
		}
		defer changes.close()
		r.changes = changes
	}
	if spec.Refresh.Every > 0 {
		ticker := time.NewTicker(spec.Refresh.Every)
		defer ticker.Stop()
		r.tick = ticker.C
	}
	for _, argv := range spec.Refresh.Streams {
		s := triggerStream{cmd: command{argv: argv, dir: spec.Dir}, delay: streamRestartDelay}
		wg.Go(func() { s.run(ctx, r.fire, send) })
	}
	return r.loop(ctx)
}

// refresher starts the runs of a Refresh. Its loop owns every field; the
// goroutines of runs and trigger streams only use cmd, send, wg and the
// channels.
type refresher struct {
	cmd     command
	send    func(tea.Msg)
	wg      *sync.WaitGroup
	settle  settler
	running bool
	changes *changeWatch     // nil without Changed
	tick    <-chan time.Time // nil without Every
	fired   chan struct{}    // a trigger stream printed a line; holds one at most
	ran     chan struct{}    // the run ended; holds one at most, as one runs at a time
}

// loop starts the first run, then takes triggers and starts a run each
// time they are due and no run is going, until ctx is done, which returns
// nil, or the watch of Changed fails.
func (r *refresher) loop(ctx context.Context) error {
	var events <-chan fsnotify.Event
	var watchErrs <-chan error
	if r.changes != nil {
		events, watchErrs = r.changes.watcher.Events, r.changes.watcher.Errors
	}
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	r.startRun(ctx)
	for {
		due := r.next(ctx, timer)
		select {
		case <-ctx.Done():
			return nil
		case <-r.ran:
			r.running = false
		case <-r.fired:
			r.trigger()
		case <-r.tick:
			r.trigger()
		case ev, ok := <-events:
			if !ok {
				return watchClosed(r.changes.what)
			}
			if r.changes.changed(ev) {
				r.trigger()
			}
		case err, ok := <-watchErrs:
			if err := watchFailed(r.changes.what, err, ok); err != nil {
				return err
			}
			r.trigger() // an overflow lost events, so something may have changed
		case <-due:
		}
	}
}

// next starts a run when the pending triggers are due and none is going.
// Otherwise it returns a channel that gets a value when they are due, or
// nil when no trigger is pending or a run is going.
func (r *refresher) next(ctx context.Context, timer *time.Timer) <-chan time.Time {
	if r.running {
		return nil
	}
	wait, now := r.settle.due(timer)
	if now {
		r.settle.clear()
		r.startRun(ctx)
	}
	return wait
}

// startRun starts a run of the command on a goroutine of its own. A run
// that fails, while ctx is not done, sends an input.FailMsg.
func (r *refresher) startRun(ctx context.Context) {
	r.running = true
	r.wg.Go(func() {
		if err := r.cmd.run(ctx, r.send); err != nil && ctx.Err() == nil {
			r.send(input.FailMsg{Err: err})
		}
		r.ran <- struct{}{}
	})
}

// trigger records a trigger that came now.
func (r *refresher) trigger() {
	r.settle.trigger(time.Now())
}

// fire records a line from a trigger stream. Lines that come before the
// loop takes one are one trigger. Safe on any goroutine.
func (r *refresher) fire() {
	select {
	case r.fired <- struct{}{}:
	default:
	}
}

// settler says when pending triggers are due to give a run: once no
// trigger came for settle, and at the latest settleCapFactor times settle
// after the first of them.
type settler struct {
	settle      time.Duration
	pending     bool
	first, last time.Time // of the pending triggers
}

// trigger records a trigger at now.
func (s *settler) trigger(now time.Time) {
	if !s.pending {
		s.pending, s.first = true, now
	}
	s.last = now
}

// dueAt returns when the pending triggers are due, and false when there
// are none.
func (s *settler) dueAt() (time.Time, bool) {
	if !s.pending {
		return time.Time{}, false
	}
	quiet := s.last.Add(s.settle)
	latest := s.first.Add(settleCapFactor * s.settle)
	if latest.Before(quiet) {
		return latest, true
	}
	return quiet, true
}

// due reports true when the pending triggers are due now. When they are
// due later it resets timer to fire then and returns its channel; with none
// pending it returns nil.
func (s *settler) due(timer *time.Timer) (<-chan time.Time, bool) {
	at, pending := s.dueAt()
	if !pending {
		return nil, false
	}
	if wait := time.Until(at); wait > 0 {
		timer.Reset(wait)
		return timer.C, false
	}
	return nil, true
}

// clear forgets the pending triggers, once the run they gave has started.
func (s *settler) clear() {
	s.pending = false
}

// oneAtATime returns send made safe for several goroutines: one call runs
// at a time.
func oneAtATime(send func(tea.Msg)) func(tea.Msg) {
	var mu sync.Mutex
	return func(msg tea.Msg) {
		mu.Lock()
		defer mu.Unlock()
		send(msg)
	}
}

// sleep waits d and reports true, or false when ctx is done first.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
