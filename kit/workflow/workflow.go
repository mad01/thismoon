// Package workflow runs durable workflows: plain Go functions whose
// finished steps survive a restart (docs/adr/0060).
//
// A workflow is a Func. Each advance runs it again from the top. A step
// that finished in an earlier advance returns its saved result by name,
// so its work runs once. Sleep, WaitFor, Await and a step waiting for its
// next try end the advance with ErrSuspended, and so does a try that
// Config.Gate holds. Nothing sits idle: Tick advances the run again when
// it is due.
//
// A run starts child runs with Run.Start and waits for them with Await.
// The caller picks each child's id, so a replay starts nothing twice. A
// run that awaits a child is due as soon as the child ends. A failed child
// does not fail its parent. A run that is cancelled, or that fails,
// cancels its unfinished children and theirs; a completed run leaves its
// children be. A child whose parent was cancelled or failed cancels itself
// on its next advance, and a waiting one is due for that advance, so a
// cascade a crash cut short still ends within one Tick.
//
// Each advance of a parent reads every child its Start and Await calls
// name, so a parent costs more the more children it has and the more often
// it replays. A parent whose children end over many ticks replays about
// once per child; one whose children end together replays a few times.
// Keep a parent to a modest number of children, fewer when they end
// spread out, and use flat runs or several parents for more.
//
// Resume sends a value to one run, by the run's id and a name, and WaitFor
// with that name returns it. A value that comes before the run waits on
// the name waits in the run's own record until WaitFor takes it. When
// Resume returns an error, send the value again: a repeat is safe, since
// the last value for a name wins. Steps, sleeps and waits share one set
// of names per run, and each name is used once, so a loop that waits for
// an approval each round needs a new name each round.
//
// The caller picks every run id: 1 to 128 lower-case letters, digits,
// '.', '_' or '-', starting with a letter or digit. Every method that
// takes an id returns an error for any other id before it reads the store.
//
// Steps must be safe to repeat. A process that dies mid-step leaves the
// run running, and the next Tick runs that step again. A store fault, the
// store failing to read or save a run, leaves the run running too, and the
// error is returned: a store fault never fails a run. Code between steps
// runs on every advance, so it must have no side effects, and the names
// and order of steps must be the same on every advance. Step results, the
// start input, outputs and resumed values are saved as JSON and must
// survive the round trip.
//
// A store has one writer: one Engine per store directory, in one process,
// with no file locks (docs/adr/0037). The Engine locks a run while it
// loads, changes and saves it, never while its Func runs, so Tick advances
// due runs in parallel, up to Config.Workers at a time, and starts a due
// run as soon as a worker is free. A finished run stays in the store until
// Remove deletes it; the Engine never removes a run on its own. Tick and
// the cancel cascade read a finished run once per Engine, or once more
// when a Start or a Remove lands during that read, and skip it from then
// on; List, and each call that names the run, such as Find or Await, read
// it again. Workloads that share a process are best kept to one Engine and
// store directory each, since Config.Workers and each scan of the store
// cover all the runs of one Engine.
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Func is a workflow. It returns ErrSuspended from Step, Do, Sleep,
// WaitFor or Await, wrapped or not; nil completes the run and any other
// error fails it.
type Func func(r *Run) error

// Store saves runs as documents keyed by run id. Load returns an error
// that wraps ErrNotFound for an id it does not hold, and Delete returns
// nil for one. The Engine calls a Store from many goroutines: it saves or
// deletes one id from one goroutine at a time, but loads and lists while
// others, or that one, are being saved or deleted, so a save must replace
// a document whole.
type Store interface {
	Load(id string) ([]byte, error)
	Save(id string, data []byte) error
	Delete(id string) error
	List() ([]string, error)
}

var (
	// ErrNotFound reports a run the store does not hold.
	ErrNotFound = errors.New("workflow: not found")
	// ErrFinished reports a run that has finished: Resume refuses it, and
	// so does Cancel when the run completed or failed.
	ErrFinished = errors.New("workflow: run finished")
	// ErrInUse reports a run that Remove refuses: it has not finished,
	// Cancel ended it while its advance still runs in this process, its
	// parent has not finished, or it is the parent of a run the store
	// holds. Try again once those runs have finished or been removed.
	ErrInUse = errors.New("workflow: run in use")
)

// errCancelled stops an advance that Cancel reached midway.
var errCancelled = errors.New("workflow: run cancelled")

