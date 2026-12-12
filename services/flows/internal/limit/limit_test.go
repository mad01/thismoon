package limit_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/limit"
)

var t0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

// clock is a fake clock that moves only when a test moves it.
type clock struct{ now time.Time }

func newClock() *clock { return &clock{now: t0} }

func (c *clock) Now() time.Time { return c.now }

func (c *clock) add(d time.Duration) { c.now = c.now.Add(d) }

func statePath(t *testing.T) string {
	return filepath.Join(t.TempDir(), "limits.json")
}

func per(tries int, d time.Duration) limit.Limit {
	return limit.Limit{Tries: tries, Per: d}
}

func newLimiter(t *testing.T, cfg limit.Config) *limit.Limiter {
	t.Helper()
	l, err := limit.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return l
}

func mustGrant(t *testing.T, l *limit.Limiter, workflow string) {
	t.Helper()
	if until, reason := l.Take(workflow); !until.IsZero() {
		t.Fatalf("Take(%q) held until %v (%s), want granted", workflow, until, reason)
	}
}

func mustHold(
	t *testing.T,
	l *limit.Limiter,
	workflow string,
	wantUntil time.Time,
	wantReason string,
) {
	t.Helper()
	until, reason := l.Take(workflow)
	if !until.Equal(wantUntil) || reason != wantReason {
		t.Fatalf("Take(%q) = %v, %q; want %v, %q", workflow, until, reason, wantUntil, wantReason)
	}
}

// used returns the used counts of the global window and of workflow.
func used(t *testing.T, l *limit.Limiter, workflow string) (global, own int) {
	t.Helper()
	snap := l.Snapshot()
	if snap.Global != nil {
		global = snap.Global.Used
	}
	return global, snap.Workflows[workflow].Used
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	return string(data)
}

func TestTakeHoldsUntilWindowEndThenResets(t *testing.T) {
	c := newClock()
	l := newLimiter(t, limit.Config{
		Path: statePath(
			t,
		), Workflows: map[string]limit.Limit{"demo": per(2, time.Hour)}, Now: c.Now,
	})
	mustGrant(t, l, "demo")
	c.add(10 * time.Minute)
	mustGrant(t, l, "demo")
	end := t0.Add(time.Hour)
	mustHold(t, l, "demo", end, "limit demo: 2 tries per 1h")

	c.now = end.Add(-time.Nanosecond)
	mustHold(t, l, "demo", end, "limit demo: 2 tries per 1h")

	c.now = end
	mustGrant(t, l, "demo")
	got := l.Snapshot().Workflows["demo"]
	want := limit.Usage{Tries: 2, Per: time.Hour, Used: 1, ResetsAt: end.Add(time.Hour)}
	if got != want {
		t.Fatalf("after reset: usage = %+v, want %+v (new window from this try)", got, want)
	}
}

func TestGlobalLimitHoldsEveryWorkflow(t *testing.T) {
	c := newClock()
	l := newLimiter(t, limit.Config{
		Path:   statePath(t),
		Global: per(3, 24*time.Hour),
		Workflows: map[string]limit.Limit{
			"a": per(1, 24*time.Hour),
			"b": per(5, 24*time.Hour),
		},
		Now: c.Now,
	})
	mustGrant(t, l, "a")
	mustHold(t, l, "a", t0.Add(24*time.Hour), "limit a: 1 try per 24h")
	mustGrant(t, l, "b") // a at its limit does not stop b
	mustGrant(t, l, "c") // no limit of its own
	for _, wf := range []string{"a", "b", "c"} {
		mustHold(t, l, wf, t0.Add(24*time.Hour), "global limit: 3 tries per 24h")
	}
}

