package app

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/schedule"
)

// ScheduleLook is the longest the scheduler waits between two looks. A
// look reads the wall clock, so a firing missed while the Mac slept starts
// within this time of its wake, and a firing that waits for an earlier run
// starts within this time of that run's end.
const ScheduleLook = time.Minute

// firingInput is the input of a scheduled run:
// {"schedule": {"at": "2026-12-12T06:30:00Z", "spec": "daily 07:30"}}.
type firingInput struct {
	Schedule firing `json:"schedule"`
}

// firing is one scheduled start. At is the firing, not the start, so a run
// that starts late can tell.
type firing struct {
	At   time.Time `json:"at"`
	Spec string    `json:"spec"`
}

// specOf returns the schedule s declares: the zero Spec for none.
func specOf(s config.Schedule) (schedule.Spec, error) {
	switch s.Kind {
	case "":
		return schedule.Spec{}, nil
	case config.ScheduleEvery:
		return schedule.Every(s.Every)
	case config.ScheduleDaily:
		return schedule.Daily(s.Hour, s.Minute)
	}
	return schedule.Spec{}, fmt.Errorf("schedule kind %q: use %q or %q",
		s.Kind, config.ScheduleEvery, config.ScheduleDaily)
}

// overlapOf returns what a firing of def does while an earlier scheduled
// run is unfinished; a config built by hand may leave it out.
func overlapOf(def config.Workflow) config.Overlap {
	return cmp.Or(def.Schedule.Overlap, config.DefaultOverlap)
}

// scheduleLoop starts the firings of the workflows with a schedule until
// ctx ends. It looks, then waits for the next firing or ScheduleLook,
// whichever comes first, and looks again. Each look decides from the
// clock's time alone, never from how long the wait took, so a timer that
// stops while the Mac sleeps delays a missed firing by at most
// ScheduleLook after the wake. With no workflow with a schedule it returns
// at once.
func (a *App) scheduleLoop(ctx context.Context) {
	if len(a.scheduled) == 0 {
		return
	}
	for ctx.Err() == nil {
		now := a.clock.Now()
		until := now.Add(ScheduleLook)
		if next := a.fireAll(now); next.Before(until) {
			until = next
		}
		alarm, stop := a.clock.Alarm(until)
		select {
		case <-ctx.Done():
		case <-alarm:
		}
		stop()
	}
}

// fireAll fires each workflow with a schedule at now (fire) and records how
// its schedule stands. It pokes the tick loops only once every firing of
// the look has started, so a workflow that waits for another's event
// exists before that one can run. It returns the earliest next firing.
func (a *App) fireAll(now time.Time) time.Time {
	var next time.Time
	var started []*engine
	for _, e := range a.scheduled {
		prev := a.scheduleOf(e.def.Name)
		st, created := a.fire(e, now, prev)
		a.setSchedule(e.def.Name, st)
		if st.Error != "" && st.Error != prev.Error {
			log.Printf("flows: workflow %s: schedule: %s", e.def.Name, st.Error)
		}
		if created {
			started = append(started, e)
		}
		if next.IsZero() || st.Next.Before(next) {
			next = st.Next
		}
	}
	for _, e := range started {
		e.wake()
	}
	return next
}

// fire takes the newest firing of e at or before now and starts its run,
// unless (1) a run with its id exists, (2) it is older than prune_after,
// so a pruned firing never fires again (the dispatcher's boundary for an
// event), or (3) overlap is "wait" and an earlier scheduled run of e is
// unfinished. A start is no try: the limits count the run's steps. fire
// returns how the schedule stands after, from prev, how it stood after the
// look before, and whether it started a run.
func (a *App) fire(e *engine, now time.Time, prev ScheduleState) (ScheduleState, bool) {
	at := e.spec.Latest(now, a.loc)
	st := ScheduleState{
		Spec: prev.Spec, Overlap: prev.Overlap,
		Dropped: prev.Dropped, DroppedSinceStart: prev.DroppedSinceStart,
		Next: e.spec.Next(now, a.loc), Last: at, Run: e.def.Name + "." + schedule.Key(at),
	}
	if prev.Skipped == SkipWaiting && !prev.Last.Equal(at) {
		// the firing that waited never started: a newer one took its place
		st.Dropped++
		st.DroppedSinceStart++
	}
	_, exists, err := e.eng.Find(st.Run)
	switch {
	case err != nil:
		st.Error = fmt.Sprintf("read %s: %v", st.Run, err)
		return st, false
	case exists:
		st.DroppedSinceStart = 0 // Last has its run, so no firing waits
		return st, false
	case a.pruneAfter > 0 && now.Sub(at) > a.pruneAfter:
		st.Skipped = SkipTooOld
		return st, false
	}
	if overlapOf(e.def) == config.OverlapWait {
		if id := a.oldestUnfinishedFiring(e.def.Name); id != "" {
			st.Skipped, st.BlockedBy = SkipWaiting, id
			return st, false
		}
	}
	input := firingInput{Schedule: firing{At: at.UTC(), Spec: e.spec.String()}}
	created, err := e.eng.Start(e.def.Name, st.Run, input)
	if err != nil {
		st.Error = fmt.Sprintf("start %s: %v", st.Run, err)
		return st, false
	}
	st.DroppedSinceStart = 0
	return st, created
}

// oldestUnfinishedFiring returns the id of the oldest unfinished run of a
// firing of the workflow name, or "" when there is none. A held run is
// unfinished. A run whose key only starts like a firing's, such as one
// started by hand as <name>.at-test, is none.
func (a *App) oldestUnfinishedFiring(name string) string {
	var oldest workflow.Info
	a.hub.scan(func(in workflow.Info) {
		key, ok := strings.CutPrefix(in.ID, name+".")
		if ok && schedule.IsKey(key) && (oldest.ID == "" || olderFirst(in, oldest) < 0) {
			oldest = in
		}
	})
	return oldest.ID
}