// Config tunes an Engine. The zero value is ready to use.
type Config struct {
	Now     func() time.Time // the clock; nil means time.Now
	Workers int              // most advances one Tick call has under way; below 1 means 1

	// Alarm returns a channel that is closed once the clock Now reads
	// reaches at, at once when it is there already, and a func that drops
	// the alarm. While a Tick call has advances under way, a worker free
	// and a run waiting on a time, it sets an alarm for the earliest such
	// time, so that run starts when its time comes. Nil with Now nil means
	// a real timer. Nil with Now set means no alarm, since a real timer
	// would not ring by an injected clock: such a run then starts when the
	// next advance ends or a call wakes the Tick. A clock that a test moves
	// by hand passes its own Alarm.
	Alarm func(at time.Time) (fired <-chan struct{}, stop func())

	// Gate, when set, is asked before each try of a step: each time Step
	// or Do is about to call the step's function, and never for a finished
	// step or one waiting for its retry time. A zero until lets the try
	// run. Any other until holds the run: it is saved waiting, due at
	// until, with reason as its Info.Held, and the gate is asked again on
	// the advance after that. A hold uses up no try and changes neither the
	// retry count nor the backoff. A gate that panics holds the run for a
	// minute, with the panic as its reason, so a bug in the gate fails no
	// run.
	//
	// An until that has come by the time the advance ends makes the run
	// due at once, so Tick asks again within the same call, once: a run
	// held twice so in one Tick call waits for the next call, and Tick
	// returns a time at most a second away. So a gate whose clock runs
	// behind Now cannot make Tick spin, and still no try runs until the
	// gate returns a zero until. An until still ahead counts toward neither
	// hold: the run waits for that time as for a sleep, and Tick asks again
	// when it comes, by Alarm while advances are under way, as often in one
	// call as the gate names a later time.
	//
	// A step nested in another step's function is a try of its own. A
	// suspension inside the outer function uses up no try of the outer
	// step: the next advance calls that function again, and asks the gate
	// about the outer step again, with the same Attempt, since the function
	// is about to run. A limiter that must count only paid work puts the
	// paid call in a leaf step.
	//
	// Gate is called from the goroutine that runs the advance, with no
	// Engine lock held, so several calls can be under way at once: it must
	// be safe for concurrent use and fast. It may read the Engine, such as
	// with Find or List, but must not call back into the run it is asked
	// about.
	Gate func(Try) (until time.Time, reason string)
}

// Try is the try of a step that Config.Gate is asked about.
type Try struct {
	Run      string // the run's id
	Workflow string // the workflow the run is of
	Step     string // the step's name
	Attempt  int    // the number of the try about to run, 1 for the first
}

// Engine starts, advances and cancels the runs in one Store. Its methods
// are safe for concurrent use.
type Engine struct {
	store   Store
	now     func() time.Time
	alarm   func(time.Time) (<-chan struct{}, func()) // Config.Alarm or a real timer; nil sets none
	workers int
	gate    func(Try) (time.Time, string) // Config.Gate; nil asks nothing

	mu       sync.Mutex // guards the fields below; held for map access only
	flows    map[string]Func
	locks    map[string]*runLock    // by run id; dropped once the store holds no run
	finished map[string]finishedRun // runs saved or read as finished, which never change
	epoch    uint64                 // bumped each time a note in finished is dropped
	wake     chan struct{}          // closed, then dropped, when a run may have become due
}

// finishedRun is what Tick and the cancel cascade need of a finished run,
// so they need not read it again.
type finishedRun struct {
	status Status
	parent string
}

// runLock serializes the load, change and save of one run in this
// process. A call holds at most one runLock at a time, and may take
// Engine.mu while it holds one, never the other way round. The Engine
// keeps each lock it makes until a call finds the store holds no run under
// its id; forget then marks the lock removed and drops it from the map
// while it holds it, so a call that waited on it takes a new one, and no
// two calls hold a lock of one id at once.
type runLock struct {
	mu      sync.Mutex
	adv     *advance // the advance of the run under way here; guarded by mu
	removed bool     // forget dropped this lock from the map; guarded by mu
}

// advance is an advance under way in this process.
type advance struct {
	cancel    context.CancelFunc
	cancelled bool
	reason    string
	inbox     map[string]json.RawMessage // values Resume saved during the advance
}

// New returns an Engine over store.
func New(store Store, cfg Config) *Engine {
	now, alarm := cfg.Now, cfg.Alarm
	if now == nil {
		now = time.Now
		if alarm == nil {
			alarm = timerAlarm
		}
	}
	return &Engine{
		store:    store,
		now:      now,
		alarm:    alarm,
		workers:  max(cfg.Workers, 1),
		gate:     cfg.Gate,
		flows:    map[string]Func{},
		locks:    map[string]*runLock{},
		finished: map[string]finishedRun{},
	}
}

// timerAlarm is the Alarm of the real clock.
func timerAlarm(at time.Time) (<-chan struct{}, func()) {
	fired := make(chan struct{})
	timer := time.AfterFunc(time.Until(at), func() { close(fired) })
	return fired, func() { timer.Stop() }
}

