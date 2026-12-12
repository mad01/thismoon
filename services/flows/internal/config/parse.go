package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/kit/timespan"
)

// The raw forms of the files, as decoded. A pointer field tells a value
// left out from one set to its zero.
type (
	rawService struct {
		EventsURL  string    `toml:"events_url"`
		PruneAfter string    `toml:"prune_after"`
		Limit      *rawLimit `toml:"limit"`
	}
	rawLimit struct {
		Tries int    `toml:"tries"`
		Per   string `toml:"per"`
	}
	rawFile struct {
		Workflow map[string]rawWorkflow `toml:"workflow"`
	}
	rawWorkflow struct {
		On      []string  `toml:"on"`
		Workers int       `toml:"workers"`
		Limit   *rawLimit `toml:"limit"`
		Emit    string    `toml:"emit"`
		Step    []rawStep `toml:"step"`
		Wake    []rawWake `toml:"wake"`
	}
	rawStep struct {
		Name    string    `toml:"name"`
		Run     *[]string `toml:"run"`
		Tries   *int      `toml:"tries"`
		Backoff []string  `toml:"backoff"`
		Timeout string    `toml:"timeout"`
		Wait    *string   `toml:"wait"`
	}
	rawWake struct {
		Kind string `toml:"kind"`
		Wait string `toml:"wait"`
		Tag  string `toml:"tag"`
	}
)

var (
	// workflowName matches a workflow name. It has no dot: a run id is
	// <workflow>.<key>, and the part before the first dot picks the workflow.
	workflowName = regexp.MustCompile(`^[a-z0-9-]{1,24}$`)
	// stepName matches a step name. Names that start with "_" are kept for
	// the steps flows adds itself.
	stepName = regexp.MustCompile(`^[a-z0-9-]+$`)
	// kind matches an event kind, as the events service checks it.
	kind = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// prefixSuffix ends an `on` kind that matches every kind with that prefix.
const prefixSuffix = ".*"

// noWaitLimit is the wait value of a wait step that waits with no limit.
const noWaitLimit = "0"

// parseService checks config.toml and applies its defaults.
func parseService(raw rawService) (Config, []error) {
	cfg := Config{EventsURL: raw.EventsURL, PruneAfter: DefaultPruneAfter}
	var errs []error
	if cfg.EventsURL == "" {
		cfg.EventsURL = notify.BaseURL()
	} else if err := checkURL(cfg.EventsURL); err != nil {
		errs = append(errs, fmt.Errorf("events_url: %w", err))
	}
	if raw.PruneAfter != "" {
		d, err := timespan.Parse(raw.PruneAfter)
		if err != nil {
			errs = append(errs, fmt.Errorf("prune_after: %w", err))
		}
		cfg.PruneAfter = d
	}
	limit, limitErrs := parseLimit(raw.Limit)
	cfg.Limit = limit
	return cfg, append(errs, prefix("limit", limitErrs)...)
}

// checkURL refuses a URL that is not an absolute http or https URL.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("must be an http or https URL, got %q", raw)
	}
	return nil
}

// parseLimit checks a limit. A limit left out is the zero Limit.
func parseLimit(raw *rawLimit) (Limit, []error) {
	if raw == nil {
		return Limit{}, nil
	}
	var errs []error
	if raw.Tries < 1 {
		errs = append(errs, fmt.Errorf("tries must be at least 1, got %d", raw.Tries))
	}
	per, err := timespan.Parse(raw.Per)
	if err != nil {
		errs = append(errs, fmt.Errorf("per: %w", err))
	}
	return Limit{Tries: raw.Tries, Per: per}, errs
}

