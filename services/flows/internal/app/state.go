package app

import (
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/feed"
	"github.com/mad01/thismoon/services/flows/internal/limit"
)

// State is how the service stands, for GET /api/state.
type State struct {
	Feed      FeedState       `json:"feed"`
	Prune     PruneState      `json:"prune"`
	Global    *limit.Usage    `json:"global"` // null when there is no global limit
	Workflows []WorkflowState `json:"workflows"`
}

// FeedState is how the reader of the event feed stands. The zero value is
// a feed not read yet.
type FeedState struct {
	After   string    `json:"after"`            // the saved cursor: the feed was handled up to this id
	ReadAt  time.Time `json:"read_at,omitzero"` // when a page was last read and handled in full
	Gap     bool      `json:"gap"`              // the feed reported lost events since serve started
	GapAt   time.Time `json:"gap_at,omitzero"`  // when the last gap began
	Error   string    `json:"error"`            // why the last read, handle or save failed, if it did
	Skipped Skipped   `json:"skipped"`          // starts and wakes left out since serve started
}

// Skipped counts the starts and wakes that events asked for and flows
// left out, by why. A page counts once it is handled in full, so a page
// that is handed again counts once.
type Skipped struct {
	BadID    int `json:"bad_id"`    // the run id would be over 128 chars or hold a char a run id cannot
	TooOld   int `json:"too_old"`   // the event is older than prune_after, so its run may be gone
	NoTag    int `json:"no_tag"`    // the event lacks the tag a wake names its run by
	NotFound int `json:"not_found"` // the run a wake names does not exist
	Finished int `json:"finished"`  // the run a wake names has finished
	// Exists counts the starts of a run that exists already: two sources
	// that send the same kind and key, a run started by hand under an
	// event's key, or the events of a page read again after a crash.
	Exists int `json:"exists"`
}

// add adds the counts of o to s.
func (s *Skipped) add(o Skipped) {
	s.BadID += o.BadID
	s.TooOld += o.TooOld
	s.NoTag += o.NoTag
	s.NotFound += o.NotFound
	s.Finished += o.Finished
	s.Exists += o.Exists
}

// WorkflowState counts the unfinished runs of one workflow. A run that a
// limit holds counts in Held, not in Waiting.
type WorkflowState struct {
	Name    string       `json:"name"`
	Workers int          `json:"workers"`
	Pending int          `json:"pending"`
	Running int          `json:"running"`
	Waiting int          `json:"waiting"`
	Held    int          `json:"held"`
	Limit   *limit.Usage `json:"limit"` // null when the workflow has no limit of its own
}

// setFeed records how the feed reader stands, for State. The skip counts
// are the dispatcher's and stay as they are.
func (a *App) setFeed(s feed.State) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.feed.After, a.feed.ReadAt, a.feed.Error = s.After, s.ReadAt, s.Error
	a.feed.Gap, a.feed.GapAt = s.Gap, s.GapAt
}

// State returns how the service stands now. It reads no run file: the
// counts come from the hub, one pass over the runs in flight.
func (a *App) State() State {
	a.mu.Lock()
	feed, pruned := a.feed, a.pruned
	a.mu.Unlock()
	snap := a.limiter.Snapshot()
	st := State{
		Feed: feed, Prune: pruned, Global: snap.Global,
		Workflows: make([]WorkflowState, len(a.names)),
	}
	row := make(map[string]*WorkflowState, len(a.names))
	for i, name := range a.names {
		st.Workflows[i] = WorkflowState{Name: name, Workers: a.engines[name].def.Workers}
		if u, ok := snap.Workflows[name]; ok {
			st.Workflows[i].Limit = &u
		}
		row[name] = &st.Workflows[i]
	}
	a.hub.scan(func(in workflow.Info) {
		r := row[in.Workflow]
		if r == nil {
			return
		}
		switch {
		case in.Status == workflow.StatusPending:
			r.Pending++
		case in.Status == workflow.StatusRunning:
			r.Running++
		case in.Status == workflow.StatusWaiting && in.Held != "":
			r.Held++
		case in.Status == workflow.StatusWaiting:
			r.Waiting++
		}
	})
	return st
}
