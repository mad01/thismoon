package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/doctor"
	"github.com/mad01/thismoon/services/events/eventstest"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/client"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/server"
)

// TestDoctorChecks pins the check list `flows doctor` runs: the house
// three, then flows' own six, the three sandbox checks, the producer note
// and the prune note.
func TestDoctorChecks(t *testing.T) {
	var got []string
	for _, c := range doctorChecks(context.Background()) {
		got = append(got, c.Name)
	}
	want := []string{
		"service-reachable", "store-readable", "version-skew",
		"config-loads", "events-reachable", "feed-healthy", "run-dirs-declared", "steps-unchanged",
		"schedules-on-time", "grants-applied", "sandbox-launches", "no-stale-marker",
		"kinds-have-producers", "last-prune",
	}
	if !slices.Equal(got, want) {
		t.Errorf("doctor checks = %v, want %v", got, want)
	}
}

// TestDoctorPassesOnAHealthySetup runs `flows doctor` against a real app
// over the serve handler on a loopback port, following an events service
// of the test's own: every check passes, and a state directory that does
// not exist fails the store check by name.
func TestDoctorPassesOnAHealthySetup(t *testing.T) {
	d := newDoctorSetup(t)
	out, err := d.doctor(t)
	if err != nil {
		t.Fatalf("flows doctor on a healthy setup: %v\n%s", err, out)
	}
	for _, want := range []string{
		"ok service-reachable", "ok store-readable", "ok version-skew", "ok config-loads",
		"ok events-reachable", "ok feed-healthy", "ok run-dirs-declared", "ok steps-unchanged",
		"ok schedules-on-time (no workflow has a schedule)",
		"ok grants-applied\n", "ok sandbox-launches\n", "ok no-stale-marker\n",
		"ok kinds-have-producers (no workflow starts or wakes on a kind)",
		"ok last-prune (last pass at", "all checks passed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}

	d.stateDir = filepath.Join(d.stateDir, "absent")
	out, err = d.doctor(t)
	if err == nil || !strings.Contains(out, "FAIL store-readable") {
		t.Errorf(
			"flows doctor with a missing state dir = %v, want the store failure:\n%s",
			err,
			out,
		)
	}
}

// TestDoctorFailsOnABrokenConfig: every error of the config is printed,
// and the checks that need the config step aside.
func TestDoctorFailsOnABrokenConfig(t *testing.T) {
	d := newDoctorSetup(t)
	writeFile(t, filepath.Join(d.configDir, "config.toml"), "prune_after = \"soon\"\n")
	writeFile(t, filepath.Join(d.configDir, "workflows", "demo.toml"), "[workflow.Demo]\n")
	out := d.mustFail(t)
	for _, want := range []string{
		"FAIL config-loads", "prune_after", "Demo", "restart serve",
		"ok events-reachable (the config does not load; see config-loads)",
		"ok run-dirs-declared (the config does not load; see config-loads)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
}

// TestDoctorFailsWhenEventsIsUnreachable: the events_url of the config
// answers nothing.
func TestDoctorFailsWhenEventsIsUnreachable(t *testing.T) {
	d := newDoctorSetup(t)
	dead := "http://127.0.0.1:" + freePort(t)
	writeFile(t, filepath.Join(d.configDir, "config.toml"), fmt.Sprintf("events_url = %q\n", dead))
	out := d.mustFail(t)
	if want := "FAIL events-reachable: events not reachable at " + dead; !strings.Contains(
		out,
		want,
	) {
		t.Errorf("doctor output lacks %q:\n%s", want, out)
	}
	if !strings.Contains(out, "set events_url in config.toml") {
		t.Errorf("doctor output lacks the fix line:\n%s", out)
	}
}

// TestDoctorFailsOnAFeedError: serve whose feed reads fail shows why.
func TestDoctorFailsOnAFeedError(t *testing.T) {
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"down"}`, http.StatusServiceUnavailable)
	}))
	t.Cleanup(refused.Close)
	d := newDoctorSetup(t, func(cfg *config.Config) { cfg.EventsURL = refused.URL })
	out := d.mustFail(t)
	if want := "FAIL feed-healthy: the last read of the event feed failed: "; !strings.Contains(
		out,
		want,
	) ||
		!strings.Contains(out, "503") {
		t.Errorf("doctor output lacks %q with the 503:\n%s", want, out)
	}
}

// TestDoctorFailsOnAStrayRunDir: a runs/<workflow> directory with no
// declared workflow is named, with both fixes.
func TestDoctorFailsOnAStrayRunDir(t *testing.T) {
	d := newDoctorSetup(t)
	stray := filepath.Join(d.stateDir, "runs", "gone")
	if err := os.MkdirAll(stray, 0o700); err != nil {
		t.Fatal(err)
	}
	out := d.mustFail(t)
	for _, want := range []string{
		"FAIL run-dirs-declared", stray, "declare each workflow again", "by hand",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
}

// TestDoctorFailsOnChangedSteps: a run that started with other steps than
// the config on disk declares now is named, before serve runs that config
// and fails it.
func TestDoctorFailsOnChangedSteps(t *testing.T) {
	d := newDoctorSetup(t)
	if _, err := execute(t, "--port", d.port, "start", "demo", "k1"); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, "--port", d.port, "wait", "demo.k1", "--for", "ack",
		"--timeout", "10s"); err != nil {
		t.Fatal(err)
	}
	if out, err := d.doctor(t); err != nil || !strings.Contains(out, "ok steps-unchanged") {
		t.Fatalf("flows doctor before the change = %v:\n%s", err, out)
	}

	writeFile(t, filepath.Join(d.configDir, "workflows", "demo.toml"),
		"[workflow.demo]\n[[workflow.demo.step]]\nname = \"first\"\nrun = [\"true\"]\n"+
			"[[workflow.demo.step]]\nname = \"ack\"\nwait = \"0\"\n")
	out := d.mustFail(t)
	for _, want := range []string{
		"FAIL steps-unchanged", "demo.k1", "let runs finish, or cancel them",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
}

// TestDoctorWithServeDown: serve not answering fails service-reachable
// once; the checks that ask serve skip, and the others still run.
func TestDoctorWithServeDown(t *testing.T) {
	d := newDoctorSetup(t)
	d.port = freePort(t)
	out := d.mustFail(t)
	for _, want := range []string{
		"FAIL service-reachable", "ok config-loads", "ok events-reachable", "ok run-dirs-declared",
		"ok feed-healthy (serve did not answer; see service-reachable)",
		"ok steps-unchanged (serve did not answer; see service-reachable)",
		"ok kinds-have-producers (no workflow starts or wakes on a kind)",
		"ok last-prune (serve did not answer; see service-reachable)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
}

// TestFeedHealthy: each way the feed can be unwell fails with a line of
// its own, from the state serve reports.
func TestFeedHealthy(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	gapAt := now.Add(-time.Hour)
	tests := []struct {
		name  string
		feed  app.FeedState
		want  []string // each in the failure; none is a pass
		never []string
	}{
		{name: "fresh", feed: app.FeedState{ReadAt: now.Add(-30 * time.Second)}},
		{
			name: "error",
			feed: app.FeedState{ReadAt: now.Add(-time.Hour), Error: "feed: GET /api/feed: refused"},
			want: []string{
				"the last read of the event feed failed: feed: GET /api/feed: refused",
				"see events-reachable",
			},
			never: []string{"was last read"},
		},
		{
			name: "stale",
			feed: app.FeedState{ReadAt: now.Add(-3 * time.Minute)},
			want: []string{
				"last read at " + now.Add(-3*time.Minute).Format(time.RFC3339),
				"over 2m0s",
				"the reader stopped",
			},
		},
		{
			name: "never read",
			feed: app.FeedState{},
			want: []string{"has not been read since serve started"},
		},
		{
			name: "gap",
			feed: app.FeedState{ReadAt: now, Gap: true, GapAt: gapAt},
			want: []string{
				"reported a gap at " + gapAt.Format(time.RFC3339), "check by hand",
				"until serve restarts",
			},
			never: []string{"last read"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := stateServer(t, app.State{Feed: tt.feed})
			err := feedHealthy(c, func() time.Time { return now }).Run(context.Background())
			if len(tt.want) == 0 {
				if err != nil {
					t.Errorf("feed-healthy = %v, want a pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("feed-healthy passed, want %q", tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("feed-healthy = %q, want it to hold %q", err, w)
				}
			}
			for _, n := range tt.never {
				if strings.Contains(err.Error(), n) {
					t.Errorf("feed-healthy = %q, want it without %q", err, n)
				}
			}
		})
	}
}

// TestSchedulesOnTime: a newest firing with its run, one that waits with
// nothing dropped, and one too old to start all pass; each way a firing
// goes without a run and without a reason fails with its fix.
func TestSchedulesOnTime(t *testing.T) {
	now := time.Date(2026, 12, 12, 6, 40, 0, 0, time.UTC)
	last := now.Add(-10 * time.Minute)
	on := func(edit func(*app.ScheduleState)) *app.ScheduleState {
		s := &app.ScheduleState{
			Spec: "every 15m", Overlap: "wait", Next: last.Add(15 * time.Minute), Last: last,
			Run: "demo.at-2026-12-12-0630z",
		}
		if edit != nil {
			edit(s)
		}
		return s
	}
	const earlier = "demo.at-2026-12-12-0545z"
	tests := []struct {
		name     string
		schedule *app.ScheduleState
		want     []string // each in the failure; none is a pass
	}{
		{name: "started", schedule: on(nil)},
		{name: "waits, none dropped", schedule: on(func(s *app.ScheduleState) {
			s.Skipped, s.BlockedBy = app.SkipWaiting, earlier
		})},
		{name: "too old", schedule: on(func(s *app.ScheduleState) { s.Skipped = app.SkipTooOld })},
		{name: "dropped before, on time now", schedule: on(func(s *app.ScheduleState) {
			s.Dropped = 3
		})},
		{name: "dropped before the last start, waits now", schedule: on(func(s *app.ScheduleState) {
			s.Skipped, s.BlockedBy, s.Dropped = app.SkipWaiting, earlier, 3
		})},
		{name: "next firing within two looks", schedule: on(func(s *app.ScheduleState) {
			s.Next = now.Add(-time.Minute)
		})},
		{
			name:     "no look yet",
			schedule: &app.ScheduleState{Spec: "every 15m", Overlap: "wait"},
			want: []string{
				"workflow demo (every 15m): the scheduler has not looked since serve started",
				"see feed-healthy",
			},
		},
		{
			name:     "no look since the next firing",
			schedule: on(func(s *app.ScheduleState) { s.Next = now.Add(-3 * time.Minute) }),
			want: []string{
				"the firing at 2026-12-12T06:37:00Z has no run and no reason",
				"If the Mac woke in the last minute", "restart serve",
			},
		},
		{
			name: "start failed",
			schedule: on(func(s *app.ScheduleState) {
				s.Error = "start demo.at-2026-12-12-0630z: fault"
			}),
			want: []string{
				"the firing at 2026-12-12T06:30:00Z did not start: start demo.at-2026-12-12-0630z: fault",
				"see store-readable",
			},
		},
		{
			name: "dropped behind a run that has not ended",
			schedule: on(func(s *app.ScheduleState) {
				s.Skipped, s.BlockedBy, s.Dropped = app.SkipWaiting, earlier, 5
				s.DroppedSinceStart = 2
			}),
			want: []string{
				"2 firings waited and never started",
				"the firing at 2026-12-12T06:30:00Z waits for " + earlier + " now",
				"`flows get " + earlier + "`", "overlap = \"start\"",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := app.State{Workflows: []app.WorkflowState{
				{Name: "plain"}, {Name: "demo", Schedule: tt.schedule},
			}}
			err := schedulesOnTime(stateServer(t, st), func() time.Time { return now }).
				Run(context.Background())
			if len(tt.want) == 0 {
				if err != nil {
					t.Errorf("schedules-on-time = %v, want a pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("schedules-on-time passed, want %q", tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("schedules-on-time = %q, want it to hold %q", err, w)
				}
			}
		})
	}
}

// TestSchedulesOnTimeNotes: with no schedule the check passes with a
// note, and two schedules the scheduler has not looked at fail with a
// line each.
func TestSchedulesOnTimeNotes(t *testing.T) {
	now := time.Date(2026, 12, 12, 6, 40, 0, 0, time.UTC)
	report := doctor.Collect(context.Background(), []doctor.Check{schedulesOnTime(
		stateServer(t, app.State{Workflows: []app.WorkflowState{{Name: "plain"}}}),
		func() time.Time { return now },
	)})
	if got := report.Checks[0]; got.Status != doctor.StatusSkipped ||
		got.Detail != "no workflow has a schedule" {
		t.Errorf("schedules-on-time with no schedule = %+v, want a pass with a note", got)
	}

	fresh := app.ScheduleState{Spec: "daily 07:30", Overlap: "wait"}
	err := schedulesOnTime(stateServer(t, app.State{Workflows: []app.WorkflowState{
		{Name: "one", Schedule: &fresh}, {Name: "two", Schedule: &fresh},
	}}), func() time.Time { return now }).Run(context.Background())
	if err == nil || strings.Count(err.Error(), "\n") != 1 ||
		!strings.Contains(
			err.Error(),
			"workflow one ",
		) || !strings.Contains(err.Error(), "workflow two ") {
		t.Errorf("schedules-on-time with two late schedules = %v, want a line for each", err)
	}
}

// TestDoctorPassesWithASchedule: a real app whose workflow has a schedule
// starts its newest firing, and schedules-on-time passes on the state it
// reports.
func TestDoctorPassesWithASchedule(t *testing.T) {
	d := newDoctorSetup(t, func(cfg *config.Config) {
		cfg.Workflows[0].Schedule = config.Schedule{Kind: config.ScheduleEvery, Every: time.Hour}
	})
	c := client.New("http://localhost:" + d.port)
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err := c.State(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if s := st.Workflows[0].Schedule; s != nil && !s.Last.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the scheduler never looked; last state %+v", st.Workflows)
		}
		time.Sleep(time.Millisecond)
	}
	out, err := d.doctor(t)
	if err != nil || !strings.Contains(out, "ok schedules-on-time\n") {
		t.Errorf("flows doctor with a schedule = %v, want schedules-on-time to pass:\n%s", err, out)
	}
}

// TestKindsHaveProducers: a kind a workflow starts or wakes on that no
// workflow emits is a note naming the kind and its listeners, never a
// failure; a pipeline whose every kind has a producer passes bare.
func TestKindsHaveProducers(t *testing.T) {
	every := config.Schedule{Kind: config.ScheduleEvery, Every: time.Hour}
	tests := []struct {
		name  string
		flows []config.Workflow
		err   error // the load error
		want  string
	}{
		{"no config", nil, errors.New("bad"), "the config does not load; see config-loads"},
		{
			"none listens",
			[]config.Workflow{{Name: "plain"}},
			nil,
			"no workflow starts or wakes on a kind",
		},
		{"every kind produced", []config.Workflow{
			{Name: "build", Schedule: every, Emit: "demo.built", EmitFailed: "demo.oops"},
			{Name: "test", On: []string{"demo.built"}, Wakes: []config.Wake{{Kind: "demo.oops"}}},
		}, nil, ""},
		{"kinds from outside", []config.Workflow{
			{Name: "build", On: []string{"demo.push"}, Emit: "demo.built"},
			{Name: "report", On: []string{"demo.push", "ci.*"}, Wakes: []config.Wake{
				{Kind: "demo.built"}, {Kind: "demo.retry"},
			}},
		}, nil, "no workflow emits: ci.* for report; demo.push for build, report; " +
			"demo.retry for report. A producer outside flows must send each"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			load := func() (config.Config, error) { return config.Config{Workflows: tt.flows}, tt.err }
			got := doctor.Collect(context.Background(),
				[]doctor.Check{kindsHaveProducers(load)}).Checks[0]
			want := doctor.Result{
				Name:   "kinds-have-producers",
				Status: doctor.StatusSkipped,
				Detail: tt.want,
			}
			if tt.want == "" {
				want.Status = doctor.StatusOK
			}
			if got != want {
				t.Errorf("kinds-have-producers = %+v, want %+v", got, want)
			}
		})
	}
}

// TestLastPruneNotes: the prune line passes with what the last pass did,
// or why there was none.
func TestLastPruneNotes(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	keep := func() (config.Config, error) { return config.Config{}, nil }
	prune := func() (config.Config, error) {
		return config.Config{PruneAfter: config.DefaultPruneAfter}, nil
	}
	tests := []struct {
		name  string
		state app.State
		load  loadConfig
		want  string
	}{
		{
			"pass",
			app.State{Prune: app.PruneState{At: at, Removed: 3, Refused: 1}},
			prune,
			"last pass at 2026-12-01T09:00:00Z: 3 removed, 1 refused, 0 failed",
		},
		{"no pass yet", app.State{}, prune, "no pass since serve started"},
		{"prune_after 0", app.State{}, keep, "prune_after is 0, so every finished run is kept"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := doctor.Collect(context.Background(),
				[]doctor.Check{lastPrune(stateServer(t, tt.state), tt.load)})
			if got := report.Checks[0]; got.Status != doctor.StatusSkipped ||
				got.Detail != tt.want {
				t.Errorf("last-prune = %+v, want a pass noting %q", got, tt.want)
			}
		})
	}
}

// stateServer is a serve that answers GET /api/state with st, and a
// client of it.
func stateServer(t *testing.T, st app.State) *client.Client {
	t.Helper()
	body, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return client.New(srv.URL)
}

// doctorSetup is what `flows doctor` checks in a test: a config dir, a
// state dir and the port of a serve.
type doctorSetup struct {
	configDir, stateDir, port string
}

// newDoctorSetup writes a config that declares the sandboxed workflow
// demo and names an events service of the test's own, and serves a real
// app of that config, changed by each edit, over the serve handler on a
// loopback port. A stand-in srt-run comes first on PATH, for serve and
// doctor alike, so no sandbox starts and a real srt-run is never needed.
// It returns once the app has made its first prune pass and, unless an
// edit points it elsewhere, read the feed.
func newDoctorSetup(t *testing.T, edits ...func(*config.Config)) doctorSetup {
	t.Helper()
	standInLauncher(t, launchesStandIn)
	pinBuildInfo(t)
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	events := eventstest.Start(t)
	t.Setenv("EVENTS_BASE_URL", events)
	d := doctorSetup{configDir: t.TempDir(), stateDir: t.TempDir()}
	writeFile(
		t,
		filepath.Join(d.configDir, "config.toml"),
		fmt.Sprintf("events_url = %q\n", events),
	)
	writeFile(t, filepath.Join(d.configDir, "workflows", "demo.toml"),
		"[workflow.demo]\n[[workflow.demo.step]]\nname = \"ack\"\nwait = \"0\"\n")
	cfg, err := config.Load(config.Dirs{Config: d.configDir, State: d.stateDir})
	if err != nil {
		t.Fatal(err)
	}
	for _, edit := range edits {
		edit(&cfg)
	}
	a, err := app.New(cfg, d.stateDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		a.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-ran
	})
	srv := httptest.NewServer(server.New(a, buildinfo.Get()).Handler())
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d.port = u.Port()

	deadline := time.Now().Add(10 * time.Second)
	for {
		st := a.State()
		if !st.Prune.At.IsZero() && (!st.Feed.ReadAt.IsZero() || cfg.EventsURL != events) {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("the app never got going; last state %+v", st)
		}
		time.Sleep(time.Millisecond)
	}
}

// doctor runs `flows doctor` against d.
func (d doctorSetup) doctor(t *testing.T) (string, error) {
	t.Helper()
	return execute(
		t,
		"--port",
		d.port,
		"--state-dir",
		d.stateDir,
		"--config",
		d.configDir,
		"doctor",
	)
}

// mustFail runs `flows doctor` against d and wants it to fail.
func (d doctorSetup) mustFail(t *testing.T) string {
	t.Helper()
	out, err := d.doctor(t)
	if err == nil {
		t.Fatalf("flows doctor passed, want a failure:\n%s", out)
	}
	return out
}
