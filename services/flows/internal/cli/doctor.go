package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mad01/thismoon/kit/agentdoc/agentcli"
	"github.com/mad01/thismoon/kit/doctor"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/client"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// The limits of the doctor's own probes.
const (
	// eventsProbeTimeout bounds the GET on the events service's /healthz.
	eventsProbeTimeout = 3 * time.Second
	// feedStaleAfter is how old the last good read of the event feed may
	// be. A read holds for at most feed.Hold (30s) when no event comes, so
	// a reader that works reads several times in this span.
	feedStaleAfter = 2 * time.Minute
	// scheduleLateAfter is how far past a schedule's next firing the
	// scheduler's state may be. The scheduler looks at each firing and at
	// least every app.ScheduleLook, so one that works is never this late,
	// but in the first minute after the Mac wakes.
	scheduleLateAfter = 2 * app.ScheduleLook
)

func init() {
	rootCmd.AddCommand(agentcli.DoctorCommand(flows.Facts(), doctorChecks))
}

// doctorChecks builds the diagnostics at run time so they probe the resolved
// --port/--state-dir/--config (env vars included), not the compile-time
// defaults. The config is read once, by the first check that needs it.
// The checks that ask the running serve skip, pointing at
// service-reachable, when serve does not answer.
func doctorChecks(context.Context) []doctor.Check {
	baseURL := fmt.Sprintf("http://localhost:%d", flagPort)
	configDir, stateDir := flagConfigDir, flagStateDir
	load := sync.OnceValues(func() (config.Config, error) {
		return config.Load(config.Dirs{Config: configDir, State: stateDir})
	})
	serve := client.New(baseURL)
	return []doctor.Check{
		doctor.ServiceReachable(baseURL),
		doctor.StoreReadable(stateDir),
		doctor.VersionSkew(baseURL),
		configLoads(load, configDir),
		eventsReachable(load),
		feedHealthy(serve, time.Now),
		runDirsDeclared(load, configDir, stateDir),
		stepsUnchanged(serve, load, configDir),
		schedulesOnTime(serve, time.Now),
		grantsApplied(load, stateDir),
		sandboxLaunches(load, stateDir),
		noStaleMarker(configDir),
		kindsHaveProducers(load),
		lastPrune(serve, load),
	}
}

// loadConfig is config.Load of the doctor's config dir, read once.
type loadConfig func() (config.Config, error)

// skipNoConfig is the note of a check that needs the config when it does
// not load.
const skipNoConfig = "the config does not load; see config-loads"

// skipNoServe is the note of a check that asks serve when it does not
// answer.
const skipNoServe = "serve did not answer; see service-reachable"

// configLoads checks that the config serve would load on its next start
// loads, and prints every error in it when it does not.
func configLoads(load loadConfig, dir string) doctor.Check {
	return doctor.Check{
		Name: "config-loads",
		Run: func(context.Context) error {
			if _, err := load(); err != nil {
				return fmt.Errorf("config %s does not load:\n%w\n"+
					"fix each error above, then restart serve: it reads the config only on start",
					dir, err)
			}
			return nil
		},
	}
}

// eventsReachable checks that the events service the config names
// answers its health route.
func eventsReachable(load loadConfig) doctor.Check {
	return doctor.Check{
		Name: "events-reachable",
		Run: func(ctx context.Context) error {
			cfg, err := load()
			if err != nil {
				return doctor.Skip(skipNoConfig)
			}
			return probeEvents(ctx, cfg.EventsURL)
		},
	}
}

// probeEvents GETs base/healthz under eventsProbeTimeout and wants a 200.
func probeEvents(ctx context.Context, base string) error {
	ctx, cancel := context.WithTimeout(ctx, eventsProbeTimeout)
	defer cancel()
	url := strings.TrimSuffix(base, "/") + "/healthz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("events_url %q: %w", base, err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("events not reachable at %s: %w: start the events service, "+
			"or set events_url in config.toml to where it listens", base, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned %d, want 200: events_url may name another service",
			url, res.StatusCode)
	}
	return nil
}

// serveState is the part of serve's GET /api/state the doctor reads.
type serveState struct {
	Feed      client.FeedState       `json:"feed"`
	Prune     *app.PruneState        `json:"prune"` // nil from a serve that predates pruning
	Workflows []client.WorkflowState `json:"workflows"`
}

// askedServe is the result of a check whose call to serve failed with
// err: an answer that is an error fails the check, and no answer is a
// skip, which service-reachable reports.
func askedServe(call string, err error) error {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return fmt.Errorf("%s: %w", call, err)
	}
	return doctor.Skip(skipNoServe)
}

// readState asks serve for its state.
func readState(ctx context.Context, c *client.Client) (serveState, error) {
	raw, err := c.StateJSON(ctx)
	if err != nil {
		return serveState{}, askedServe("GET /api/state", err)
	}
	var st serveState
	if err := json.Unmarshal(raw, &st); err != nil {
		return serveState{}, fmt.Errorf("decode GET /api/state: %w", err)
	}
	return st, nil
}

