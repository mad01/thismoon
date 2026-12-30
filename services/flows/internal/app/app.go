// Package app is the core of flows serve, with no HTTP in it: one
// workflow engine per declared workflow, the loops that advance their
// runs, and the operations the API offers on runs.
//
// Each workflow keeps its runs in a store directory of its own,
// <state>/runs/<workflow>/, with an Engine of its own, so its Workers are
// its own and a slow workflow cannot hold up another's tick
// (docs/adr/0062). A run id is
// <workflow>.<key>: the part before the first dot picks the engine. One
// limiter, <state>/limits.json, counts the tries of every workflow; each
// engine's gate asks it before a try of a declared step.
//
// Every save of a run goes through a notifying store that publishes the
// run's Info to a hub. The hub keeps the unfinished runs in memory: Wait
// matches against it and State counts it, so neither reads run files.
//
// With an events URL set, the app follows the events service's feed with
// its own cursor, <state>/cursor.json (package feed): an event starts the
// runs of each workflow whose `on` matches its kind, and wakes the runs
// that a workflow's [[wake]] names by one of its tags (dispatch). A
// workflow with `emit` set ends each run with a step that sends an event
// of that kind (emit), so one workflow's completed run can start another.
//
// A workflow with a schedule gets a run at each firing of it (schedule):
// about once a minute, and at each firing, the scheduler starts the
// newest firing whose run does not exist yet. It keeps no state on disk:
// the run id names the firing, so a restart starts no firing twice.
//
// Each try of a run step appends its stderr, with its start and end, to
// its workflow's log, <state>/logs/<workflow>.log (steplog). Prune leaves
// the logs alone: a full log moves to .log.1 instead.
//
// serve runs outside srt and starts each step of a sandboxed workflow
// through srt-run, under that workflow's own settings, which New writes to
// <state>/sandbox/flows.<workflow>.json (sandbox). A workflow with sandbox
// = "off" runs its steps as they are. New refuses to start rather than
// run a sandboxed step without its sandbox.
//
// Once an hour the app removes the finished runs whose last change is
// older than prune_after (prune). An event or a firing that old starts
// nothing, so neither can start a pruned run again.
package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mad01/moon-kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/feed"
	"github.com/mad01/thismoon/services/flows/internal/flow"
	"github.com/mad01/thismoon/services/flows/internal/limit"
	"github.com/mad01/thismoon/services/flows/internal/schedule"
)

// The files and directories under the state directory.
const (
	runsDir    = "runs"            // runs/<workflow>/<id>.json, one store per workflow
	limitsFile = "limits.json"     // the limiter's try counts
	cursorFile = "cursor.json"     // the feed cursor: {"after":"<event id>"}
	logsDir    = "logs"            // logs/<workflow>.log and .log.1: each try's stderr (steplog)
	sandboxDir = config.SandboxDir // sandbox/flows.<workflow>.json: srt settings, owner-only (sandbox)
)

var (
	// ErrUnknownWorkflow reports a workflow the config does not declare.
	ErrUnknownWorkflow = errors.New("flows: unknown workflow")
	// ErrBadInput reports a request that is not valid, such as a run key
	// that makes no valid run id.
	ErrBadInput = errors.New("flows: bad input")
)

// validID matches a run id as moon-kit/workflow takes one: 1 to 128 of a-z,
// 0-9, '.', '_' and '-', starting with a letter or digit.
var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// App runs the declared workflows. Its methods are safe for concurrent
// use.
type App struct {
	clock      Clock
	limiter    *limit.Limiter
	hub        *hub
	engines    map[string]*engine // by workflow name; fixed after New
	names      []string           // the declared workflow names, sorted
	scheduled  []*engine          // the workflows with a schedule, in name order; fixed after New
	loc        *time.Location     // the zone a daily schedule reads its time of day in
	eventsURL  string             // where the feed is read and emits go; empty for neither
	pruneAfter time.Duration      // older events and firings start nothing, older finished runs go; 0 is no limit
	reader     *feed.Reader       // nil with no events URL or an unreadable cursor

	mu        sync.Mutex
	feed      FeedState
	pruned    PruneState               // the last prune pass
	schedules map[string]ScheduleState // by workflow name, one per workflow with a schedule
}

// engine is one declared workflow and the Engine that runs it.
type engine struct {
	def  config.Workflow
	spec schedule.Spec // the zero Spec for a workflow with no schedule
	eng  *workflow.Engine
	poke chan struct{} // one slot: a poke sent while the loop is busy waits there
}

// wake pokes the engine's tick loop without blocking.
func (e *engine) wake() {
	select {
	case e.poke <- struct{}{}:
	default: // a poke is already waiting; it covers this one
	}
}

