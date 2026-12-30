package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mad01/moon-kit/notify"
	"github.com/mad01/moon-kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// The steps that send a finished run's event. Their names start with "_":
// no declared step has them, and no limit counts them.
//
// Both events of a run take its id as their key, and the events service
// keeps one event per source and key. They never meet: a run reaches at
// most one of the two steps, since emitStep runs only once every declared
// step has a result and emitFailedStep only once one has failed for good,
// and moon-kit/workflow saves each result and each final failure for the run's
// life.
const (
	emitSource     = "flows"        // the source of every event flows sends
	emitStep       = "_emit"        // sends the event of a completed run
	emitFailedStep = "_emit_failed" // sends the event of a run whose step failed for good
	// emitTimeout bounds one try of an emit step: one POST to the events
	// service on localhost.
	emitTimeout = 10 * time.Second
)

// rootTag names the tag every emitted event carries: the key of the run
// that began its chain of workflows (rootOf). A wake by this tag reaches,
// in a workflow started by the same event or schedule as that first run,
// the run of the same key, so one run can wait for each of its upstreams.
const rootTag = "root"

// maxEmitData caps the data of an emitted event, measured as the JSON
// flows sends: half the 512 KiB body the events service takes. That JSON
// already writes each '<', '>' and '&' as six bytes, as events stores
// them, so they count at their full size, and the rest of the body (title,
// tags, kind, key) has room to spare.
const maxEmitData = 256 << 10

// emitRetry tries an emit step for about three days, the pause growing to
// 15 minutes. A failure means events is down or restarting; the run stays
// unfinished, its event not sent, until a try lands. A refusal that a
// retry cannot change fails the run at once (finalRefusal); any other
// failure fails it only when the tries run out.
var emitRetry = workflow.Retry{
	Tries:   300,
	Backoff: []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute},
}

// emitData is the data of an emitted event: the run, its workflow, the
// result of each finished step, how many rounds each repeat ran, and on a
// failed run's event the step that failed. The run's input is left out: a
// reader that needs it has the event that started the run, and with it out
// a chain of workflows does not nest each run's input in the next.
type emitData struct {
	Run      string                     `json:"run"`
	Workflow string                     `json:"workflow"`
	Steps    map[string]json.RawMessage `json:"steps,omitempty"`
	// StepsLeftOut is set, and Steps left out, when the step results are
	// over maxEmitData; flows get <run> shows them.
	StepsLeftOut bool `json:"steps_left_out,omitempty"`
	// Rounds is the state document's rounds: one count per repeat, so it
	// stays when Steps is left out.
	Rounds      map[string]int `json:"rounds,omitempty"`
	*failedData                // set on a failed run's event only
}

// failedData is what a failed run's event adds to its emitData.
type failedData struct {
	Error      string `json:"error"`       // what the step's last try returned
	FailedStep string `json:"failed_step"` // the declared step that failed for good
}

// finishOf returns the steps flows adds after the declared steps of def:
// with emit set, the step that sends the completed run's event; with
// emit_failed set, the one that sends the event of a run whose declared
// step failed for good. Each runs as a moon-kit/workflow step, so it is tried
// again on a failure and never runs again once it has succeeded.
func (a *App) finishOf(def config.Workflow) flow.Finish {
	var f flow.Finish
	if def.Emit != "" {
		f.Completed = func(r *workflow.Run, state flow.State) error {
			return a.emitStep(r, emitStep, func() (notify.Event, error) {
				return eventOf(def, state, nil)
			})
		}
	}
	if def.EmitFailed != "" {
		f.Failed = func(r *workflow.Run, state flow.State, failure flow.Failure) error {
			return a.emitStep(r, emitFailedStep, func() (notify.Event, error) {
				return eventOf(def, state, &failure)
			})
		}
	}
	return f
}

// emitStep runs the step name of r, which sends the event build returns,
// with emitRetry.
func (a *App) emitStep(r *workflow.Run, name string, build func() (notify.Event, error)) error {
	return r.Do(name, func(ctx context.Context) error {
		ev, err := build()
		if err != nil {
			return workflow.Fatal(fmt.Errorf("flows: encode the event of %s: %w", r.ID(), err))
		}
		return a.emit(ctx, ev)
	}, emitRetry)
}

