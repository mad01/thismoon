package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/feed"
)

// pageWork is what handling one page of the feed has done so far.
type pageWork struct {
	touched map[*engine]bool // the workflows that got a start or a wake
	skipped Skipped
}

// wakeTarget is a wake of one workflow that an event's kind matches.
type wakeTarget struct {
	e    *engine
	wake config.Wake
}

// dispatch handles one page of the event feed, event by event (see
// handleEvent). A store fault stops it: the error goes back to the feed
// reader, which keeps its cursor and hands the page again later. The
// starts and wakes done before the fault then repeat harmlessly, since a
// start of a run that exists starts nothing and a wake sends the same
// value again. The page's skips count only once it is handled in full.
// Each workflow that got a start or a wake is poked, also when the page
// stopped.
func (a *App) dispatch(_ context.Context, page feed.Page) error {
	w := pageWork{touched: map[*engine]bool{}}
	defer func() {
		for e := range w.touched {
			e.wake()
		}
	}()
	for _, ev := range page.Events {
		if err := a.handleEvent(ev, &w); err != nil {
			return err
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.feed.Skipped.add(w.skipped)
	return nil
}

// handleEvent starts a run of every workflow whose `on` matches the
// event's kind, then sends the event to every run a matching wake names.
// An event older than prune_after does neither: its run may have been
// pruned, and a replayed event must not start it again.
func (a *App) handleEvent(ev feed.Event, w *pageWork) error {
	starts, wakes := a.matches(ev.Kind)
	if len(starts) == 0 && len(wakes) == 0 {
		return nil
	}
	if a.pruneAfter > 0 && a.clock.Now().Sub(ev.Time) > a.pruneAfter {
		w.skipped.TooOld++
		return nil
	}
	for _, e := range starts {
		if err := startFrom(e, ev, w); err != nil {
			return err
		}
	}
	for _, t := range wakes {
		if err := wakeFrom(t, ev, w); err != nil {
			return err
		}
	}
	return nil
}

// matches returns the workflows an event of kind starts and the wakes it
// matches, in workflow name order. The empty kind matches nothing.
func (a *App) matches(kind string) (starts []*engine, wakes []wakeTarget) {
	if kind == "" {
		return nil, nil
	}
	for _, name := range a.names {
		e := a.engines[name]
		if e.def.StartsOn(kind) {
			starts = append(starts, e)
		}
		for _, wk := range e.def.Wakes {
			if wk.Kind == kind {
				wakes = append(wakes, wakeTarget{e: e, wake: wk})
			}
		}
	}
	return starts, wakes
}

// startFrom starts the run of e that ev asks for, with the event as its
// input: <workflow>.<event key>, or <workflow>.<event id> for an event
// with no key. A run with that id that exists stays as it is, and counts
// as skipped. An id that is not a valid run id is skipped.
func startFrom(e *engine, ev feed.Event, w *pageWork) error {
	id := e.def.Name + "." + cmp.Or(ev.Key, ev.ID)
	if !validID.MatchString(id) {
		w.skipped.BadID++
		return nil
	}
	created, err := e.eng.Start(e.def.Name, id, ev.Raw)
	if err != nil {
		return fmt.Errorf("flows: start %s for event %s: %w", id, ev.ID, err)
	}
	if created {
		w.touched[e] = true
	} else {
		w.skipped.Exists++
	}
	return nil
}

// wakeFrom sends ev, as the value for the wake's wait, to the run
// <workflow>.<the event's tag>. An event without the tag, an id that is
// not a valid run id, a run that does not exist and one that has finished
// are skipped.
func wakeFrom(t wakeTarget, ev feed.Event, w *pageWork) error {
	key := ev.Tags[t.wake.Tag]
	if key == "" {
		w.skipped.NoTag++
		return nil
	}
	id := t.e.def.Name + "." + key
	if !validID.MatchString(id) {
		w.skipped.BadID++
		return nil
	}
	err := t.e.eng.Resume(id, t.wake.Wait, ev.Raw)
	switch {
	case errors.Is(err, workflow.ErrNotFound):
		w.skipped.NotFound++
	case errors.Is(err, workflow.ErrFinished):
		w.skipped.Finished++
	case err != nil:
		return fmt.Errorf("flows: wake %s at %s for event %s: %w", id, t.wake.Wait, ev.ID, err)
	default:
		w.touched[t.e] = true
	}
	return nil
}
