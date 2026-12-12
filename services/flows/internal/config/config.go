// Package config loads what flows runs: the service settings in
// <dir>/config.toml and the workflows declared in <dir>/workflows/*.toml.
// Load parses every file, applies the defaults and checks every value, so
// the rest of flows gets typed values it can trust.
//
// A config with any error loads nothing. Load reads every file and returns
// every error it finds, joined, so one bad file does not hide the next, but
// it returns no workflow at all: flows runs the commands workflows declare,
// and it runs none from a set it could only read in part.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// The defaults Load applies to a value the config leaves out.
const (
	// DefaultPruneAfter is how long a finished run is kept.
	DefaultPruneAfter = 336 * time.Hour
	// DefaultWorkers is how many runs of one workflow advance at once.
	DefaultWorkers = 1
	// DefaultTries is how often a run step is tried, as workflow.Retry
	// defaults it.
	DefaultTries = 3
	// DefaultTimeout bounds one try of a run step: long enough for an agent
	// run, short enough that a hung command frees its worker within the hour.
	DefaultTimeout = 30 * time.Minute
)

// defaultBackoff is the pause before each next try of a run step, as
// workflow.Retry defaults it. The last pause repeats.
var defaultBackoff = []time.Duration{10 * time.Second, time.Minute}

// Config is everything flows runs with.
type Config struct {
	EventsURL  string        // events_url, else EVENTS_BASE_URL, else the events default
	PruneAfter time.Duration // how long a finished run is kept
	Limit      Limit         // tries across all workflows; the zero Limit is none
	Workflows  []Workflow    // by name
}

// Limit caps the tries of run steps in a fixed window. The zero Limit
// means no limit.
type Limit struct {
	Tries int
	Per   time.Duration
}

// Workflow is one declared workflow.
type Workflow struct {
	Name    string   // [a-z0-9-]{1,24}; the part of a run id before the first dot
	File    string   // the file that declares it
	On      []string // event kinds that start a run: exact, or a prefix ending ".*"
	Workers int      // runs that advance at once, at least 1
	Limit   Limit    // tries of this workflow; the zero Limit is none
	Emit    string   // the kind emitted when a run completes, or empty
	Steps   []Step   // in order, at least one
	Wakes   []Wake
}

// StartsOn reports whether an event of kind k starts a run of w: k is one
// of w.On, or starts with the prefix of an On entry that ends in ".*"
// ("demo.*" matches "demo.hello", not "demo").
func (w Workflow) StartsOn(k string) bool {
	return slices.ContainsFunc(w.On, func(pattern string) bool { return kindMatches(pattern, k) })
}

// kindMatches reports whether the `on` entry pattern matches the kind k.
func kindMatches(pattern, k string) bool {
	if base, ok := strings.CutSuffix(pattern, prefixSuffix); ok {
		return strings.HasPrefix(k, base+".")
	}
	return k == pattern
}

// HasWait reports whether w has a wait step called name.
func (w Workflow) HasWait(name string) bool {
	return hasWaitStep(w.Steps, name)
}

// WaitNames returns the names of w's wait steps, in order.
func (w Workflow) WaitNames() []string {
	var names []string
	for _, s := range w.Steps {
		if s.Kind == StepWait {
			names = append(names, s.Name)
		}
	}
	return names
}

// StepKind says what a step does.
type StepKind string

// The kinds of step.
const (
	StepRun  StepKind = "run"  // starts a command
	StepWait StepKind = "wait" // waits for a value sent to the run
)

// Step is one declared step. Run, Tries, Backoff and Timeout belong to a
// run step, Wait to a wait step.
type Step struct {
	Name string // [a-z0-9-]+, unique in its workflow
	Kind StepKind
	// Run is the argv, run with no shell; a leading ~ in an element is the
	// home directory. Its command, Run[0], is an absolute path, a ~/ path,
	// or a bare name that Load has resolved on the PATH to an absolute path.
	Run     []string
	Tries   int             // at least 1
	Backoff []time.Duration // the pause before each next try; the last repeats
	Timeout time.Duration   // bounds one try
	Wait    time.Duration   // the time limit of a wait; zero waits with no limit
}

