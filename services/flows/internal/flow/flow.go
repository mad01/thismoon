// Package flow turns one declared workflow into a workflow.Func. The Func
// runs the declared steps in order, and after each finished step saves the
// run's state document as the run's output, so the output always shows
// the input and the results so far.
//
// moon-kit/workflow replays a run from the top on each advance and needs the
// names and order of its steps to stay the same for the run's life. So a
// run records the Shape of its workflow's steps when it first advances, as
// a step of its own, and each advance compares it with the declaration it
// runs under: a run whose steps changed fails at once and runs no command
// (docs/adr/0062).
//
// A run step starts its command (see the step contract on runCommand) as
// one workflow.Step, retried as the step declares; a sandboxed workflow's
// command starts through srt-run under its own settings (Launch). A wait
// step is one workflow.WaitFor on the step's name. A wait whose time limit
// passes does not fail the run: the step's result is the WaitTimedOut
// marker and the run goes on, since a later step may still be of use. A
// step that fails for good fails the run, after Finish.Failed when it is
// set.
//
// A run step with an until repeats in rounds: round n is the workflow.Step
// "<name>#<n>", and a workflow.Sleep "<name>#<n>.pause" follows each round
// that goes on. A step with a when or unless first saves whether it runs,
// as the step "_if.<name>"; a skipped step runs nothing and its result is
// the Skipped marker. Each round and each condition saves its decision, so
// a replay never decides again and a change to the file reaches only what
// has not run yet (docs/adr/0062).
package flow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mad01/moon-kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/cond"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// State is the run's state document: what a run step reads on its stdin,
// and the run's output.
type State struct {
	Run      string                     `json:"run"`
	Workflow string                     `json:"workflow"`
	Input    json.RawMessage            `json:"input"`
	Steps    map[string]json.RawMessage `json:"steps"` // the result of each finished step
	// Rounds is how many rounds of each repeat have run, by step name. A
	// repeat's result in Steps is its last round's, set once it ends.
	Rounds map[string]int `json:"rounds,omitempty"`
	// Shape is the Hash of the Shape the run started with; empty before
	// the run's first advance.
	Shape string `json:"shape,omitempty"`
}

// Shape is the kind and name of each declared step of a workflow, in
// order: what must stay the same while a run of it is unfinished. A step's
// argv, tries, backoff and timeout are left out, since they may change,
// and so are what its repeat and its condition hold.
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
		steps[i] = shapeKind(s) + ":" + s.Name
	}
	text := strings.Join(steps, ",")
	sum := sha256.Sum256([]byte(text))
	return Shape{Hash: hex.EncodeToString(sum[:6]), Steps: text}
}

// shapeKind is the kind of s in its Shape: run, wait, or repeat for a run
// step with an until, and a "?" after it when s has a when or unless. A
// step with neither has its kind as it was before repeats and conditions,
// so a file that uses neither keeps its Hash.
func shapeKind(s config.Step) string {
	kind := string(s.Kind)
	if s.Repeat != nil {
		kind = "repeat"
	}
	if s.Gate != nil {
		kind += "?"
	}
	return kind
}

// WaitTimedOut is the result of a wait step whose time limit passed with
// no value sent.
const WaitTimedOut = `{"timed_out":true}`

// Skipped is the result of a step whose when did not hold, or whose unless
// did: it ran nothing and used no try. A condition on it reads this
// document like any result, so a when on one of the step's own fields does
// not hold and an unless on one does.
const Skipped = `{"skipped":true}`

// gateStep starts the name of the step that saves whether a step with a
// when or unless runs: "_if.<name>". Its "_" keeps it out of the limits.
const gateStep = "_if."