func TestRefusedTryCountsNowhere(t *testing.T) {
	tests := []struct {
		name       string
		global     limit.Limit
		own        limit.Limit
		reason     string
		wantGlobal int
		wantOwn    int
	}{
		{
			name: "held by global", global: per(2, time.Hour), own: per(5, time.Hour),
			reason: "global limit: 2 tries per 1h", wantGlobal: 2, wantOwn: 2,
		},
		{
			name: "held by workflow", global: per(5, time.Hour), own: per(2, time.Hour),
			reason: "limit demo: 2 tries per 1h", wantGlobal: 2, wantOwn: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newClock()
			l := newLimiter(t, limit.Config{
				Path: statePath(t), Global: tt.global,
				Workflows: map[string]limit.Limit{"demo": tt.own}, Now: c.Now,
			})
			mustGrant(t, l, "demo")
			mustGrant(t, l, "demo")
			for range 3 {
				mustHold(t, l, "demo", t0.Add(time.Hour), tt.reason)
			}
			if g, o := used(t, l, "demo"); g != tt.wantGlobal || o != tt.wantOwn {
				t.Fatalf("used = global %d, demo %d; want %d, %d", g, o, tt.wantGlobal, tt.wantOwn)
			}
		})
	}
}

func TestCountSurvivesReload(t *testing.T) {
	c := newClock()
	path := statePath(t)
	cfg := limit.Config{
		Path: path, Global: per(10, time.Hour),
		Workflows: map[string]limit.Limit{"demo": per(3, time.Hour)}, Now: c.Now,
	}
	l := newLimiter(t, cfg)
	mustGrant(t, l, "demo")
	c.add(5 * time.Minute)
	mustGrant(t, l, "demo")

	want := `{"global":{"start":"2026-12-11T10:00:00Z","used":2},` +
		`"workflows":{"demo":{"start":"2026-12-11T10:00:00Z","used":2}}}` + "\n"
	if got := readFile(t, path); got != want {
		t.Fatalf("state file = %s, want %s", got, want)
	}

	again := newLimiter(t, cfg)
	mustGrant(t, again, "demo")
	mustHold(t, again, "demo", t0.Add(time.Hour), "limit demo: 3 tries per 1h")
	if g, o := used(t, again, "demo"); g != 3 || o != 3 {
		t.Fatalf("after reload: used = global %d, demo %d; want 3, 3", g, o)
	}
}

func TestFailedSaveHoldsAndGrantsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	c := newClock()
	dir := t.TempDir()
	path := filepath.Join(dir, "limits.json")
	l := newLimiter(t, limit.Config{
		Path: path, Global: per(5, time.Hour),
		Workflows: map[string]limit.Limit{"demo": per(2, time.Hour)}, Now: c.Now,
	})
	mustGrant(t, l, "demo")
	before := readFile(t, path)

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	c.add(time.Minute)
	until, reason := l.Take("demo")
	if want := c.now.Add(limit.SaveFailHold); !until.Equal(want) {
		t.Fatalf("until = %v, want %v (now + SaveFailHold)", until, want)
	}
	if limit.SaveFailHold != time.Minute {
		t.Fatalf("SaveFailHold = %v, want 1m", limit.SaveFailHold)
	}
	if !strings.HasPrefix(reason, "limit counts not saved: ") ||
		!strings.Contains(reason, "permission denied") {
		t.Fatalf("reason = %q, want the save error", reason)
	}
	if g, o := used(t, l, "demo"); g != 1 || o != 1 {
		t.Fatalf("after failed save: used = global %d, demo %d; want 1, 1", g, o)
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != before {
		t.Fatalf("state file changed by a failed save: %s", got)
	}
	mustGrant(t, l, "demo")
	mustHold(t, l, "demo", t0.Add(time.Hour), "limit demo: 2 tries per 1h")
	if g, o := used(t, l, "demo"); g != 2 || o != 2 {
		t.Fatalf("after the fix: used = global %d, demo %d; want 2, 2", g, o)
	}
}

