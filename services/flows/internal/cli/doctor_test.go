package cli

import (
	"context"
	"encoding/json"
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
// three, then flows' own five and the prune note.
func TestDoctorChecks(t *testing.T) {
	var got []string
	for _, c := range doctorChecks(context.Background()) {
		got = append(got, c.Name)
	}
	want := []string{
		"service-reachable", "store-readable", "version-skew",
		"config-loads", "events-reachable", "feed-healthy", "run-dirs-declared", "steps-unchanged",
		"last-prune",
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

// newDoctorSetup writes a config that declares the workflow demo and
// names an events service of the test's own, and serves a real app of
// that config, changed by each edit, over the serve handler on a loopback
// port. It returns once the app has made its first prune pass and, unless
// an edit points it elsewhere, read the feed.
func newDoctorSetup(t *testing.T, edits ...func(*config.Config)) doctorSetup {
	t.Helper()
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
	cfg, err := config.Load(d.configDir)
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
