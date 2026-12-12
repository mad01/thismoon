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

	"github.com/mad01/thismoon/services/flows/internal/cond"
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
	// DefaultOverlap keeps two scheduled runs of one workflow from running
	// at once, as launchd does for a timed job.
	DefaultOverlap = OverlapWait
	// DefaultAtCap fails the run when a repeat reaches its cap.
	DefaultAtCap = AtCapFail
)

// MaxRounds is the highest cap of a repeat. Each round adds about 200 bytes
// to the run file, its step and its pause, so 1000 rounds stay near 200 KB.
const MaxRounds = 1000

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
	Name       string   // [a-z0-9-]{1,24}; the part of a run id before the first dot
	File       string   // the file that declares it
	On         []string // event kinds that start a run: exact, or a prefix ending ".*"
	Schedule   Schedule // when the clock starts a run; the zero Schedule is none
	Workers    int      // runs that advance at once, at least 1
	Limit      Limit    // tries of this workflow; the zero Limit is none
	Emit       string   // the kind emitted when a run completes, or empty
	EmitFailed string   // the kind emitted when a step of a run fails for good, or empty
	// SandboxOff is sandbox = "off": its steps run without srt, with all
	// the access of the user serve runs as. The zero value runs them
	// sandboxed.
	SandboxOff bool
	Grant      Grant // what its steps reach beyond the default; zero when SandboxOff
	// Settings is the srt settings JSON its steps run under (Render), set
	// by Load for each sandboxed workflow; nil when SandboxOff.
	Settings []byte
	Steps    []Step // in order, at least one
	Wakes    []Wake
}

// ScheduleKind says how a schedule places its firings.
type ScheduleKind string

// The kinds of schedule.
const (
	ScheduleEvery ScheduleKind = "every" // each multiple of a span since 1970-01-01 00:00 UTC
	ScheduleDaily ScheduleKind = "daily" // once per local date, at a time of day
)

// Overlap says what a firing does while an earlier scheduled run of its
// workflow is unfinished.
type Overlap string

// The overlap choices.
const (
	OverlapWait  Overlap = "wait"  // the firing waits until that run ends
	OverlapStart Overlap = "start" // the firing starts a run beside it
)

// Schedule starts runs of a workflow on the clock. Every belongs to an
// every schedule, Hour and Minute to a daily one. The zero Schedule, with
// no Kind, is none.
type Schedule struct {
	Kind    ScheduleKind
	Every   time.Duration // the span between firings: whole minutes, at least one
	Hour    int           // 0 to 23, in the local zone
	Minute  int           // 0 to 59
	Overlap Overlap
}

// Spec returns the schedule as a person reads it, such as "every 15m" or
// "daily 07:30", without its overlap. It is empty for no schedule.
func (s Schedule) Spec() string {
	switch s.Kind {
	case ScheduleEvery:
		return "every " + shortSpan(s.Every)
	case ScheduleDaily:
		return fmt.Sprintf("daily %02d:%02d", s.Hour, s.Minute)
	}
	return ""
}

// interval returns the span between two firings of s: its every, 24h for
// a daily one, and 0 for none.
func (s Schedule) interval() time.Duration {
	switch s.Kind {
	case ScheduleEvery:
		return s.Every
	case ScheduleDaily:
		return 24 * time.Hour
	}
	return 0
}