// New returns an App for the workflows cfg declares, with its state under
// stateDir. A nil clock is the wall clock. New reads every run once, so
// the hub starts with the runs in flight, and logs each run directory of a
// workflow cfg no longer declares; it starts no engine for one and
// removes nothing.
//
// New takes stateDir as its own: only serve calls it, and only once it
// holds the state directory's lock, since a second App on the same
// directory would run the same steps again.
//
// A daily schedule reads its time of day in the zone of the clock's Now
// as New reads it: the local zone as serve starts, for the wall clock.
//
// With cfg.EventsURL empty the app reads no feed. config.Load always sets
// it; a config built by hand, as in a test, may leave it out, and then
// declares no emit. A cursor file New cannot read is no error: the feed
// stays unread, and the log and State say why, while the rest runs.
//
// Before anything else New readies the sandbox of each workflow that is
// not off (prepareSandboxes), and returns its error when it cannot. A
// workflow built by hand, as in a test, has no settings, so it needs
// SandboxOff to start.
func New(cfg config.Config, stateDir string, clock Clock) (*App, error) {
	if clock == nil {
		clock = systemClock{}
	}
	launches, err := prepareSandboxes(cfg.Workflows, stateDir)
	if err != nil {
		return nil, err
	}
	undeclared, err := UndeclaredRunDirs(stateDir, cfg.Workflows)
	if err != nil {
		return nil, err
	}
	for _, dir := range undeclared {
		log.Printf("flows: %s holds runs of a workflow the config does not declare; "+
			"they stay as they are and nothing runs them", dir)
	}
	lim, err := limit.New(limit.Config{
		Path:      filepath.Join(stateDir, limitsFile),
		Global:    limit.Limit(cfg.Limit),
		Workflows: workflowLimits(cfg.Workflows),
		Now:       clock.Now,
	})
	if err != nil {
		return nil, err
	}
	a := &App{
		clock:      clock,
		limiter:    lim,
		hub:        newHub(),
		engines:    map[string]*engine{},
		loc:        clock.Now().Location(),
		eventsURL:  cfg.EventsURL,
		pruneAfter: cfg.PruneAfter,
		schedules:  map[string]ScheduleState{},
	}
	for _, def := range cfg.Workflows {
		e, err := a.newEngine(def, stateDir, launches[def.Name])
		if err != nil {
			return nil, err
		}
		a.engines[def.Name] = e
		a.names = append(a.names, def.Name)
	}
	slices.Sort(a.names)
	for _, name := range a.names {
		if e := a.engines[name]; !e.spec.IsZero() {
			a.scheduled = append(a.scheduled, e)
			a.schedules[name] = ScheduleState{
				Spec:    e.spec.String(),
				Overlap: string(overlapOf(e.def)),
			}
		}
	}
	a.reader = a.newReader(stateDir)
	return a, nil
}

// newReader returns the reader of the event feed, with its cursor in
// stateDir, or nil when there is no events URL. A cursor file it cannot
// read also gives nil: the error goes to the log and the feed state, since
// guessing where to start would skip events or replay a week of them.
func (a *App) newReader(stateDir string) *feed.Reader {
	if a.eventsURL == "" {
		return nil
	}
	r, err := feed.New(feed.Config{
		URL:        a.eventsURL,
		CursorPath: filepath.Join(stateDir, cursorFile),
		Handle:     a.dispatch,
		Report:     a.setFeed,
		Clock:      a.clock,
		Logf:       log.Printf,
	})
	if err != nil {
		log.Printf("flows: %v; the event feed is not read: fix the file, or remove it "+
			"to start at the feed's head, and restart serve", err)
		a.feed.Error = err.Error()
		return nil
	}
	a.setFeed(r.State())
	return r
}

// workflowLimits returns each workflow's own limit, by name.
func workflowLimits(defs []config.Workflow) map[string]limit.Limit {
	limits := make(map[string]limit.Limit, len(defs))
	for _, def := range defs {
		limits[def.Name] = limit.Limit(def.Limit)
	}
	return limits
}

// newEngine returns the engine of the workflow def, over its store under
// stateDir, with the runs it holds loaded into the hub. Its run steps
// start through launch, unless def is off.
func (a *App) newEngine(def config.Workflow, stateDir string, launch flow.Launch) (*engine, error) {
	spec, err := specOf(def.Schedule)
	if err != nil {
		return nil, fmt.Errorf("flows: workflow %s: %w", def.Name, err)
	}
	files, err := workflow.NewFileStore(filepath.Join(stateDir, runsDir, def.Name))
	if err != nil {
		return nil, err
	}
	eng := workflow.New(notifyStore{Store: files, hub: a.hub}, workflow.Config{
		Now:     a.clock.Now,
		Alarm:   a.clock.Alarm,
		Workers: def.Workers,
		Gate:    gateOn(a.limiter),
	})
	steps := flow.New(def, flow.Config{
		Finish: a.finishOf(def),
		Log:    newStepLog(stateDir, def.Name),
		Launch: launch,
	})
	if err := eng.Register(def.Name, steps); err != nil {
		return nil, err
	}
	runs, err := eng.List()
	if err != nil {
		// List leaves out a run file it cannot read and names it here; Tick
		// names it again, so the rest of the workflow still runs.
		log.Printf("flows: workflow %s: %v", def.Name, err)
	}
	a.hub.load(runs)
	return &engine{def: def, spec: spec, eng: eng, poke: make(chan struct{}, 1)}, nil
}