// Register adds the workflow fn under name. A name is registered once.
func (e *Engine) Register(name string, fn Func) error {
	if name == "" || fn == nil {
		return errors.New("workflow: register needs a name and a func")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.flows[name]; ok {
		return fmt.Errorf("workflow: %q is already registered", name)
	}
	e.flows[name] = fn
	return nil
}

func (e *Engine) flow(name string) (Func, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	fn, ok := e.flows[name]
	return fn, ok
}

// lockRun locks the run id in this process and returns its lock. When
// forget dropped the lock while this call waited on it, the call lets it
// go and takes the run's new lock.
func (e *Engine) lockRun(id string) *runLock {
	for {
		e.mu.Lock()
		l := e.locks[id]
		if l == nil {
			l = &runLock{}
			e.locks[id] = l
		}
		e.mu.Unlock()
		l.mu.Lock()
		if !l.removed {
			return l
		}
		l.mu.Unlock()
	}
}

// forget drops the Engine's lock and finished note of the run id, which
// the store does not hold, unless an advance under way here still uses
// the lock. The caller holds l, the lock, and lets it go without another
// store call; forget marks it removed, so a call that waits on it takes a
// new one.
func (e *Engine) forget(id string, l *runLock) {
	if l.adv != nil {
		return
	}
	l.removed = true
	e.mu.Lock()
	defer e.mu.Unlock()
	e.unnote(id)
	delete(e.locks, id)
}

// forgetMissing forgets the run id when err says the store does not hold
// it, so a call on an id with no run leaves no lock behind. The caller
// holds l, the lock.
func (e *Engine) forgetMissing(id string, l *runLock, err error) {
	if errors.Is(err, ErrNotFound) {
		e.forget(id, l)
	}
}

// Start saves a pending run of the workflow name under id, with input
// saved as JSON. It reports false, and changes nothing, when a run with
// id exists. The run takes its first steps on the next Advance or Tick.
// Start makes a run with no parent; Run.Start makes a child of the run
// that calls it.
func (e *Engine) Start(name, id string, input any) (bool, error) {
	raw, err := e.prepare(name, id, input)
	if err != nil {
		return false, err
	}
	_, created, err := e.create(name, id, raw, "")
	return created, err
}

// prepare checks id and that the workflow name is registered, and returns
// input as JSON.
func (e *Engine) prepare(name, id string, input any) (json.RawMessage, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	if _, ok := e.flow(name); !ok {
		return nil, fmt.Errorf("workflow: unknown workflow %q", name)
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("workflow: encode input: %w", err)
	}
	return raw, nil
}

// create saves a pending run of the workflow name under id, with input
// raw and parent, and returns its Info with true. When a run with id
// exists, it returns that run's Info with false and changes nothing.
func (e *Engine) create(name, id string, raw json.RawMessage, parent string) (Info, bool, error) {
	l := e.lockRun(id)
	defer l.mu.Unlock()
	in, err := e.loadInfo(id)
	if !errors.Is(err, ErrNotFound) {
		return in, false, err
	}
	// The id may have held a finished run whose file was removed while
	// this Engine ran; Tick must not skip the new run.
	e.mu.Lock()
	e.unnote(id)
	e.mu.Unlock()
	in = Info{ID: id, Workflow: name, Parent: parent, Status: StatusPending, Created: e.now()}
	if err := e.save(&record{Info: in, Input: raw}); err != nil {
		return in, true, err
	}
	e.wakeTicks()
	return in, true, nil
}

// Advance runs the run with id from the top until it finishes or
// suspends, and returns its status. A finished run, a waiting run that is
// not due, and a run another call is advancing are left as they are. A
// run whose parent was cancelled or failed is cancelled, and runs no
// step. A failed run is a result, not an error: its Info carries the
// reason, and a panic in the Func fails the run too. An error means the
// engine could not do its part: id is not valid, ctx ended mid-advance, or
// a store fault. Then Advance returns the status the store holds, and a
// run left running is due on the next Tick, which runs the interrupted
// step again. When the advance may have made a run due, such as the
// parent of a child it finished, a Tick call under way scans again.
func (e *Engine) Advance(ctx context.Context, id string) (Status, error) {
	out := e.advance(ctx, id)
	if out.wakes {
		e.wakeTicks()
	}
	return out.status, out.err
}

// advance is Advance, and also reports whether Config.Gate held the run
// until a time that had come when the advance ended, whether a run may
// have become due, and when the run, left waiting, is due on a time.
func (e *Engine) advance(ctx context.Context, id string) outcome {
	if err := checkID(id); err != nil {
		return outcome{err: err}
	}
	r, out := e.begin(ctx, id)
	if r == nil {
		return out
	}
	status, err := e.finish(r, r.call())
	now := e.now()
	out = outcome{status: status, err: err, wakes: r.rec.wakes(now)}
	if status == StatusWaiting {
		out.wakeAt = r.rec.WakeAt
		out.heldDue = r.held != "" && !out.wakeAt.After(now)
	}
	return out
}

// begin marks the run as running in this process and returns its Run.
// When there is nothing to advance it returns nil, and the outcome holds
// the status the store holds.
func (e *Engine) begin(ctx context.Context, id string) (*Run, outcome) {
	l := e.lockRun(id)
	defer l.mu.Unlock()
	rec, err := e.load(id)
	if err != nil {
		e.forgetMissing(id, l, err)
		return nil, outcome{err: err}
	}
	was := rec.Status
	if was.Finished() || l.adv != nil {
		return nil, outcome{status: was}
	}
	cancelled, err := e.cancelOrphan(rec)
	if err != nil {
		return nil, outcome{status: was, err: err}
	}
	if cancelled {
		return nil, outcome{status: StatusCancelled, wakes: rec.wakes(e.now())}
	}
	if was == StatusWaiting && !e.isDue(rec) {
		// Another call left it waiting after the scan that found it due.
		return nil, outcome{status: was, wakeAt: rec.WakeAt}
	}
	fn, ok := e.flow(rec.Workflow)
	if !ok {
		return nil, outcome{
			status: was,
			err:    fmt.Errorf("workflow: unknown workflow %q", rec.Workflow),
		}
	}
	rec.moveTo(StatusRunning)
	if err := e.save(rec); err != nil {
		return nil, outcome{status: was, err: err}
	}
	runCtx, cancel := context.WithCancel(ctx)
	l.adv = &advance{cancel: cancel, inbox: map[string]json.RawMessage{}}
	return &Run{ctx: runCtx, engine: e, rec: rec, fn: fn, lock: l}, outcome{status: StatusRunning}
}

// cancelOrphan saves the run rec as cancelled, and reports true, when its
// parent was cancelled or failed: a cascade cut short by a crash or a
// failed save leaves such a run behind, and so does a child started while
// its parent was being cancelled. A parent the store no longer holds ends
// nothing. The caller holds the run's lock.
func (e *Engine) cancelOrphan(rec *record) (bool, error) {
	if rec.Parent == "" {
		return false, nil
	}
	parent, err := e.loadInfo(rec.Parent)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch parent.Status {
	case StatusCancelled:
		rec.Error = parent.Error
	case StatusFailed:
		rec.Error = failedParent(parent.ID, parent.Error)
	default:
		return false, nil
	}
	rec.moveTo(StatusCancelled)
	if err := e.save(rec); err != nil {
		return false, err
	}
	return true, nil
}

// failedParent is the reason the children of the failed run id are
// cancelled with.
func failedParent(id, cause string) string {
	return fmt.Sprintf("workflow: cancelled because run %s failed: %s", id, cause)
}

// isDue reports whether the waiting run rec is due now. A child it awaits
// that the store cannot read counts as missing, so the replay reports it.
func (e *Engine) isDue(rec *record) bool {
	status := map[string]Status{}
	if rec.Awaiting != "" {
		if child, err := e.loadInfo(rec.Awaiting); err == nil {
			status[rec.Awaiting] = child.Status
		}
	}
	return rec.due(e.now(), status)
}

// finish saves the outcome of an advance whose Func returned err. A run
// that failed then cancels its unfinished children, after its lock is
// released, when it has started any.
func (e *Engine) finish(r *Run, err error) (Status, error) {
	status, err := e.settle(r, err)
	if status != StatusFailed || err != nil || !r.rec.HasChildren {
		return status, err
	}
	return status, e.cancelChildren(r.rec.ID, failedParent(r.rec.ID, r.rec.Error))
}

// settle saves the outcome of an advance whose Func returned err, with the
// values Resume sent during the advance, under the run's lock. It returns
// the run's status and Advance's error; when the save fails, the status is
// the one the store still holds.
func (e *Engine) settle(r *Run, err error) (Status, error) {
	interrupted := err != nil && r.ctx.Err() != nil
	l, rec := r.lock, r.rec
	l.mu.Lock()
	defer l.mu.Unlock()
	r.mergeInbox()
	a := l.adv
	l.adv = nil
	a.cancel()
	var failure error
	switch {
	case a.cancelled:
		rec.Status, rec.Error = StatusCancelled, a.reason
	case r.fault != nil:
		failure = r.fault // the store failed, not the run: left running
	case r.panicked:
		rec.Status, rec.Error = StatusFailed, err.Error()
	case r.suspended && errors.Is(err, ErrSuspended):
		rec.Status, rec.WakeAt, rec.Wait, rec.Awaiting = StatusWaiting, r.wake, r.wait, r.awaiting
		rec.Held = r.held      // empty unless Config.Gate held the run
		rec.takeInbox(e.now()) // a value Resume sent after WaitFor looked
	case r.suspended:
		rec.Status = StatusFailed
		rec.Error = fmt.Sprintf("workflow: run suspended, but its function returned %v", err)
	case err == nil:
		rec.Status = StatusCompleted
	case interrupted:
		failure = err // left running, so the next Tick picks it up
	default:
		rec.Status, rec.Error = StatusFailed, err.Error()
	}
	if serr := e.save(rec); serr != nil {
		onDisk := StatusRunning
		if a.cancelled {
			onDisk = StatusCancelled // Cancel saved it so
		}
		return onDisk, errors.Join(failure, serr)
	}
	return rec.Status, failure
}

// Tick advances every run that is due, up to Config.Workers at a time,
// and goes on until no run is due: a child that ends makes the parent
// awaiting it due within the same call. Tick keeps its workers busy: when
// an advance ends, a free worker takes the next due run at once, so a slow
// run holds one worker, not the call. Tick starts the due runs of one scan
// of the store, in order, before it scans again. It scans sooner only
// while a worker is free and a run may have become due since the last
// scan: a Start, a Resume that ends a wait, a Cancel or an Advance in this
// Engine, an advance of its own that ended a child or left a run due, or
// a wake time that has come. It knows the next wake time from its last
// scan and from each advance that left a run waiting, and while a worker
// is free it sets Config.Alarm for that time, so a run due on a time
// starts then even while every advance under way is slow; each alarm that
// rings costs at most one scan. With no advance under way, it scans to see
// whether it is done, and scans once more when a run may have become due
// during that scan.
//
// A run whose advance leaves it pending or running, because of an error
// or an advance under way elsewhere, is not tried again in the call, so
// Tick cannot spin on it. Nor is a run that Config.Gate held twice in the
// call until a time that had come when the advance ended: such a hold
// makes the run due at once, and the gate is asked again once. A hold
// until a later time leaves the run waiting on that time, as a sleep does,
// however often it happens in one call. Once ctx ends, Tick starts no run;
// it returns when the advances under way, which see ctx end, have ended,
// and the due runs it did not start stay due.
//
// Tick returns the time the next run waiting on a time falls due. Zero
// means no run waits on a time: the runs left wait on a value or a child,
// are under way in another call, or have finished, so only a Start, a
// Resume, a Cancel or an Advance makes a run due. While a run the gate
// held twice so is due, the time is a second after now at the latest, so
// the caller comes back soon. The error names each run Tick could not
// advance, with the reason, and each run file it could not read; one run's
// error does not stop the others. A run named there is due again, so a
// caller that gets an error calls Tick again later, even on a zero time. A
// run that Remove deletes while Tick runs is skipped, with no error.
func (e *Engine) Tick(ctx context.Context) (time.Time, error) {
	t := newTickState(e.workers)
	for {
		if t.mustScan(ctx, e.workers, e.now()) {
			e.rescan(t)
			if len(t.inFlight) == 0 {
				// A wake since the scan began may name a run the scan missed,
				// such as a Start saved after the store was listed: scan again.
				// Each wake costs one more scan, so this cannot loop on its own.
				if len(t.due) == 0 && !t.wokenSinceScan() {
					return t.wake(), errors.Join(append(t.errs, t.scanErr)...)
				}
				if err := ctx.Err(); err != nil {
					return t.wake(), errors.Join(append(t.errs, t.scanErr, err)...)
				}
			}
		}
		e.fill(ctx, t)
		if len(t.inFlight) > 0 {
			e.wait(ctx, t)
		}
	}
}

// heldRetry is how soon Tick asks its caller to come back while a run that
// Config.Gate held twice in the call, until a time that had come, is due. A gate whose clock runs a little behind holds such a run for about
// that long, and a broken gate costs one advance a second.
const heldRetry = time.Second

// tickState is what one Tick call keeps while it runs.
type tickState struct {
	errs  []error
	stuck map[string]bool // runs not to advance again in this call
	holds map[string]int  // how often Config.Gate held each run in this call until a time that had come

	// What the last scan saw: the runs, their status by id, the time, the
	// files it could not read, and when the next run waiting on a time is
	// due, which an advance since that left a run waiting may have made
	// sooner; and the runs it found due that have not started.
	runs    []Info
	status  map[string]Status
	now     time.Time
	scanErr error
	wakeAt  time.Time
	due     []string

	inFlight map[string]bool // runs whose advance this call has under way
	reports  chan report     // where each advance reports; a slot per worker, so none blocks
	woken    <-chan struct{} // closed when a run may have become due since the last scan
	stale    bool            // a run may have become due since the last scan
	rang     time.Time       // the wake time whose alarm rang last; none is set for it again
}

// report is what the advance of one run that a Tick call started returned.
type report struct {
	id  string
	out outcome
}

func newTickState(workers int) *tickState {
	return &tickState{
		stuck:    map[string]bool{},
		holds:    map[string]int{},
		inFlight: map[string]bool{},
		reports:  make(chan report, workers),
	}
}

// mustScan reports whether Tick scans the store before it starts more
// runs. Not while a due run of the last scan has yet to start; then always
// when no advance is under way, and otherwise only while ctx lasts, a
// worker is free, and a run may have become due since the last scan.
func (t *tickState) mustScan(ctx context.Context, workers int, now time.Time) bool {
	switch {
	case len(t.due) > 0:
		return false
	case len(t.inFlight) == 0:
		return true
	case ctx.Err() != nil, len(t.inFlight) >= workers:
		return false
	}
	return t.stale || (!t.wakeAt.IsZero() && !now.Before(t.wakeAt))
}

// rescan scans the store and finds the runs due now, leaving out those
// stuck or under way in this call.
func (e *Engine) rescan(t *tickState) {
	t.woken = e.wakeChan() // taken first, so a run made due during the scan wakes the call
	t.runs, t.status, t.scanErr = e.scan()
	t.now = e.now()
	t.wakeAt = nextWake(t.runs, t.now)
	t.due = dueRuns(t.runs, t.status, t.now, func(id string) bool {
		return t.stuck[id] || t.inFlight[id]
	})
	t.stale = false
}

// fill starts the due runs of the last scan, in order, while a worker is
// free. Once ctx has ended it starts none and drops the rest: an advance
// begun then would leave its run running, not pending.
func (e *Engine) fill(ctx context.Context, t *tickState) {
	reports := t.reports
	for len(t.due) > 0 && len(t.inFlight) < e.workers {
		if ctx.Err() != nil {
			t.due = nil
			return
		}
		id := t.due[0]
		t.due = t.due[1:]
		t.inFlight[id] = true
		go func() { reports <- report{id: id, out: e.advance(ctx, id)} }()
	}
}

// wait blocks until an advance ends, a run may have become due, or the
// alarm for the next wake time rings, then takes every other advance that
// has ended by then, so advances that end together cost one scan. The
// alarm is dropped before wait returns.
func (e *Engine) wait(ctx context.Context, t *tickState) {
	alarm, stop := e.setAlarm(ctx, t)
	defer stop()
	select {
	case r := <-t.reports:
		t.take(r)
	case <-t.woken:
		t.woken, t.stale = nil, true // a nil channel blocks, so a closed one cannot spin
	case <-alarm:
		t.rang = t.wakeAt // mustScan scans when the time has come by Now
	}
	for {
		select {
		case r := <-t.reports:
			t.take(r)
		default:
			return
		}
	}
}

// setAlarm sets an alarm for the next wake time the call knows of, when a
// worker is free to start the run then and ctx lasts. Otherwise it returns
// a nil channel, which never fires. No alarm is set again for a time whose
// alarm rang, so an Alarm that rings before Now gets there cannot make
// Tick spin.
func (e *Engine) setAlarm(ctx context.Context, t *tickState) (<-chan struct{}, func()) {
	if e.alarm == nil || t.wakeAt.IsZero() || !t.wakeAt.After(t.rang) ||
		len(t.inFlight) >= e.workers || ctx.Err() != nil {
		return nil, func() {}
	}
	return e.alarm(t.wakeAt)
}

// take notes what the advance of one run returned, and frees its worker.
// A run it left waiting on a time makes the next wake time sooner when
// that time comes first, since no scan has seen it.
func (t *tickState) take(r report) {
	delete(t.inFlight, r.id)
	t.note(r.id, r.out)
	t.stale = t.stale || r.out.wakes
	if at := r.out.wakeAt; !at.IsZero() && (t.wakeAt.IsZero() || at.Before(t.wakeAt)) {
		t.wakeAt = at
	}
}

// wokenSinceScan reports, without blocking, whether a run may have become
// due since the last scan began.
func (t *tickState) wokenSinceScan() bool {
	select {
	case <-t.woken:
		return true
	default:
		return false
	}
}

// note takes what the advance of the run id returned. A run is stuck when
// its advance left it pending or running, or the gate held it twice until
// a time that had come. A hold until a later time leaves the run waiting
// on that time like a sleep, so it counts toward nothing.
func (t *tickState) note(id string, out outcome) {
	switch {
	case errors.Is(out.err, ErrNotFound):
		t.stuck[id] = true // finished and removed since the scan
	case out.err != nil:
		t.errs = append(t.errs, fmt.Errorf("workflow: run %s: %w", id, out.err))
		t.stuck[id] = true
	case out.status != StatusWaiting && !out.status.Finished():
		t.stuck[id] = true
	case out.heldDue:
		t.holds[id]++
		t.stuck[id] = t.holds[id] > 1
	}
}

// wake returns the time Tick returns, from the last scan: the next wake
// time among its runs, or heldRetry after now when that is sooner and a
// run held twice until a time that had come is due.
func (t *tickState) wake() time.Time {
	next := t.wakeAt
	for _, run := range t.runs {
		if t.holds[run.ID] > 1 && run.due(t.now, t.status) {
			if soon := t.now.Add(heldRetry); next.IsZero() || soon.Before(next) {
				next = soon
			}
			break
		}
	}
	return next
}

// outcome is what an advance of one run returned.
type outcome struct {
	status  Status
	err     error
	heldDue bool      // Config.Gate held the run until a time that had come, so it is due at once
	wakes   bool      // the advance may have made a run due; see record.wakes
	wakeAt  time.Time // when the run, left waiting, is due on a time; zero for none
}

// wakeTicks tells each Tick call under way that a run may have become due,
// so one with a free worker scans again without waiting for an advance to
// end. It never blocks. A call that has not taken the channel yet scans
// after this anyway.
func (e *Engine) wakeTicks() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wake != nil {
		close(e.wake)
		e.wake = nil
	}
}