// shortSpan formats a span without the zero units Go adds: 15m, 1h, 1h30m,
// not 15m0s, 1h0m0s, 1h30m0s. A span with seconds, such as a prune_after
// of 90s, keeps them: 1m30s.
func shortSpan(d time.Duration) string {
	s := d.String()
	if whole, ok := strings.CutSuffix(s, "m0s"); ok {
		s = whole + "m"
	}
	if whole, ok := strings.CutSuffix(s, "h0m"); ok {
		s = whole + "h"
	}
	return s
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

// Step is one declared step. Run, Tries, Backoff, Timeout and Repeat
// belong to a run step, Wait to a wait step; Gate to either.
type Step struct {
	Name string // [a-z0-9-]+, unique in its workflow
	Kind StepKind
	// Run is the argv, run with no shell; a leading ~ in an element is the
	// home directory. Its command, Run[0], is an absolute path, a ~/ path,
	// or a bare name that Load has resolved on the PATH to an absolute path.
	Run     []string
	Tries   int             // at least 1; per round in a repeat
	Backoff []time.Duration // the pause before each next try; the last repeats
	Timeout time.Duration   // bounds one try
	Wait    time.Duration   // the time limit of a wait; zero waits with no limit
	// Gate is the step's when or unless, checked against earlier steps; nil
	// when it has neither, and the step always runs.
	Gate *cond.Gate
	// Repeat is the until of a run step and what goes with it; nil when it
	// has none, and the step runs once.
	Repeat *Repeat
}

// Repeat runs a run step in rounds until its result meets Until, with a
// pause of Every between rounds, at most Rounds times.
type Repeat struct {
	// Until reads the step's own result: Step and Input are never set.
	Until  cond.Cond
	Every  time.Duration // the pause between rounds, above zero
	Rounds int           // the cap: 1 to MaxRounds
	AtCap  AtCap         // what the run does when the last round does not meet Until
}

// AtCap says what a run does when a repeat reaches its cap and its last
// result does not meet until.
type AtCap string

// The at_cap choices.
const (
	AtCapFail     AtCap = "fail"     // the run fails, naming the step and the cap
	AtCapContinue AtCap = "continue" // the run goes on with the last result
)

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

// Dirs are the directories Load reads and checks grants against.
type Dirs struct {
	Config string // the config dir: config.toml and workflows/*.toml
	State  string // serve's state dir, which no grant may write; required
}

// Load reads the config in dirs.Config: config.toml and every
// workflows/*.toml. A missing file or directory means the defaults and no
// workflows. Any error, in any file, returns the zero Config and every
// error found.
//
// Load resolves the command of each run step that is a bare name on the
// PATH of the process that calls it, so a command that serve cannot find
// stops serve at start, and fails doctor's config check, by name.
//
// Load checks the grant of each sandboxed workflow against this machine
// (the home directory, dirs, that PATH, every step's command; grant.go)
// and renders its settings, so doctor checks grants without serve.
func Load(dirs Dirs) (Config, error) {
	cfg, errs := loadService(filepath.Join(dirs.Config, serviceFile))
	flows, flowErrs := loadWorkflows(filepath.Join(dirs.Config, workflowsDir))
	errs = append(errs, flowErrs...)
	errs = append(errs, checkSchedules(flows, cfg.PruneAfter)...)
	errs = append(errs, checkRings(graphOf(flows))...)
	errs = append(errs, checkGrants(flows, dirs)...)
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	cfg.Workflows = flows
	return cfg, nil
}

// checkSchedules refuses a workflow whose firings come further apart than
// pruneAfter. Its newest firing would then outlive its pruned run, so a
// clock set back would find the firing young enough and its run gone, and
// start it again. A pruneAfter of 0 prunes nothing, so it refuses none.
func checkSchedules(flows []Workflow, pruneAfter time.Duration) []error {
	if pruneAfter <= 0 {
		return nil
	}
	var errs []error
	for _, wf := range flows {
		span := wf.Schedule.interval()
		if span <= pruneAfter {
			continue
		}
		errs = append(errs, fmt.Errorf("%s: workflow %q: schedule: %s fires every %s, longer "+
			"than prune_after %s in %s, so a firing whose run was pruned could start again "+
			"after the clock is set back; set prune_after to at least %s",
			wf.File, wf.Name, wf.Schedule.Spec(), shortSpan(span), shortSpan(pruneAfter),
			serviceFile, shortSpan(span)))
	}
	return errs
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