// roundEnd is what one round of a repeat saves: no End for a round after
// which the repeat goes on, whose result is dropped; else the End and the
// round's result.
type roundEnd struct {
	// End is endMet, or at the cap the step's at_cap as it was when the
	// round ran: "fail" or "continue".
	End    string          `json:"end,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

// endMet is the End of a round whose result met the repeat's until.
const endMet = "met"

// capError is the error of a repeat that reached its cap, with at_cap =
// "fail", and whose last round did not meet its until.
type capError struct {
	step   string // the declared step
	rounds int    // the rounds that ran
}

func (e *capError) Error() string {
	return fmt.Sprintf("step %q did not reach until in %d rounds", e.step, e.rounds)
}

// Finish holds the last steps flows adds after the declared ones, such as
// the ones that emit an event when a run completes or fails. Each names its
// step with a leading "_", a name no declared step can have. A nil field
// adds no step.
type Finish struct {
	// Completed runs once every declared step has its result in state.
	Completed func(r *workflow.Run, state State) error
	// Failed runs when a declared step fails for good, with the results of
	// the steps before it in state, and a repeat's last result when it
	// reached its cap. The run then fails with that step's error, joined
	// with Failed's own when Failed fails for good too.
	Failed func(r *workflow.Run, state State, failure Failure) error
}

// Failure is a declared step that failed for good: its tries ran out (in
// a repeat, those of a round), a try failed in a way no retry can change,
// or a repeat with at_cap = "fail" reached its cap.
type Failure struct {
	Step  string // the declared step's name, never a round's
	Error string // the error its last try returned, or the cap's
}

// Config is what New needs beside the declaration of a workflow.
type Config struct {
	Finish Finish // the steps after the declared ones
	Log    TryLog // gets each try of a run step as a TryRecord; nil keeps none
	// Launch starts the run steps of a sandboxed workflow. A sandboxed
	// workflow with no Launch runs no command: each run step fails for
	// good. A workflow with sandbox = "off" ignores it.
	Launch Launch
}

// New returns the Func that runs the workflow def as cfg says.
//
// A run whose recorded Shape is not def's fails on that advance with an
// error that names both, before any step: its finished steps would no
// longer line up with def's. A run started before flows recorded a Shape
// records def's on its next advance, so it goes on as it did. Neither
// that failure nor a cancel runs Finish.Failed: no declared step failed.
func New(def config.Workflow, cfg Config) workflow.Func {
	current := ShapeOf(def)
	finish := cfg.Finish
	base := command{
		log:     cfg.Log,
		sandbox: sandbox{workflow: def.Name, off: def.SandboxOff, launch: cfg.Launch},
	}
	return func(r *workflow.Run) error {
		state := State{
			Run: r.ID(), Workflow: def.Name,
			Steps: map[string]json.RawMessage{}, Rounds: map[string]int{},
		}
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
			result, err := runStep(r, step, &state, base)
			if result != nil {
				state.Steps[step.Name] = result
				if err := r.SetOutput(state); err != nil {
					return err
				}
			}
			if failure, ok := failureOf(err, step.Name); ok && finish.Failed != nil {
				return failedWith(err, finish.Failed(r, state, failure))
			}
			if err != nil {
				return err
			}
		}
		if finish.Completed == nil {
			return nil
		}
		return finish.Completed(r, state)
	}
}

// failedWith returns what a run returns when a declared step failed for
// good with err and Finish.Failed then returned failErr: err once Failed
// is done; both when Failed failed for good too; else failErr as it is, a
// suspension until Failed's next try (where the replayed step returns the
// same err), a store fault or the end of a cancelled advance. Only an err
// failureOf takes gets here: any other error of a step, such as its own
// suspension, skips Failed.
func failedWith(err, failErr error) error {
	var final *workflow.StepError
	switch {
	case failErr == nil:
		return err
	case errors.As(failErr, &final):
		return errors.Join(err, failErr)
	default:
		return failErr
	}
}

// failureOf returns the Failure of the declared step name when err says it
// failed for good: a *workflow.StepError, of the step or of one of its
// rounds, or the *capError of a repeat.
func failureOf(err error, name string) (Failure, bool) {
	var stepErr *workflow.StepError
	var capErr *capError
	switch {
	case errors.As(err, &stepErr):
		return Failure{Step: name, Error: stepErr.Message}, true
	case errors.As(err, &capErr):
		return Failure{Step: name, Error: capErr.Error()}, true
	default:
		return Failure{}, false
	}
}

// runStep runs one declared step and returns its result: Skipped when its
// when or unless says it does not run. state is the state document so
// far; base holds the workflow's part of each try of a run step: its log
// and sandbox. A non-nil result comes with a nil error, or with the
// *capError of a repeat that ended at its cap.
func runStep(r *workflow.Run, s config.Step, state *State, base command) (json.RawMessage, error) {
	if s.Gate != nil {
		gate := *s.Gate
		runs, err := workflow.Step(r, gateStep+s.Name, func(context.Context) (bool, error) {
			return gate.Runs(gateDoc(gate, state)), nil
		})
		if err != nil {
			return nil, err
		}
		if !runs {
			return json.RawMessage(Skipped), nil
		}
	}
	c := base
	c.step = s
	switch {
	case s.Kind == config.StepRun && s.Repeat != nil:
		return repeat(r, c, state)
	case s.Kind == config.StepRun:
		return workflow.Step(r, s.Name, func(ctx context.Context) (json.RawMessage, error) {
			return try(ctx, r, c, state)
		}, retryOf(s))
	case s.Kind == config.StepWait:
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

// gateDoc returns the document the condition g reads: the run's input, or
// the result of the earlier step it names, which is Skipped when that step
// was skipped.
func gateDoc(g cond.Gate, state *State) json.RawMessage {
	if g.Cond.Input {
		return state.Input
	}
	return state.Steps[g.Cond.Step]
}

// repeat runs the run step c.step in rounds, as its Repeat says, and
// returns the result of the round that ended it. Round n is the step
// "<name>#<n>", tried as the step declares, and the sleep "<name>#<n>.pause"
// follows a round after which the repeat goes on. Each round saves its
// roundEnd, decided by the Repeat as it is when the round runs, so a
// replay never decides a round again and a change to the Repeat reaches
// only the rounds not yet run: a repeat that ended stays ended, and a
// lowered cap ends it at its next round. state.Rounds counts the rounds
// that ended, in the output too whenever the advance ends here.
func repeat(r *workflow.Run, c command, state *State) (json.RawMessage, error) {
	s := c.step
	for n := 1; ; n++ {
		name := s.Name + "#" + strconv.Itoa(n)
		c.round = n
		end, err := workflow.Step(r, name, func(ctx context.Context) (roundEnd, error) {
			result, err := try(ctx, r, c, state)
			if err != nil {
				return roundEnd{}, err
			}
			return decide(result, n, *s.Repeat), nil
		}, retryOf(s))
		if err != nil {
			return nil, leaveRepeat(r, state, err)
		}
		state.Rounds[s.Name] = n
		switch end.End {
		case "": // the repeat goes on
		case string(config.AtCapFail):
			return end.Result, &capError{step: s.Name, rounds: n}
		default:
			return end.Result, nil
		}
		if err := r.Sleep(name+".pause", s.Repeat.Every); err != nil {
			return nil, leaveRepeat(r, state, err)
		}
	}
}

// decide returns what round n of a repeat saves for its result: an end
// when result meets rep's until, or when n has reached rep's cap.
func decide(result json.RawMessage, n int, rep config.Repeat) roundEnd {
	switch {
	case rep.Until.Holds(result):
		return roundEnd{End: endMet, Result: result}
	case n >= rep.Rounds:
		atCap := cmp.Or(rep.AtCap, config.DefaultAtCap)
		return roundEnd{End: string(atCap), Result: result}
	default:
		return roundEnd{}
	}
}

// leaveRepeat returns err, which ends the advance inside a repeat (a
// suspension, a round that failed for good, a store fault), once the
// output holds state with the rounds that ended so far.
func leaveRepeat(r *workflow.Run, state *State, err error) error {
	if outErr := r.SetOutput(*state); outErr != nil {
		return errors.Join(err, outErr)
	}
	return err
}

// retryOf returns how often the run step s is tried, and the pauses
// between tries: per round in a repeat.
func retryOf(s config.Step) workflow.Retry {
	return workflow.Retry{Tries: s.Tries, Backoff: s.Backoff}
}

// try runs the try of the run step c.step under way in r, with state as
// its stdin.
func try(ctx context.Context, r *workflow.Run, c command, state *State) (json.RawMessage, error) {
	stdin, err := json.Marshal(state)
	if err != nil {
		return nil, workflow.Fatal(fmt.Errorf("flow: encode state: %w", err))
	}
	c.run, c.try, c.stdin = r.ID(), r.Attempt(), stdin
	return runCommand(ctx, c)
}