// wakeChan returns the channel the next wakeTicks closes. A Tick call
// takes it before each scan, so it misses no wake after the scan began.
func (e *Engine) wakeChan() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wake == nil {
		e.wake = make(chan struct{})
	}
	return e.wake
}

// dueRuns returns the ids of the runs due at now, in the order of runs,
// leaving out those skip reports. status holds the status of runs by id.
func dueRuns(
	runs []Info, status map[string]Status, now time.Time, skip func(id string) bool,
) []string {
	var ids []string
	for _, run := range runs {
		if !skip(run.ID) && run.due(now, status) {
			ids = append(ids, run.ID)
		}
	}
	return ids
}

// nextWake returns the earliest wake time after now among the waiting
// runs, or zero when none waits on a time.
func nextWake(runs []Info, now time.Time) time.Time {
	var next time.Time
	for _, run := range runs {
		wake := run.WakeAt
		if run.Status == StatusWaiting && wake.After(now) && (next.IsZero() || wake.Before(next)) {
			next = wake
		}
	}
	return next
}

// Cancel saves the run with id as cancelled, with reason, so no later
// step of it runs, and cancels its unfinished children, and theirs, the
// same way. A step under way sees its context end. Cancel is safe to
// repeat: on a cancelled run it cancels the children a cascade cut short
// missed. Cancelling a completed or failed run returns an error that
// wraps ErrFinished.
func (e *Engine) Cancel(id, reason string) error {
	if err := checkID(id); err != nil {
		return err
	}
	was, hasChildren, err := e.cancelRun(id, reason)
	if err != nil {
		return err
	}
	if was == StatusCompleted || was == StatusFailed {
		return fmt.Errorf("%w: %s is %s", ErrFinished, id, was)
	}
	// Its parent may await it, and a child the cascade could not cancel is
	// due, so that its own advance cancels it.
	defer e.wakeTicks()
	if !hasChildren {
		// Run.Start saves the flag before the first child exists, so a run
		// saved without it has none.
		return nil
	}
	return e.cancelChildren(id, reason)
}

