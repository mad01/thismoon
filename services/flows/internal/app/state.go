package app

import (
	"maps"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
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
// limit holds counts in Held, not in Waiting. StartsOn, WakesOn, Emits and
// Consumers are its place in the pipeline the config declares
// (config.Graph); State sets each list to [] when it is empty.
type WorkflowState struct {
	Name      string         `json:"name"`
	Workers   int            `json:"workers"`
	Pending   int            `json:"pending"`
	Running   int            `json:"running"`
	Waiting   int            `json:"waiting"`
	Held      int            `json:"held"`
	Limit     *limit.Usage   `json:"limit"`     // null when the workflow has no limit of its own
	Schedule  *ScheduleState `json:"schedule"`  // null when the workflow has no schedule
	StartsOn  StartsOn       `json:"starts_on"` // what starts its runs, besides flows start
	WakesOn   []string       `json:"wakes_on"`  // the kinds its wakes name
	Emits     Emits          `json:"emits"`
	Consumers []Consumer     `json:"consumers"` // the workflows its emitted kinds start or wake
	Sandbox   SandboxState   `json:"sandbox"`   // the sandbox its steps run in
}

// The modes of a workflow's sandbox, in SandboxState.Mode.
const (
	// SandboxDefault: its steps run in a sandbox with the default reach
	// only: they read ~/code/bin and the config dir, write the temp dirs and
	// reach loopback.
	SandboxDefault = "default"
	// SandboxGranted: its steps run in a sandbox with the default reach and
	// what its grant adds.
	SandboxGranted = "granted"
	// SandboxOff: sandbox = "off"; its steps run with all the access of the
	// user serve runs as.
	SandboxOff = "off"
)

// SandboxState is the sandbox the steps of one workflow run in: its mode,
// the label its settings and denials carry, and what its grant adds to the
// default reach. Each list is [] when empty, and all are [] when off.
type SandboxState struct {
	Mode   string   `json:"mode"`   // SandboxDefault, SandboxGranted or SandboxOff
	Label  string   `json:"label"`  // flows.<workflow>; empty when off
	Hosts  []string `json:"hosts"`  // the hosts its grant adds, as written
	Reads  []string `json:"reads"`  // the absolute paths its grant adds for reading
	Writes []string `json:"writes"` // the absolute paths its grant adds for writing; each is read too
}

// sandboxOf returns the sandbox the steps of def run in.
func sandboxOf(def config.Workflow) SandboxState {
	if def.SandboxOff {
		return SandboxState{
			Mode:   SandboxOff,
			Hosts:  []string{},
			Reads:  []string{},
			Writes: []string{},
		}
	}
	g := def.Grant
	s := SandboxState{
		Mode:   SandboxDefault,
		Label:  def.SandboxLabel(),
		Hosts:  orEmpty(g.Hosts),
		Reads:  orEmpty(g.Reads),
		Writes: orEmpty(g.Writes),
	}
	if len(g.Hosts)+len(g.Reads)+len(g.Writes) > 0 {
		s.Mode = SandboxGranted
	}
	return s
}

// StartsOn is what starts runs of a workflow besides `flows start`.
type StartsOn struct {
	Kinds    []string `json:"kinds"`    // its on entries: exact kinds, and prefixes ending ".*"
	Schedule string   `json:"schedule"` // its schedule, such as "daily 07:30"; empty for none
}

// Emits names the kinds the runs of a workflow emit, each empty for none.
type Emits struct {
	Completed string `json:"completed"` // emit: sent when a run completes
	Failed    string `json:"failed"`    // emit_failed: sent when a step fails for good
}

// Consumer is a workflow that a kind another workflow emits starts or
// wakes. A producer outside flows is never one: the config does not
// declare it.
type Consumer struct {
	Kind     string `json:"kind"`     // the emitted kind
	Workflow string `json:"workflow"` // the workflow it reaches
	Via      string `json:"via"`      // "on": it starts a run; "wake": it wakes a run
}

// Why the newest firing of a schedule has no run, in
// ScheduleState.Skipped.
const (
	// SkipWaiting: overlap is "wait" and an earlier scheduled run of the
	// workflow is unfinished. The firing starts once that run ends, unless
	// a newer firing comes first and takes its place.
	SkipWaiting = "waiting"
	// SkipTooOld: the firing is older than prune_after, so its run may
	// have been pruned; it never starts.
	SkipTooOld = "too_old"
)

// ScheduleState is how the schedule of one workflow stands, as the
// scheduler's last look found it. Spec and Overlap are set from the start,
// the rest by the first look.
type ScheduleState struct {
	Spec    string    `json:"spec"`          // "every 15m" or "daily 07:30"
	Overlap string    `json:"overlap"`       // "wait" or "start"
	Next    time.Time `json:"next,omitzero"` // the first firing after the last look
	Last    time.Time `json:"last,omitzero"` // the newest firing at or before the last look
	Run     string    `json:"run"`           // the run id of Last: <workflow>.at-<its UTC instant>
	// Skipped says why Last has no run: SkipWaiting or SkipTooOld. It is
	// empty when the run exists, which includes the run the look started,
	// and when the look could not tell (Error).
	Skipped   string `json:"skipped"`
	BlockedBy string `json:"blocked_by"` // the unfinished run Last waits for, with SkipWaiting
	// Dropped counts the firings that waited and never started since serve
	// started: a firing that waits is dropped when a newer firing becomes
	// the newest before the run it waits for ends. It is information only.
	Dropped int `json:"dropped"`
	// DroppedSinceStart counts the firings dropped since a firing last
	// started: a look that starts Last's run, or finds it, sets it to 0. So
	// it is above 0 only while the run a firing waits for has made a firing
	// drop, the one sign of a stuck run that doctor and the page fail on.
	DroppedSinceStart int    `json:"dropped_since_start"`
	Error             string `json:"error"` // why the last look could not read or start Last's run, if it could not
}

// setFeed records how the feed reader stands, for State. The skip counts
// are the dispatcher's and stay as they are.
func (a *App) setFeed(s feed.State) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.feed.After, a.feed.ReadAt, a.feed.Error = s.After, s.ReadAt, s.Error
	a.feed.Gap, a.feed.GapAt = s.Gap, s.GapAt
}