// gateOn returns the engine gate that asks lim before each try of a
// declared step. A step flows adds after the declared ones has a name
// that starts with "_" (flow.Finish) and is not counted.
func gateOn(lim *limit.Limiter) func(workflow.Try) (time.Time, string) {
	return func(t workflow.Try) (time.Time, string) {
		if strings.HasPrefix(t.Step, "_") {
			return time.Time{}, ""
		}
		return lim.Take(t.Workflow)
	}
}

// UndeclaredRunDirs returns the run directories under stateDir that belong
// to no workflow in workflows, in name order. flows starts no engine for
// such a directory and removes nothing from it.
func UndeclaredRunDirs(stateDir string, workflows []config.Workflow) ([]string, error) {
	root := filepath.Join(stateDir, runsDir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("flows: read run directories: %w", err)
	}
	declared := make(map[string]bool, len(workflows))
	for _, def := range workflows {
		declared[def.Name] = true
	}
	var dirs []string
	for _, ent := range entries {
		if ent.IsDir() && !declared[ent.Name()] {
			dirs = append(dirs, filepath.Join(root, ent.Name()))
		}
	}
	return dirs, nil
}

// Run advances runs until ctx ends, and returns once every loop has ended.
// It first reads the event feed to its head, so the runs that events
// started while serve was down exist before the first tick; when events
// cannot be read, that is logged and Run goes on. Then it runs one tick
// loop per workflow, the feed reader, the scheduler and the prune loop
// side by side. A step under way when ctx ends is stopped (its process
// group is killed) and runs again on the next start.
func (a *App) Run(ctx context.Context) {
	if a.reader != nil {
		a.reader.CatchUp(ctx)
	}
	var wg sync.WaitGroup
	for _, name := range a.names {
		e := a.engines[name]
		loop := tickLoop{name: name, eng: e.eng, poke: e.poke, clock: a.clock, logf: log.Printf}
		wg.Go(func() { loop.run(ctx) })
	}
	if a.reader != nil {
		wg.Go(func() { a.reader.Follow(ctx) })
	}
	wg.Go(func() { a.scheduleLoop(ctx) })
	wg.Go(func() { a.pruneLoop(ctx) })
	wg.Wait()
}

// Poke wakes the tick loop of the workflow name, so it advances the runs
// that are due. It never blocks: pokes sent while the loop is busy fold
// into one. A name that is not declared is ignored.
func (a *App) Poke(name string) {
	if e, ok := a.engines[name]; ok {
		e.wake()
	}
}

// Start starts a run of the workflow name, with key and input, and returns
// its id, <name>.<key>. created is false, and nothing changes, when a run
// with that id exists. Nil input is saved as JSON null.
func (a *App) Start(name, key string, input json.RawMessage) (id string, created bool, err error) {
	if name == "" {
		return "", false, fmt.Errorf("%w: a run needs the name of its workflow", ErrBadInput)
	}
	e, ok := a.engines[name]
	if !ok {
		return "", false, fmt.Errorf("%w %q", ErrUnknownWorkflow, name)
	}
	id = name + "." + key
	if key == "" || !validID.MatchString(id) {
		return "", false, fmt.Errorf("%w: key %q: the run id %q must be 1 to 128 of "+
			"a-z, 0-9, '.', '_' and '-'", ErrBadInput, key, id)
	}
	created, err = e.eng.Start(name, id, input)
	if err != nil {
		return "", false, err
	}
	if created {
		e.wake()
	}
	return id, created, nil
}

// Get returns the run id. A run that does not exist is an error that
// wraps workflow.ErrNotFound.
func (a *App) Get(id string) (workflow.Info, error) {
	e, err := a.engineOf(id)
	if err != nil {
		return workflow.Info{}, err
	}
	in, ok, err := e.eng.Find(id)
	if err != nil {
		return workflow.Info{}, err
	}
	if !ok {
		return workflow.Info{}, fmt.Errorf("%w: run %s", workflow.ErrNotFound, id)
	}
	return in, nil
}