// cancelRun saves the run id as cancelled, with reason, unless it has
// finished, and ends its advance under way. It returns the status the run
// had and whether its saved record says it started a child.
func (e *Engine) cancelRun(id, reason string) (Status, bool, error) {
	l := e.lockRun(id)
	defer l.mu.Unlock()
	rec, err := e.load(id)
	if err != nil {
		e.forgetMissing(id, l, err)
		return "", false, err
	}
	was := rec.Status
	if was.Finished() {
		return was, rec.HasChildren, nil
	}
	rec.moveTo(StatusCancelled)
	rec.Error = reason
	if err := e.save(rec); err != nil {
		return was, rec.HasChildren, err
	}
	if a := l.adv; a != nil {
		a.cancelled, a.reason = true, reason
		a.cancel()
	}
	return was, rec.HasChildren, nil
}

// cancelChildren cancels the unfinished runs below root, one generation
// at a time. Each generation is looked up after the one above it is
// cancelled; a child started after that lookup cancels itself on its
// first advance, which finds its parent cancelled. A child it cannot
// cancel does not stop the others; the error names it.
func (e *Engine) cancelChildren(root, reason string) error {
	parents := map[string]bool{root: true}
	seen := map[string]bool{root: true} // guards against a hand-edited parent loop
	var errs []error
	var readErr error
	for len(parents) > 0 {
		var runs []Info
		runs, readErr = e.allRuns() // each round leaves out the same bad files
		children := map[string]bool{}
		for _, run := range runs {
			if !parents[run.Parent] || seen[run.ID] {
				continue
			}
			seen[run.ID], children[run.ID] = true, true
			if run.Status.Finished() {
				continue
			}
			if _, _, err := e.cancelRun(run.ID, reason); err != nil {
				errs = append(errs, err)
			}
		}
		parents = children
	}
	return errors.Join(append(errs, readErr)...)
}

