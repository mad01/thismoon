// Package flow turns one declared workflow into a workflow.Func. The Func
// runs the declared steps in order, and after each finished step saves the
// run's state document as the run's output, so the output always shows
// the input and the results so far.
//
// kit/workflow replays a run from the top on each advance and needs the
// names and order of its steps to stay the same for the run's life. So a
// run records the Shape of its workflow's steps when it first advances, as
// a step of its own, and each advance compares it with the declaration it
// runs under: a run whose steps changed fails at once and runs no command
// (docs/adr/0062).
//
// A run step starts its command (see the step contract on runCommand) as
// one workflow.Step, retried as the step declares. A wait step is one
// workflow.WaitFor on the step's name. A wait whose time limit passes
// does not fail the run: the step's result is the WaitTimedOut marker and
// the run goes on, since a later step may still be of use.
package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// State is the run's state document: what a run step reads on its stdin,
// and the run's output.
type State struct {
	Run      string                     `json:"run"`
	Workflow string                     `json:"workflow"`
	Input    json.RawMessage            `json:"input"`
	Steps    map[string]json.RawMessage `json:"steps"` // the result of each finished step
	// Shape is the Hash of the Shape the run started with; empty before
	// the run's first advance.
	Shape string `json:"shape,omitempty"`
}

// Shape is the kind and name of each declared step of a workflow, in
// order: what must stay the same while a run of it is unfinished. A step's
// argv, tries, backoff and timeout are left out, since they may change.
type Shape struct {
	Hash  string `json:"hash"`  // the first 12 hex digits of the SHA-256 of Steps
	Steps string `json:"steps"` // <kind>:<name> of each step, joined by ","
}

// shapeStep is the step that records the Shape a run starts with. Its "_"
// keeps it apart from the declared steps, and from the limits.
const shapeStep = "_shape"

// ShapeOf returns the Shape of the steps def declares.
func ShapeOf(def config.Workflow) Shape {
	steps := make([]string, len(def.Steps))
	for i, s := range def.Steps {
		steps[i] = string(s.Kind) + ":" + s.Name
	}
	text := strings.Join(steps, ",")
	sum := sha256.Sum256([]byte(text))
	return Shape{Hash: hex.EncodeToString(sum[:6]), Steps: text}
}

// WaitTimedOut is the result of a wait step whose time limit passed with
// no value sent.
const WaitTimedOut = `{"timed_out":true}`

// Finish is a last step that flows adds after the declared ones, such as
// the one that emits an event when the run completes. It gets the state
// document with every declared step's result, and names its step with a
// leading "_", a name no declared step can have.
type Finish func(r *workflow.Run, state State) error

// New returns the Func that runs the workflow def. finish, when not nil,
// runs after the declared steps.
//
// A run whose recorded Shape is not def's fails on that advance with an
// error that names both, before any step: its finished steps would no
// longer line up with def's. A run started before flows recorded a Shape
// records def's on its next advance, so it goes on as it did.
func New(def config.Workflow, finish Finish) workflow.Func {
	current := ShapeOf(def)
	return func(r *workflow.Run) error {
		state := State{Run: r.ID(), Workflow: def.Name, Steps: map[string]json.RawMessage{}}
		if err := r.Input(&state.Input); err != nil {
			return err
		}
		started, err := workflow.Step(r, shapeStep, func(context.Context) (Shape, error) {
			return current, nil
		})
		if err != nil {
			return err
		}
		state.Shape = started.Hash
		if err := r.SetOutput(state); err != nil {
			return err
		}
		if started.Hash != current.Hash {
			return fmt.Errorf("flow: the steps of workflow %s changed since this run started "+
				"(was %s; now %s); start it again", def.Name, started.Steps, current.Steps)
		}
		for _, step := range def.Steps {
			result, err := runStep(r, step, state)
			if err != nil {
				return err
			}
			state.Steps[step.Name] = result
			if err := r.SetOutput(state); err != nil {
				return err
			}
		}
		if finish == nil {
			return nil
		}
		return finish(r, state)
	}
}

// runStep runs one declared step and returns its result. state is the
// state document so far.
func runStep(r *workflow.Run, s config.Step, state State) (json.RawMessage, error) {
	switch s.Kind {
	case config.StepRun:
		retry := workflow.Retry{Tries: s.Tries, Backoff: s.Backoff}
		return workflow.Step(r, s.Name, func(ctx context.Context) (json.RawMessage, error) {
			stdin, err := json.Marshal(state)
			if err != nil {
				return nil, workflow.Fatal(fmt.Errorf("flow: encode state: %w", err))
			}
			return runCommand(ctx, command{run: r.ID(), step: s, try: r.Attempt(), stdin: stdin})
		}, retry)
	case config.StepWait:
		value, ok, err := workflow.WaitFor[json.RawMessage](r, s.Name, s.Wait)
		if err != nil {
			return nil, err
		}
		if !ok {
			return json.RawMessage(WaitTimedOut), nil
		}
		return value, nil
	default:
		return nil, fmt.Errorf("flow: step %q has unknown kind %q", s.Name, s.Kind)
	}
}