// Send sends value, as JSON, to the wait step name of the run id
// (workflow.Engine.Resume). A name that is no wait step of the run's
// workflow is an ErrBadInput that lists the wait steps: the engine keeps a
// value for any name until the run reads it, and a run never reads one
// for a name it does not wait on. A run that does not exist is an error
// that wraps workflow.ErrNotFound, and one that has finished,
// workflow.ErrFinished.
func (a *App) Send(id, name string, value json.RawMessage) error {
	if name == "" {
		return fmt.Errorf("%w: a value needs the name of the wait it is for", ErrBadInput)
	}
	e, err := a.engineOf(id)
	if err != nil {
		return err
	}
	if !e.def.HasWait(name) {
		return fmt.Errorf("%w: workflow %s has no wait step %q; %s",
			ErrBadInput, e.def.Name, name, waitList(e.def))
	}
	if err := e.eng.Resume(id, name, value); err != nil {
		return err
	}
	e.wake()
	return nil
}

// waitList names the wait steps of def, for an error.
func waitList(def config.Workflow) string {
	names := def.WaitNames()
	if len(names) == 0 {
		return "it has no wait step"
	}
	return "its wait steps: " + strings.Join(names, ", ")
}

// Cancel cancels the run id with reason (workflow.Engine.Cancel); a
// cancelled run is no error. A run that does not exist is an error that
// wraps workflow.ErrNotFound, and one that completed or failed,
// workflow.ErrFinished.
func (a *App) Cancel(id, reason string) error {
	e, err := a.engineOf(id)
	if err != nil {
		return err
	}
	if err := e.eng.Cancel(id, reason); err != nil {
		return err
	}
	e.wake()
	return nil
}

// Filter picks the runs List returns. A zero field picks every run.
type Filter struct {
	Workflow string          // runs of this workflow
	Status   workflow.Status // runs with this status
	Prefix   string          // runs whose id starts with this
	Limit    int             // at most this many, the oldest; 0 is no limit
}

// List returns the runs f picks, oldest first. It reads every run file of
// each workflow f can pick.
func (a *App) List(f Filter) ([]workflow.Info, error) {
	if f.Status != "" && !slices.Contains(statuses, f.Status) {
		return nil, fmt.Errorf("%w: status %q: use one of %s", ErrBadInput, f.Status, statusList())
	}
	if f.Limit < 0 {
		return nil, fmt.Errorf("%w: limit %d is below zero", ErrBadInput, f.Limit)
	}
	if _, ok := a.engines[f.Workflow]; f.Workflow != "" && !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknownWorkflow, f.Workflow)
	}
	runs := []workflow.Info{}
	for _, name := range a.names {
		if (f.Workflow != "" && name != f.Workflow) || !mayOwn(name, f.Prefix) {
			continue
		}
		all, err := a.engines[name].eng.List()
		if err != nil {
			return nil, err
		}
		for _, in := range all {
			if (f.Status == "" || in.Status == f.Status) && strings.HasPrefix(in.ID, f.Prefix) {
				runs = append(runs, in)
			}
		}
	}
	slices.SortFunc(runs, olderFirst)
	if f.Limit > 0 && len(runs) > f.Limit {
		runs = runs[:f.Limit]
	}
	return runs, nil
}

// statuses are the statuses a run can have.
var statuses = []workflow.Status{
	workflow.StatusPending, workflow.StatusRunning, workflow.StatusWaiting,
	workflow.StatusCompleted, workflow.StatusFailed, workflow.StatusCancelled,
}

func statusList() string {
	names := make([]string, len(statuses))
	for i, s := range statuses {
		names[i] = string(s)
	}
	return strings.Join(names, ", ")
}

// olderFirst orders runs as workflow.Engine.List does: by creation time,
// then by id.
func olderFirst(a, b workflow.Info) int {
	return cmp.Or(a.Created.Compare(b.Created), strings.Compare(a.ID, b.ID))
}

// mayOwn reports whether a run of the workflow name can have an id that
// starts with prefix. Every workflow can for the empty prefix.
func mayOwn(name, prefix string) bool {
	return strings.HasPrefix(name+".", prefix) || strings.HasPrefix(prefix, name+".")
}

// engineOf returns the engine of the run id: the workflow named before the
// first dot.
func (a *App) engineOf(id string) (*engine, error) {
	if !validID.MatchString(id) {
		return nil, fmt.Errorf("%w: run id %q: use <workflow>.<key>, 1 to 128 of "+
			"a-z, 0-9, '.', '_' and '-'", ErrBadInput, id)
	}
	name, _, _ := strings.Cut(id, ".")
	e, ok := a.engines[name]
	if !ok {
		return nil, fmt.Errorf("%w %q (run %s)", ErrUnknownWorkflow, name, id)
	}
	return e, nil
}