// emit sends ev, the event of the run ev.Key. The events service keeps one
// event per source and key, so an emit tried again after a POST that
// landed is still one event.
func (a *App) emit(ctx context.Context, ev notify.Event) error {
	ctx, cancel := context.WithTimeout(ctx, emitTimeout)
	defer cancel()
	err := notify.Send(ctx, a.eventsURL, ev)
	if status, ok := refusedStatus(err); ok && finalRefusal(status) {
		return workflow.Fatal(fmt.Errorf("flows: the events service refuses the event of %s, "+
			"and would refuse it again: %w", ev.Key, err))
	}
	return err
}

// eventOf returns the event the run of state emits: source flows, key the
// run id, tags workflow, run and root, and emitDataOf as its data. With
// failure nil it tells that the run completed, at level info with kind
// def.Emit; else that the step failure names failed for good, at level
// error with kind def.EmitFailed.
func eventOf(def config.Workflow, state flow.State, failure *flow.Failure) (notify.Event, error) {
	data, err := emitDataOf(state, failure)
	if err != nil {
		return notify.Event{}, err
	}
	ev := notify.Event{
		Source: emitSource,
		Level:  "info",
		Title:  state.Run + " completed",
		Kind:   def.Emit,
		Key:    state.Run,
		Tags:   map[string]string{"workflow": def.Name, "run": state.Run, rootTag: rootOf(state)},
		Data:   data,
	}
	if failure != nil {
		ev.Level, ev.Title, ev.Kind = "error", state.Run+" failed", def.EmitFailed
	}
	return ev, nil
}

// rootOf returns the root of state's run: the root tag of the event that
// started it, when its input is an event with one, else the run's own key,
// its id after "<workflow>.". So a run that an emitted event started
// passes its upstream's root on, and a run started by hand, by a schedule
// or by an event with no root tag begins a chain of its own.
func rootOf(state flow.State) string {
	var in struct {
		Tags struct {
			Root string `json:"root"`
		} `json:"tags"`
	}
	// An input that is no object, or holds no string tags.root, has no
	// root to pass on.
	if json.Unmarshal(state.Input, &in) == nil && in.Tags.Root != "" {
		return in.Tags.Root
	}
	_, key, _ := strings.Cut(state.Run, ".")
	return key
}

// emitDataOf returns the data of the event state's run emits, with
// failure, when set, as its failedData: its emitData, or that without the
// step results when they would take it over maxEmitData.
func emitDataOf(state flow.State, failure *flow.Failure) (json.RawMessage, error) {
	full := emitData{
		Run: state.Run, Workflow: state.Workflow, Steps: state.Steps, Rounds: state.Rounds,
	}
	if failure != nil {
		full.failedData = &failedData{Error: failure.Error, FailedStep: failure.Step}
	}
	data, err := json.Marshal(full)
	if err != nil || len(data) <= maxEmitData {
		return data, err
	}
	full.Steps, full.StepsLeftOut = nil, true
	return json.Marshal(full)
}

// refusedPrefix starts the error notify.Send returns for an answer that is
// not a 2xx: "notify: events service returned <status>", then ": <message>"
// when the service gave one. moon-kit/notify has no typed error for it, so this
// text is the contract, and TestRefusedStatusReadsNotifySend pins it.
const refusedPrefix = "notify: events service returned "

// refusedStatus returns the HTTP status of a refusal notify.Send returned,
// and false for any other error, nil included.
func refusedStatus(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	rest, ok := strings.CutPrefix(err.Error(), refusedPrefix)
	if !ok || len(rest) < 3 || (len(rest) > 3 && rest[3] != ':') {
		return 0, false
	}
	status, convErr := strconv.Atoi(rest[:3])
	if convErr != nil {
		return 0, false
	}
	return status, true
}

// finalRefusal reports whether a refusal with status would come again on
// a retry: a 4xx, but for 408 (Request Timeout) and 429 (Too Many
// Requests), which say "later".
func finalRefusal(status int) bool {
	return status >= 400 && status < 500 &&
		status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}