// feedHealthy checks, from serve's state, that the event feed was read
// in the last feedStaleAfter, that the last read did not fail, and that
// the feed reported no gap since serve started. Each is its own line.
func feedHealthy(c *client.Client, now func() time.Time) doctor.Check {
	return doctor.Check{
		Name: "feed-healthy",
		Run: func(ctx context.Context) error {
			st, err := readState(ctx, c)
			if err != nil {
				return err
			}
			return errors.Join(readProblem(st.Feed, now()), gapProblem(st.Feed))
		},
	}
}

// readProblem reports a last read of the feed that failed, or, when none
// failed, one that is missing or older than feedStaleAfter at now.
func readProblem(feed client.FeedState, now time.Time) error {
	const fix = "events is down or the reader stopped; see events-reachable, then restart serve"
	switch {
	case feed.Error != "":
		return fmt.Errorf("the last read of the event feed failed: %s; "+
			"serve tries again on its own: see events-reachable and serve's log", feed.Error)
	case feed.ReadAt.IsZero():
		return errors.New("the event feed has not been read since serve started: " + fix)
	case now.Sub(feed.ReadAt) > feedStaleAfter:
		return fmt.Errorf("the event feed was last read at %s, over %s ago: %s",
			feed.ReadAt.Format(time.RFC3339), feedStaleAfter, fix)
	}
	return nil
}

// gapProblem reports a gap the feed reported since serve started: events
// dropped events serve had not read yet.
func gapProblem(feed client.FeedState) error {
	if !feed.Gap {
		return nil
	}
	return fmt.Errorf("the event feed reported a gap at %s: events dropped events serve had not "+
		"read yet, so the runs they would have started or woken are missing, and they cannot be "+
		"read again; check by hand what should have run before then. "+
		"The gap shows until serve restarts", feed.GapAt.Format(time.RFC3339))
}

// runDirsDeclared checks that every runs/<workflow> directory in the
// state dir belongs to a workflow the config declares: serve starts no
// engine for any other, so its runs stay as they are.
func runDirsDeclared(load loadConfig, configDir, stateDir string) doctor.Check {
	return doctor.Check{
		Name: "run-dirs-declared",
		Run: func(context.Context) error {
			cfg, err := load()
			if err != nil {
				return doctor.Skip(skipNoConfig)
			}
			dirs, err := app.UndeclaredRunDirs(stateDir, cfg.Workflows)
			if err != nil {
				return err
			}
			if len(dirs) == 0 {
				return nil
			}
			return fmt.Errorf(
				"runs of workflows the config does not declare, which nothing runs: %s; "+
					"declare each workflow again under %s, or remove its directory by hand",
				strings.Join(dirs, ", "),
				filepath.Join(configDir, "workflows"),
			)
		},
	}
}

// stepsUnchanged lists the unfinished runs that started with other steps
// than their workflow declares in the config: serve fails each on its
// next advance under that config, before it runs a command, since its
// finished steps no longer line up (package flow). A run that has not
// advanced yet takes the steps it first advances under, so only running
// and waiting runs can differ.
func stepsUnchanged(c *client.Client, load loadConfig, configDir string) doctor.Check {
	return doctor.Check{
		Name: "steps-unchanged",
		Run: func(ctx context.Context) error {
			cfg, err := load()
			if err != nil {
				return doctor.Skip(skipNoConfig)
			}
			declared := make(map[string]string, len(cfg.Workflows))
			for _, def := range cfg.Workflows {
				declared[def.Name] = flow.ShapeOf(def).Hash
			}
			var changed []string
			for _, status := range []workflow.Status{workflow.StatusRunning, workflow.StatusWaiting} {
				runs, err := c.List(ctx, client.Filter{Status: string(status)})
				if err != nil {
					return askedServe("GET /api/runs", err)
				}
				for _, in := range runs {
					if shape, ok := declared[in.Workflow]; ok && startedWith(in) != "" &&
						startedWith(in) != shape {
						changed = append(changed, in.ID)
					}
				}
			}
			if len(changed) == 0 {
				return nil
			}
			return fmt.Errorf("unfinished runs started with other steps than %s declares now, "+
				"so each fails on its next advance once serve runs this config: %s; "+
				"let runs finish, or cancel them, before you change a workflow's steps, "+
				"or put the steps back", filepath.Join(configDir, "workflows"),
				strings.Join(changed, ", "))
		},
	}
}

// startedWith returns the shape hash a run's output records, or "" for a
// run that recorded none.
func startedWith(in workflow.Info) string {
	var out struct {
		Shape string `json:"shape"`
	}
	if json.Unmarshal(in.Output, &out) != nil {
		return ""
	}
	return out.Shape
}