// setSchedule records how the schedule of the workflow name stands, for
// State.
func (a *App) setSchedule(name string, s ScheduleState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.schedules[name] = s
}

// scheduleOf returns how the schedule of the workflow name stands.
func (a *App) scheduleOf(name string) ScheduleState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.schedules[name]
}

// State returns how the service stands now. It reads no run file: the
// counts come from the hub, one pass over the runs in flight.
func (a *App) State() State {
	a.mu.Lock()
	feed, pruned, schedules := a.feed, a.pruned, maps.Clone(a.schedules)
	a.mu.Unlock()
	snap := a.limiter.Snapshot()
	st := State{
		Feed: feed, Prune: pruned, Global: snap.Global,
		Workflows: make([]WorkflowState, len(a.names)),
	}
	graph := a.graph()
	row := make(map[string]*WorkflowState, len(a.names))
	for i, name := range a.names {
		def := a.engines[name].def
		st.Workflows[i] = pipelineRow(graph[name])
		st.Workflows[i].Workers = def.Workers
		st.Workflows[i].Sandbox = sandboxOf(def)
		if u, ok := snap.Workflows[name]; ok {
			st.Workflows[i].Limit = &u
		}
		if s, ok := schedules[name]; ok {
			st.Workflows[i].Schedule = &s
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

// graph returns the pipeline of the declared workflows, by name. It is
// built on each call: config.Graph is pure, and the config is small and
// fixed after New.
func (a *App) graph() map[string]config.GraphNode {
	defs := make([]config.Workflow, 0, len(a.names))
	for _, name := range a.names {
		defs = append(defs, a.engines[name].def)
	}
	byName := make(map[string]config.GraphNode, len(defs))
	for _, n := range config.Graph(config.Config{Workflows: defs}) {
		byName[n.Name] = n
	}
	return byName
}

// pipelineRow returns the row of the workflow n names with its pipeline
// fields set from n and the counts zero. Each list is [] when empty, so a
// reader of the JSON never meets null there.
func pipelineRow(n config.GraphNode) WorkflowState {
	w := WorkflowState{
		Name:      n.Name,
		StartsOn:  StartsOn{Kinds: orEmpty(n.On), Schedule: n.Schedule},
		WakesOn:   orEmpty(n.Wakes),
		Emits:     Emits{Completed: n.Emit, Failed: n.EmitFailed},
		Consumers: make([]Consumer, 0, len(n.Consumers)),
	}
	for _, c := range n.Consumers {
		w.Consumers = append(w.Consumers,
			Consumer{Kind: c.Kind, Workflow: c.Workflow, Via: string(c.Via)})
	}
	return w
}

// orEmpty returns ss, or an empty slice when ss is nil.
func orEmpty(ss []string) []string {
	if ss == nil {
		return []string{}
	}
	return ss
}
