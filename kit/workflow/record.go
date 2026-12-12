package workflow

import (
	"encoding/json"
	"time"
)

// Status is where a run stands. It is saved as a string.
type Status string

// The statuses a run moves through.
const (
	StatusPending   Status = "pending"   // started, not yet advanced
	StatusRunning   Status = "running"   // an advance is under way, or one died midway
	StatusWaiting   Status = "waiting"   // suspended by Sleep, WaitFor, Await, a retry or Config.Gate
	StatusCompleted Status = "completed" // the function returned nil
	StatusFailed    Status = "failed"    // the function returned an error
	StatusCancelled Status = "cancelled" // Cancel stopped it
)

// Finished reports whether the run can change no more.
func (s Status) Finished() bool {
	return s == StatusCompleted || s == StatusFailed || s == StatusCancelled
}

// Info describes a run, without its input and step results.
type Info struct {
	ID       string          `json:"id"`
	Workflow string          `json:"workflow"`
	Parent   string          `json:"parent,omitempty"` // the run whose Run.Start started this one
	Status   Status          `json:"status"`
	WakeAt   time.Time       `json:"wake_at,omitzero"`   // when a waiting run is due, if on a time
	Wait     string          `json:"wait,omitempty"`     // the WaitFor name a waiting run waits on
	Awaiting string          `json:"awaiting,omitempty"` // the child run a waiting run waits on
	Held     string          `json:"held,omitempty"`     // why Config.Gate holds a waiting run
	Output   json.RawMessage `json:"output,omitempty"`   // the value SetOutput saved, as JSON
	Error    string          `json:"error,omitempty"`    // why the run failed or was cancelled
	Created  time.Time       `json:"created"`
	Updated  time.Time       `json:"updated"`
}

// record is the saved form of a run: its Info, its input, what each named
// step, sleep and wait has done so far, and its inbox: the values Resume
// sent for a WaitFor the run had not reached, by name. Run.Start saves
// HasChildren before it creates the run's first child, so a run without
// it has none, and skips the cancel cascade when it fails or is cancelled.
type record struct {
	Info
	Input       json.RawMessage            `json:"input,omitempty"`
	Steps       map[string]*entry          `json:"steps,omitempty"`
	Inbox       map[string]json.RawMessage `json:"inbox,omitempty"`
	HasChildren bool                       `json:"has_children,omitempty"`
}

// moveTo sets the run's status and clears what it waited on and why the
// gate held it. Every status change but settle's goes through here, and
// settle works on a record begin moved to running.
func (rec *record) moveTo(s Status) {
	rec.Status, rec.WakeAt, rec.Wait, rec.Awaiting, rec.Held = s, time.Time{}, "", "", ""
}

// The kinds of entry. A name keeps one kind for the life of a run.
const (
	kindStep  = "step"
	kindSleep = "sleep"
	kindWait  = "wait"
)

// entry is the saved state of one named step, sleep or wait.
type entry struct {
	Kind     string          `json:"kind"`
	Done     bool            `json:"done,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`    // a step's result or a resumed value
	Error    string          `json:"error,omitempty"`     // a step that failed for good
	Tries    int             `json:"tries,omitempty"`     // failed tries of a step
	WakeAt   time.Time       `json:"wake_at,omitzero"`    // sleep end, next try, or wait deadline
	TimedOut bool            `json:"timed_out,omitempty"` // a wait that ended without a value
}

// due reports whether Tick should advance the run at now. status holds
// the status of runs by id. A running run is due because the process that
// ran it may have died; Advance skips one that this process is still
// advancing. A waiting run whose parent was cancelled or failed is due, so
// its advance cancels it. A run waiting on a child is due once status
// shows the child ended, or shows no such run, so the replay reports it.
// A run waiting on a value is due once Resume delivers it, which sets its
// wake time.
func (in Info) due(now time.Time, status map[string]Status) bool {
	switch in.Status {
	case StatusPending, StatusRunning:
		return true
	case StatusWaiting:
		if s := status[in.Parent]; s == StatusCancelled || s == StatusFailed {
			return true
		}
		if in.Awaiting != "" {
			s, ok := status[in.Awaiting]
			return !ok || s.Finished()
		}
		return !in.WakeAt.IsZero() && !now.Before(in.WakeAt)
	}
	return false
}

// wakes reports whether saving the run as rec may have made a run due that
// a scan before the save did not find. A finished run wakes when it has a
// parent, which may await it, or when it failed or was cancelled after it
// started a child, which is due to cancel itself when no cascade reached
// it; a waiting run wakes when it awaits a child, which may have ended, or
// its wake time has come. A Tick call that has runs under way scans again
// after an advance only when this holds, so a flat run that finishes costs
// no scan, and Advance wakes the Tick calls under way when it holds.
func (rec *record) wakes(now time.Time) bool {
	switch {
	case rec.Status.Finished():
		return rec.Parent != "" || (rec.HasChildren && rec.Status != StatusCompleted)
	case rec.Status == StatusWaiting:
		return rec.Awaiting != "" || (!rec.WakeAt.IsZero() && !now.Before(rec.WakeAt))
	}
	return false
}