// schedulesOnTime checks, from serve's state, that the newest firing of
// each schedule has its run, or a reason it has none that is no fault:
// waiting behind an unfinished run, or older than prune_after. Each
// schedule that fails is its own line.
func schedulesOnTime(c *client.Client, now func() time.Time) doctor.Check {
	return doctor.Check{
		Name: "schedules-on-time",
		Run: func(ctx context.Context) error {
			st, err := readState(ctx, c)
			if err != nil {
				return err
			}
			scheduled := false
			var problems []error
			for _, w := range st.Workflows {
				if w.Schedule != nil {
					scheduled = true
					problems = append(problems, scheduleProblem(w.Name, *w.Schedule, now()))
				}
			}
			if !scheduled {
				return doctor.Skip("no workflow has a schedule")
			}
			return errors.Join(problems...) // nil when every schedule is on time
		},
	}
}

// scheduleProblem reports, at now, a schedule s of the workflow name whose
// newest firing has no run and should have one: the scheduler has not
// looked since serve started, or not since the next firing came, or its
// last look could not read or start the run. It also reports a firing
// that waits behind a run that has already made earlier firings drop
// (dropped_since_start > 0 with blocked_by set); firings dropped before a
// firing last started are no sign about the run waited for now. It
// returns nil for any other.
func scheduleProblem(name string, s client.ScheduleState, now time.Time) error {
	what := fmt.Sprintf("workflow %s (%s)", name, s.Spec)
	switch {
	case s.Last.IsZero():
		return fmt.Errorf("%s: the scheduler has not looked since serve started; it looks once "+
			"serve has read the event feed to its head: see feed-healthy and serve's log", what)
	case now.Sub(s.Next) > scheduleLateAfter:
		return fmt.Errorf("%s: the firing at %s has no run and no reason: the scheduler has not "+
			"looked since. If the Mac woke in the last minute, run doctor again; else restart "+
			"serve, and its first look starts the newest missed firing once",
			what, s.Next.Format(time.RFC3339))
	case s.Error != "":
		return fmt.Errorf("%s: the firing at %s did not start: %s; the scheduler tries again "+
			"each minute: see store-readable and serve's log", what, s.Last.Format(time.RFC3339),
			s.Error)
	case s.BlockedBy != "" && s.DroppedSinceStart > 0:
		return fmt.Errorf(
			"%s: %s waited and never started, and the firing at %s waits for %s "+
				"now; see why it has not ended with `flows get %s`, and cancel it with `flows cancel` "+
				"if it hangs. A shorter step timeout, or overlap = \"start\", keeps this from coming back",
			what,
			firings(s.DroppedSinceStart),
			s.Last.Format(time.RFC3339),
			s.BlockedBy,
			s.BlockedBy,
		)
	}
	return nil
}

// kindsHaveProducers notes each kind a workflow starts or wakes on that no
// workflow of the config emits, with the workflows that listen for it. It
// passes with that note, never fails: a producer outside flows, such as a
// watcher that runs `events emit`, may send the kind, and the config cannot
// show it. It reads the config only, so it runs with serve down.
func kindsHaveProducers(load loadConfig) doctor.Check {
	return doctor.Check{
		Name: "kinds-have-producers",
		Run: func(context.Context) error {
			cfg, err := load()
			if err != nil {
				return doctor.Skip(skipNoConfig)
			}
			listens := false
			listeners := map[string][]string{} // kind with no producer -> the workflows on it
			for _, n := range config.Graph(cfg) {
				listens = listens || len(n.On) > 0 || len(n.Wakes) > 0
				for _, k := range n.NoProducer {
					listeners[k] = append(listeners[k], n.Name)
				}
			}
			if !listens {
				return doctor.Skip("no workflow starts or wakes on a kind")
			}
			if len(listeners) == 0 {
				return nil
			}
			var kinds []string
			for _, k := range slices.Sorted(maps.Keys(listeners)) {
				kinds = append(kinds, k+" for "+strings.Join(listeners[k], ", "))
			}
			return doctor.Skip("no workflow emits: " + strings.Join(kinds, "; ") +
				". A producer outside flows must send each")
		},
	}
}

// lastPrune notes what serve's last prune pass did. It passes with that
// note whatever the counts: a prune fault is in serve's log, and the next
// pass tries again.
func lastPrune(c *client.Client, load loadConfig) doctor.Check {
	return doctor.Check{
		Name: "last-prune",
		Run: func(ctx context.Context) error {
			st, err := readState(ctx, c)
			if err != nil {
				return err
			}
			p := st.Prune
			switch {
			case p == nil:
				return doctor.Skip("serve predates pruning; see version-skew")
			case !p.At.IsZero():
				return doctor.Skip(fmt.Sprintf("last pass at %s: %d removed, %d refused, %d failed",
					p.At.Format(time.RFC3339), p.Removed, p.Refused, p.Failed))
			}
			if cfg, err := load(); err == nil && cfg.PruneAfter <= 0 {
				return doctor.Skip("prune_after is 0, so every finished run is kept")
			}
			return doctor.Skip("no pass since serve started")
		},
	}
}