// parseWorkflow checks one workflow and applies its defaults. Each error
// names the workflow, and the step or wake it is about.
func parseWorkflow(name string, raw rawWorkflow) (Workflow, []error) {
	wf := Workflow{Name: name, On: raw.On, Workers: raw.Workers, Emit: raw.Emit}
	var errs []error
	if !workflowName.MatchString(name) {
		errs = append(errs, fmt.Errorf("name must match %s", workflowName))
	}
	if wf.Workers < 0 {
		errs = append(errs, fmt.Errorf("workers must be 0 or more, got %d", wf.Workers))
	}
	if wf.Workers == 0 {
		wf.Workers = DefaultWorkers
	}
	errs = append(errs, checkKinds(raw.On, raw.Emit)...)
	limit, limitErrs := parseLimit(raw.Limit)
	wf.Limit = limit
	errs = append(errs, prefix("limit", limitErrs)...)
	steps, stepErrs := parseSteps(raw.Step)
	wf.Steps = steps
	errs = append(errs, stepErrs...)
	wakes, wakeErrs := parseWakes(raw.Wake, steps)
	wf.Wakes = wakes
	errs = append(errs, wakeErrs...)
	return wf, prefix(fmt.Sprintf("workflow %q", name), errs)
}

// checkKinds checks the kinds a workflow starts on and the kind it emits.
// An emit kind that one of its own `on` entries matches is refused: each
// run would start the next, without end.
func checkKinds(on []string, emit string) []error {
	var errs []error
	for _, k := range on {
		exact := strings.TrimSuffix(k, prefixSuffix)
		if !kind.MatchString(exact) {
			errs = append(errs, fmt.Errorf(
				"on: %q is not an event kind (%s), or one with %q after it",
				k, kind, prefixSuffix))
		}
		if emit != "" && kindMatches(k, emit) {
			errs = append(errs, fmt.Errorf(
				"emit: %q matches its own on entry %q, so each run would start the next "+
					"without end; emit a kind the workflow does not start on", emit, k))
		}
	}
	if emit != "" && !kind.MatchString(emit) {
		errs = append(errs, fmt.Errorf("emit: %q is not an event kind (%s)", emit, kind))
	}
	return errs
}

// parseSteps checks the steps of a workflow, in order.
func parseSteps(raws []rawStep) ([]Step, []error) {
	if len(raws) == 0 {
		return nil, []error{errors.New("has no steps")}
	}
	var (
		steps []Step
		errs  []error
		seen  = map[string]bool{}
	)
	for i, raw := range raws {
		s, stepErrs := parseStep(raw)
		if raw.Name != "" && seen[raw.Name] {
			stepErrs = append(stepErrs, errors.New("name is used by an earlier step"))
		}
		seen[raw.Name] = true
		where := fmt.Sprintf("step %q", raw.Name)
		if raw.Name == "" {
			where = fmt.Sprintf("step %d", i+1)
		}
		errs = append(errs, prefix(where, stepErrs)...)
		steps = append(steps, s)
	}
	return steps, errs
}

// parseStep checks one step and applies its defaults.
func parseStep(raw rawStep) (Step, []error) {
	var errs []error
	switch {
	case raw.Name == "":
		errs = append(errs, errors.New("has no name"))
	case strings.HasPrefix(raw.Name, "_"):
		errs = append(errs, errors.New(`name starts with "_", which flows keeps for its own steps`))
	case !stepName.MatchString(raw.Name):
		errs = append(errs, fmt.Errorf("name must match %s", stepName))
	}
	var (
		s       Step
		kindErr []error
	)
	switch {
	case raw.Run != nil && raw.Wait != nil:
		kindErr = []error{errors.New("has both run and wait; a step is one or the other")}
	case raw.Run != nil:
		s, kindErr = parseRunStep(raw)
	case raw.Wait != nil:
		s, kindErr = parseWaitStep(raw)
	default:
		kindErr = []error{errors.New("has neither run nor wait")}
	}
	s.Name = raw.Name
	return s, append(errs, kindErr...)
}