// Find returns the run with id, and false when there is none.
func (e *Engine) Find(id string) (Info, bool, error) {
	if err := checkID(id); err != nil {
		return Info{}, false, err
	}
	in, err := e.loadInfo(id)
	if errors.Is(err, ErrNotFound) {
		return Info{}, false, nil
	}
	if err != nil {
		return Info{}, false, err
	}
	return in, true, nil
}

// List returns every run, oldest first. A run it cannot read is left out
// and named in the error, so one bad file does not hide the others: List
// can return runs and an error together. A run that Remove deletes while
// List reads is left out, with no error.
func (e *Engine) List() ([]Info, error) {
	ids, err := e.store.List()
	if err != nil {
		return nil, err
	}
	return e.readInfos(ids)
}

// scan returns the runs for Tick, as allRuns does, with the status of each
// run by id, so a parent still sees its finished children.
func (e *Engine) scan() ([]Info, map[string]Status, error) {
	runs, err := e.allRuns()
	status := make(map[string]Status, len(runs))
	for _, run := range runs {
		status[run.ID] = run.Status
	}
	return runs, status, err
}

// allRuns returns every run, as List does, but reads none this Engine knows
// has finished, since a finished run never changes: for those it returns
// an Info with only ID, Parent and Status set, first and in no order.
func (e *Engine) allRuns() ([]Info, error) {
	ids, err := e.store.List()
	if err != nil {
		return nil, err
	}
	var done []Info
	e.mu.Lock()
	ids = slices.DeleteFunc(ids, func(id string) bool {
		f, ok := e.finished[id]
		if ok {
			done = append(done, Info{ID: id, Parent: f.parent, Status: f.status})
		}
		return ok
	})
	e.mu.Unlock()
	read, err := e.readInfos(ids)
	return append(done, read...), err
}