func TestNewReadsTheStateFile(t *testing.T) {
	tests := []struct {
		name    string
		content string // "" leaves the file missing
		wantErr string
	}{
		{name: "missing file is empty"},
		{name: "not JSON", content: "{not json", wantErr: "limit: decode"},
		{name: "wrong shape", content: `{"global":[]}`, wantErr: "limit: decode"},
		{
			name:    "negative count",
			content: `{"workflows":{"demo":{"start":"2026-12-11T10:00:00Z","used":-1}}}`,
			wantErr: "limit: decode",
		},
		{name: "count without start", content: `{"global":{"used":3}}`, wantErr: "limit: decode"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := statePath(t)
			if tt.content != "" {
				if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			l, err := limit.New(limit.Config{
				Path: path, Global: per(1, time.Hour),
				Workflows: map[string]limit.Limit{"demo": per(1, time.Hour)},
			})
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				if g, o := used(t, l, "demo"); g != 0 || o != 0 {
					t.Fatalf("used = %d, %d; want 0, 0", g, o)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("New error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestNewRefusesBadLimit(t *testing.T) {
	tests := []struct {
		name   string
		noPath bool
		cfg    limit.Config
	}{
		{name: "no path", noPath: true},
		{name: "global without per", cfg: limit.Config{Global: limit.Limit{Tries: 3}}},
		{name: "workflow with zero tries", cfg: limit.Config{
			Workflows: map[string]limit.Limit{"demo": {Per: time.Hour}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.noPath {
				tt.cfg.Path = statePath(t)
			}
			if _, err := limit.New(tt.cfg); err == nil {
				t.Fatal("New = nil error, want one")
			}
		})
	}
}

func TestWorkflowWithoutLimit(t *testing.T) {
	t.Run("counts toward global", func(t *testing.T) {
		c := newClock()
		l := newLimiter(t, limit.Config{Path: statePath(t), Global: per(5, time.Hour), Now: c.Now})
		for range 5 {
			mustGrant(t, l, "free")
		}
		mustHold(t, l, "free", t0.Add(time.Hour), "global limit: 5 tries per 1h")
		snap := l.Snapshot()
		if snap.Global.Used != 5 || len(snap.Workflows) != 0 {
			t.Fatalf(
				"snapshot = global %+v, workflows %v; want 5 used, no workflows",
				snap.Global,
				snap.Workflows,
			)
		}
	})
	t.Run("no limit at all", func(t *testing.T) {
		path := statePath(t)
		l := newLimiter(t, limit.Config{Path: path, Workflows: map[string]limit.Limit{"free": {}}})
		for range 100 {
			mustGrant(t, l, "free")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("state file written with nothing to count: %v", err)
		}
	})
}

func TestRemovedLimitIsDropped(t *testing.T) {
	c := newClock()
	path := statePath(t)
	l := newLimiter(t, limit.Config{
		Path: path, Global: per(9, time.Hour),
		Workflows: map[string]limit.Limit{
			"a": per(3, time.Hour),
			"b": per(3, time.Hour),
		}, Now: c.Now,
	})
	mustGrant(t, l, "a")
	mustGrant(t, l, "b")

	again := newLimiter(t, limit.Config{
		Path: path, Workflows: map[string]limit.Limit{"a": per(3, time.Hour)}, Now: c.Now,
	})
	snap := again.Snapshot()
	if _, ok := snap.Workflows["b"]; ok || snap.Global != nil {
		t.Fatalf("snapshot = %+v, want no b and no global", snap)
	}
	mustGrant(t, again, "a")
	want := `{"workflows":{"a":{"start":"2026-12-11T10:00:00Z","used":2}}}` + "\n"
	if got := readFile(t, path); got != want {
		t.Fatalf("state file = %s, want %s", got, want)
	}
}

func TestChangedLimitKeepsWindowStart(t *testing.T) {
	tests := []struct {
		name      string
		after     time.Duration // time since the first try at the restart
		changed   limit.Limit
		wantUntil time.Time // zero: granted
		wantUsed  int
	}{
		{
			name: "longer per stretches the window", after: 90 * time.Minute, changed: per(2, 2*time.Hour),
			wantUntil: t0.Add(2 * time.Hour), wantUsed: 2,
		},
		{
			name:     "shorter per ends it",
			after:    45 * time.Minute,
			changed:  per(2, 30*time.Minute),
			wantUsed: 1,
		},
		{
			name:     "more tries grant in the same window",
			after:    10 * time.Minute,
			changed:  per(3, time.Hour),
			wantUsed: 3,
		},
		{
			name: "fewer tries hold to the window end", after: 10 * time.Minute, changed: per(1, time.Hour),
			wantUntil: t0.Add(time.Hour), wantUsed: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newClock()
			path := statePath(t)
			l := newLimiter(t, limit.Config{
				Path: path, Workflows: map[string]limit.Limit{"demo": per(2, time.Hour)}, Now: c.Now,
			})
			mustGrant(t, l, "demo")
			mustGrant(t, l, "demo")
			c.add(tt.after)

			again := newLimiter(t, limit.Config{
				Path: path, Workflows: map[string]limit.Limit{"demo": tt.changed}, Now: c.Now,
			})
			until, reason := again.Take("demo")
			if !until.Equal(tt.wantUntil) {
				t.Fatalf("Take = %v (%s), want until %v", until, reason, tt.wantUntil)
			}
			got := again.Snapshot().Workflows["demo"]
			if got.Used != tt.wantUsed {
				t.Fatalf("used = %d, want %d", got.Used, tt.wantUsed)
			}
		})
	}
}

func TestSnapshotMatchesStateAndChangesNothing(t *testing.T) {
	c := newClock()
	path := statePath(t)
	l := newLimiter(t, limit.Config{
		Path: path, Global: per(300, 24*time.Hour),
		Workflows: map[string]limit.Limit{"demo": per(40, 24*time.Hour), "idle": per(5, time.Hour)},
		Now:       c.Now,
	})
	mustGrant(t, l, "demo")
	before := readFile(t, path)

	for range 3 {
		l.Snapshot()
	}
	snap := l.Snapshot()
	wantGlobal := limit.Usage{
		Tries: 300, Per: 24 * time.Hour, Used: 1, ResetsAt: t0.Add(24 * time.Hour),
	}
	if *snap.Global != wantGlobal {
		t.Fatalf("global = %+v, want %+v", *snap.Global, wantGlobal)
	}
	if got, want := snap.Workflows["idle"], (limit.Usage{Tries: 5, Per: time.Hour}); got != want {
		t.Fatalf("idle = %+v, want %+v (no window open)", got, want)
	}
	if got := readFile(t, path); got != before {
		t.Fatalf("Snapshot changed the state file: %s", got)
	}
	if g, o := used(t, l, "demo"); g != 1 || o != 1 {
		t.Fatalf("Snapshot counted a try: used = %d, %d", g, o)
	}

	data, err := json.Marshal(snap.Workflows)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"demo":{"tries":40,"per":"24h","used":1,"resets_at":"2026-12-12T10:00:00Z"},` +
		`"idle":{"tries":5,"per":"1h","used":0}}`
	if string(data) != want {
		t.Fatalf("JSON = %s, want %s", data, want)
	}

	c.add(24 * time.Hour)
	if got := l.Snapshot().Workflows["demo"]; got.Used != 0 || !got.ResetsAt.IsZero() {
		t.Fatalf("after the window ended: %+v, want used 0 and no resets_at", got)
	}
}

func TestConcurrentTakesGrantExactlyTheLimit(t *testing.T) {
	tests := []struct {
		name string
		cfg  limit.Config
	}{
		{
			name: "workflow limit",
			cfg:  limit.Config{Workflows: map[string]limit.Limit{"demo": per(10, time.Hour)}},
		},
		{name: "global limit", cfg: limit.Config{Global: per(10, time.Hour)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newClock()
			tt.cfg.Path, tt.cfg.Now = statePath(t), c.Now
			l := newLimiter(t, tt.cfg)
			var granted atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})
			for range 50 {
				wg.Go(func() {
					<-start
					if until, _ := l.Take("demo"); until.IsZero() {
						granted.Add(1)
					}
				})
			}
			close(start)
			wg.Wait()
			if got := granted.Load(); got != 10 {
				t.Fatalf("granted %d of 50, want 10", got)
			}
			again := newLimiter(t, tt.cfg)
			if until, _ := again.Take("demo"); until.IsZero() {
				t.Fatal("after reload: granted an 11th try")
			}
		})
	}
}