// parseRunStep checks a step that runs a command.
func parseRunStep(raw rawStep) (Step, []error) {
	s := Step{
		Kind:    StepRun,
		Run:     slices.Clone(*raw.Run),
		Tries:   DefaultTries,
		Backoff: slices.Clone(defaultBackoff),
		Timeout: DefaultTimeout,
	}
	var errs []error
	if len(s.Run) == 0 || s.Run[0] == "" {
		errs = append(errs, errors.New("run needs a command"))
	} else if cmd, err := resolveCommand(s.Run[0]); err != nil {
		errs = append(errs, err)
	} else {
		s.Run[0] = cmd
	}
	if raw.Tries != nil {
		s.Tries = *raw.Tries
		if s.Tries < 1 {
			errs = append(errs, fmt.Errorf("tries must be at least 1, got %d", s.Tries))
		}
	}
	if len(raw.Backoff) > 0 {
		s.Backoff = make([]time.Duration, len(raw.Backoff))
		for i, b := range raw.Backoff {
			d, err := timespan.Parse(b)
			if err != nil {
				errs = append(errs, fmt.Errorf("backoff: %w", err))
			}
			s.Backoff[i] = d
		}
	}
	if raw.Timeout != "" {
		d, err := timespan.Parse(raw.Timeout)
		if err != nil {
			errs = append(errs, fmt.Errorf("timeout: %w", err))
		}
		s.Timeout = d
	}
	return s, errs
}

// resolveCommand checks the command of a run step, argv[0], and returns
// the path that runs. An absolute path and a ~/ path stay as they are. A
// bare name is looked up on the PATH now, at load: a step runs with
// serve's environment, and a launcher gives serve a short PATH, so a
// command serve cannot find stops serve at start instead of failing three
// tries into a run (docs/adr/0062). A relative path with a slash is
// refused: a step runs in the home directory, not beside the config.
func resolveCommand(name string) (string, error) {
	switch {
	case filepath.IsAbs(name), strings.HasPrefix(name, "~/"):
		return name, nil
	case strings.Contains(name, "/"):
		return "", fmt.Errorf("run: %q is a relative path; give an absolute path, "+
			"one that starts with ~/, or a bare command name", name)
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return "", fmt.Errorf("run: %q is not on the PATH (%s); give its absolute path, "+
			"or start serve with a PATH that holds it", name, os.Getenv("PATH"))
	}
	return path, nil
}

// parseWaitStep checks a step that waits for a value. "0" waits with no
// limit.
func parseWaitStep(raw rawStep) (Step, []error) {
	s := Step{Kind: StepWait}
	var errs []error
	if raw.Tries != nil || len(raw.Backoff) > 0 || raw.Timeout != "" {
		errs = append(errs, errors.New("tries, backoff and timeout belong to a run step"))
	}
	if *raw.Wait != noWaitLimit {
		d, err := timespan.Parse(*raw.Wait)
		if err != nil {
			errs = append(errs, fmt.Errorf("wait: %w, or %q for no limit", err, noWaitLimit))
		}
		s.Wait = d
	}
	return s, errs
}

// parseWakes checks the wakes of a workflow against its steps.
func parseWakes(raws []rawWake, steps []Step) ([]Wake, []error) {
	var (
		wakes []Wake
		errs  []error
	)
	for i, raw := range raws {
		var wakeErrs []error
		if !kind.MatchString(raw.Kind) {
			wakeErrs = append(
				wakeErrs,
				fmt.Errorf("kind %q is not an event kind (%s)", raw.Kind, kind),
			)
		}
		if !hasWaitStep(steps, raw.Wait) {
			wakeErrs = append(
				wakeErrs,
				fmt.Errorf("wait %q names no wait step of the workflow", raw.Wait),
			)
		}
		if raw.Tag == "" {
			wakeErrs = append(wakeErrs, errors.New("has no tag"))
		}
		errs = append(errs, prefix(fmt.Sprintf("wake %d", i+1), wakeErrs)...)
		wakes = append(wakes, Wake(raw))
	}
	return wakes, errs
}

// hasWaitStep reports whether steps holds a wait step called name.
func hasWaitStep(steps []Step, name string) bool {
	return slices.ContainsFunc(steps, func(s Step) bool {
		return s.Kind == StepWait && s.Name == name
	})
}