// Wake sends the events of one kind to the wait step of a run: the run
// whose id is <workflow>.<the event's tag Tag>.
type Wake struct {
	Kind string // the event kind
	Wait string // the name of a wait step of the workflow
	Tag  string // the event tag that holds the run's key
}

// The files Load reads, under the config dir.
const (
	serviceFile  = "config.toml"
	workflowsDir = "workflows"
	workflowExt  = ".toml"
)

// Load reads the config in dir: config.toml and every workflows/*.toml.
// A missing file or directory means the defaults and no workflows. Any
// error, in any file, returns the zero Config and every error found.
//
// Load resolves the command of each run step that is a bare name on the
// PATH of the process that calls it, so a command that serve cannot find
// stops serve at start, and fails doctor's config check, by name.
func Load(dir string) (Config, error) {
	cfg, errs := loadService(filepath.Join(dir, serviceFile))
	flows, flowErrs := loadWorkflows(filepath.Join(dir, workflowsDir))
	errs = append(errs, flowErrs...)
	errs = append(errs, checkRings(flows)...)
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	cfg.Workflows = flows
	return cfg, nil
}

// loadService reads config.toml at path. A missing file gives the defaults.
func loadService(path string) (Config, []error) {
	var raw rawService
	ok, errs := decodeFile(path, &raw)
	if !ok {
		raw = rawService{}
	}
	cfg, cfgErrs := parseService(raw)
	return cfg, append(errs, prefix(path, cfgErrs)...)
}

// loadWorkflows reads every *.toml file in dir, in name order, and returns
// the workflows they declare, by name. A missing dir declares none.
func loadWorkflows(dir string) ([]Workflow, []error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []error{fmt.Errorf("config: read workflows: %w", err)}
	}
	var (
		flows []Workflow
		errs  []error
		seen  = map[string]string{} // workflow name -> the file that declared it
	)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), workflowExt) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		declared, fileErrs := loadWorkflowFile(path)
		errs = append(errs, fileErrs...)
		for _, wf := range declared {
			if other, dup := seen[wf.Name]; dup {
				errs = append(errs, fmt.Errorf(
					"%s: workflow %q: also declared in %s", path, wf.Name, other))
				continue
			}
			seen[wf.Name] = path
			flows = append(flows, wf)
		}
	}
	slices.SortFunc(flows, func(a, b Workflow) int { return strings.Compare(a.Name, b.Name) })
	return flows, errs
}

// loadWorkflowFile reads the workflows one file declares, by name.
func loadWorkflowFile(path string) ([]Workflow, []error) {
	var raw rawFile
	ok, errs := decodeFile(path, &raw)
	if !ok {
		return nil, errs
	}
	var flows []Workflow
	for _, name := range slices.Sorted(maps.Keys(raw.Workflow)) {
		wf, wfErrs := parseWorkflow(name, raw.Workflow[name])
		wf.File = path
		errs = append(errs, prefix(path, wfErrs)...)
		flows = append(flows, wf)
	}
	return flows, errs
}

// decodeFile decodes the TOML file at path into v. It reports false when
// the file is missing or cannot be decoded; a key v has no field for is
// an error, so a typo is never ignored.
func decodeFile(path string, v any) (bool, []error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, []error{fmt.Errorf("config: %w", err)}
	}
	md, err := toml.Decode(string(data), v)
	if err != nil {
		return false, []error{fmt.Errorf("%s: %w", path, err)}
	}
	var errs []error
	for _, key := range md.Undecoded() {
		errs = append(errs, fmt.Errorf("%s: unknown key %q", path, key.String()))
	}
	return true, errs
}

// prefix puts where in front of each error in errs.
func prefix(where string, errs []error) []error {
	for i, err := range errs {
		errs[i] = fmt.Errorf("%s: %w", where, err)
	}
	return errs
}
