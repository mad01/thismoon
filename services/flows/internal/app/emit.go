package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// The step that sends a completed run's event.
const (
	emitSource = "flows" // the source of every event flows sends
	emitStep   = "_emit" // starts with "_": no declared step has it, and no limit counts it
	// emitTimeout bounds one try of the emit step: one POST to the events
	// service on localhost.
	emitTimeout = 10 * time.Second
)

// maxEmitData caps the data of an emitted event, measured as the JSON
// flows sends: half the 512 KiB body the events service takes. That JSON
// already writes each '<', '>' and '&' as six bytes, as events stores
// them, so they count at their full size, and the rest of the body (title,
// tags, kind, key) has room to spare.
const maxEmitData = 256 << 10

// emitRetry tries the emit step for about three days, the pause growing to
// 15 minutes. A failure means events is down or restarting; the run stays
// unfinished, its work done and its event not sent, until a try lands. A
// refusal that a retry cannot change fails the run at once (finalRefusal);
// any other failure fails it only when the tries run out.
var emitRetry = workflow.Retry{
	Tries:   300,
	Backoff: []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute},
}

// emitData is the data of an emitted event: the run, its workflow and the
// result of each step. The run's input is left out: a reader that needs it
// has the event that started the run, and with it out a chain of workflows
// does not nest each run's input in the next.
type emitData struct {
	Run      string                     `json:"run"`
	Workflow string                     `json:"workflow"`
	Steps    map[string]json.RawMessage `json:"steps,omitempty"`
	// StepsLeftOut is set, and Steps left out, when the step results are
	// over maxEmitData; flows get <run> shows them.
	StepsLeftOut bool `json:"steps_left_out,omitempty"`
}

// finishOf returns the step flows adds after the declared steps of def:
// with emit set, the emit step, run as a kit/workflow step so it is tried
// again on a failure and never runs again once it has succeeded; else nil.
func (a *App) finishOf(def config.Workflow) flow.Finish {
	if def.Emit == "" {
		return nil
	}
	return func(r *workflow.Run, state flow.State) error {
		return r.Do(emitStep, func(ctx context.Context) error {
			return a.emit(ctx, def, state)
		}, emitRetry)
	}
}

// emit sends the event of the completed run state.Run: source flows, kind
// def.Emit, key the run id, tags workflow and run, and emitDataOf the
// state as its data. The events service keeps one event per source and
// key, so an emit tried again after a POST that landed is still one event.
func (a *App) emit(ctx context.Context, def config.Workflow, state flow.State) error {
	data, err := emitDataOf(state)
	if err != nil {
		return workflow.Fatal(fmt.Errorf("flows: encode the event of %s: %w", state.Run, err))
	}
	ctx, cancel := context.WithTimeout(ctx, emitTimeout)
	defer cancel()
	err = notify.Send(ctx, a.eventsURL, notify.Event{
		Source: emitSource,
		Level:  "info",
		Title:  state.Run + " completed",
		Kind:   def.Emit,
		Key:    state.Run,
		Tags:   map[string]string{"workflow": def.Name, "run": state.Run},
		Data:   data,
	})
	if status, ok := refusedStatus(err); ok && finalRefusal(status) {
		return workflow.Fatal(fmt.Errorf("flows: the events service refuses the event of %s, "+
			"and would refuse it again: %w", state.Run, err))
	}
	return err
}

// emitDataOf returns the data of the event state's run emits: its
// emitData, or that without the step results when they would take it
// over maxEmitData.
func emitDataOf(state flow.State) (json.RawMessage, error) {
	full := emitData{Run: state.Run, Workflow: state.Workflow, Steps: state.Steps}
	data, err := json.Marshal(full)
	if err != nil || len(data) <= maxEmitData {
		return data, err
	}
	return json.Marshal(emitData{Run: state.Run, Workflow: state.Workflow, StepsLeftOut: true})
}

// refusedPrefix starts the error notify.Send returns for an answer that is
// not a 2xx: "notify: events service returned <status>", then ": <message>"
// when the service gave one. kit/notify has no typed error for it, so this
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