// noteFinished records the run in as finished, when its status says so,
// for a save made under the run's lock, which create and forget also
// hold, so it cannot land after either.
func (e *Engine) noteFinished(in Info) {
	if !in.Status.Finished() {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.finished[in.ID] = finishedRun{status: in.Status, parent: in.Parent}
}

// noteRead records the run in as finished, as noteFinished does, for a
// read made without the run's lock that began when the epoch was epoch.
func (e *Engine) noteRead(in Info, epoch uint64) {
	if !in.Status.Finished() {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	// Such a read can predate a Remove and a new Start of the id. Each drops
	// the note and bumps epoch under mu once the old file is gone, so a
	// stale note lands before the drop, or finds the epoch moved on.
	if e.epoch == epoch {
		e.finished[in.ID] = finishedRun{status: in.Status, parent: in.Parent}
	}
}

// unnote drops the finished note of the run id and bumps the epoch, so a
// read under way notes nothing. The caller holds e.mu.
func (e *Engine) unnote(id string) {
	delete(e.finished, id)
	e.epoch++
}

// noteEpoch returns the epoch, for a read that noteRead notes.
func (e *Engine) noteEpoch() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.epoch
}

// readInfos reads the Info of each run in ids, oldest first, and notes the
// finished ones. A run it cannot read is left out and named in the error;
// a run removed since the store listed it is left out with no error.
func (e *Engine) readInfos(ids []string) ([]Info, error) {
	infos := make([]Info, 0, len(ids))
	var bad []error
	for _, id := range ids {
		epoch := e.noteEpoch()
		in, err := e.loadInfo(id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			bad = append(bad, fmt.Errorf("workflow: run %s left out of the list: %w", id, err))
			continue
		}
		e.noteRead(in, epoch)
		infos = append(infos, in)
	}
	slices.SortFunc(infos, func(a, b Info) int {
		return cmp.Or(a.Created.Compare(b.Created), strings.Compare(a.ID, b.ID))
	})
	return infos, errors.Join(bad...)
}

// load reads one run whole.
func (e *Engine) load(id string) (*record, error) {
	rec := &record{}
	if err := e.read(id, rec); err != nil {
		return nil, err
	}
	if rec.Steps == nil {
		rec.Steps = map[string]*entry{}
	}
	if rec.Inbox == nil {
		rec.Inbox = map[string]json.RawMessage{}
	}
	return rec, nil
}

// loadInfo reads one run's Info, and skips its input, steps and inbox.
func (e *Engine) loadInfo(id string) (Info, error) {
	var in Info
	err := e.read(id, &in)
	return in, err
}

// read decodes the run id into v. It needs no lock: a Save replaces a run
// whole.
func (e *Engine) read(id string, v any) error {
	data, err := e.store.Load(id)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("workflow: decode run %s: %w", id, err)
	}
	return nil
}

// save writes one run, and notes it when it has finished. The caller
// holds the run's lock.
func (e *Engine) save(rec *record) error {
	rec.Updated = e.now()
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("workflow: encode run %s: %w", rec.ID, err)
	}
	if err := e.store.Save(rec.ID, data); err != nil {
		return err
	}
	e.noteFinished(rec.Info)
	return nil
}
