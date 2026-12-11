package source

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/input"
)

// countedRun is a Run argv that counts its runs in the file runs in its
// working directory, sets id to run<n>, runs body, then prints a card with
// that id.
func countedRun(body string) []string {
	script := `n=$(($(cat runs 2>/dev/null || echo 0) + 1)); echo "$n" >runs; id="run$n"
` + body + `
printf '{"type":"card","id":"%s","lines":["x"]}\n' "$id"`
	return []string{"sh", "-c", script}
}

// runIDs is the card ids of countedRun's first n runs.
func runIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("run%d", i+1)
	}
	return ids
}

// waitForRuns waits until the first n cards are those of countedRun's
// first n runs. More may follow.
func (r *recorder) waitForRuns(t *testing.T, n int) []tea.Msg {
	t.Helper()
	return r.waitFor(t, fmt.Sprintf("%d runs", n), func(msgs []tea.Msg) bool {
		ids := cardIDs(msgs)
		return len(ids) >= n && slices.Equal(ids[:n], runIDs(n))
	})
}

// waitForFails waits until msgs hold at least n FailMsgs and returns their
// errors.
func (r *recorder) waitForFails(t *testing.T, n int) []error {
	t.Helper()
	msgs := r.waitFor(t, fmt.Sprintf("%d fails", n), func(msgs []tea.Msg) bool {
		return len(failErrs(msgs)) >= n
	})
	return failErrs(msgs)
}

// failErrs returns the errors of the FailMsgs in msgs.
func failErrs(msgs []tea.Msg) []error {
	var errs []error
	for _, m := range msgs {
		if fail, ok := m.(input.FailMsg); ok {
			errs = append(errs, fail.Err)
		}
	}
	return errs
}

// checkGoingOn fails the test when msgs hold an EndMsg or a FailMsg.
func checkGoingOn(t *testing.T, msgs []tea.Msg) {
	t.Helper()
	if ended(msgs) || len(failErrs(msgs)) > 0 {
		t.Errorf("got an end or a fail, want neither: %s", describe(msgs))
	}
}

// stopCanceled cancels r and checks that it ends with context.Canceled in
// one final EndMsg.
func stopCanceled(t *testing.T, r *running) {
	t.Helper()
	err := r.stop(t)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want context.Canceled", err)
	}
	checkEnd(t, r.rec.snapshot(), err)
}

func TestRefreshRunsAgainWhenFileChanges(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "cards.jsonl")
	writeFile(t, data, cardLines("a"))
	r := startAsync(t, Spec{
		Run:     []string{"cat", "cards.jsonl"},
		Dir:     dir,
		Refresh: &Refresh{Changed: []string{data}, Settle: 20 * time.Millisecond},
	})
	r.rec.waitForCards(t, "a")

	writeFile(t, data, cardLines("b", "c"))
	checkGoingOn(t, r.rec.waitForCards(t, "a", "b", "c"))
	stopCanceled(t, r)
}

func TestRefreshChangedPaths(t *testing.T) {
	cases := []struct {
		name   string
		watch  string // relative to the test's folder
		change func(t *testing.T, dir string)
	}{
		{"file created later", "later", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "later"), "x\n")
		}},
		{"file replaced by rename", "data", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "data.next"), "y\n")
			if err := os.Rename(filepath.Join(dir, "data.next"), filepath.Join(dir, "data")); err != nil {
				t.Fatal(err)
			}
		}},
		{"name in a folder", "folder", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "folder", "new"), "z\n")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "data"), "x\n")
			if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
				t.Fatal(err)
			}
			r := startAsync(t, Spec{
				Run:     countedRun(":"),
				Dir:     dir,
				Refresh: &Refresh{Changed: []string{filepath.Join(dir, tc.watch)}},
			})
			r.rec.waitForRuns(t, 1)

			tc.change(t, dir)
			checkGoingOn(t, r.rec.waitForRuns(t, 2))
		})
	}
}

func TestRefreshBurstGivesOneRun(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	writeFile(t, data, "v0")
	r := startAsync(t, Spec{
		Run:     countedRun(`id="$id-$(cat data)"`),
		Dir:     dir,
		Refresh: &Refresh{Changed: []string{data}, Settle: 100 * time.Millisecond},
	})
	r.rec.waitForCards(t, "run1-v0")

	for i := 1; i <= 5; i++ {
		writeFile(t, data, fmt.Sprintf("v%d", i))
	}
	r.rec.waitForCards(t, "run1-v0", "run2-v5")
	// A second run for the burst would be run3 and read v5.
	writeFile(t, data, "v6")
	checkGoingOn(t, r.rec.waitForCards(t, "run1-v0", "run2-v5", "run3-v6"))
}

func TestRefreshTriggersDuringRunGiveOneMoreRun(t *testing.T) {
	dir := t.TempDir()
	poke := filepath.Join(dir, "poke")
	// Each run prints start<n> at once and run<n> when it ends, and marks
	// itself overlap when it finds another one going.
	body := `printf '{"type":"card","id":"start%s","lines":["x"]}\n' "$n"
[ -e busy ] && id=overlap
: >busy; sleep 0.25; rm -f busy`
	r := startAsync(t, Spec{
		Run:     countedRun(body),
		Dir:     dir,
		Refresh: &Refresh{Changed: []string{poke}},
	})
	r.rec.waitForCards(t, "start1")

	for i := range 3 {
		writeFile(t, poke, strconv.Itoa(i))
	}
	r.rec.waitForCards(t, "start1", "run1", "start2", "run2")
	// A third run for those triggers would be start3 before this poke.
	writeFile(t, poke, "again")
	checkGoingOn(t, r.rec.waitForCards(t, "start1", "run1", "start2", "run2", "start3", "run3"))
}

func TestRefreshFailedRunSendsFailAndGoesOn(t *testing.T) {
	dir := t.TempDir()
	poke := filepath.Join(dir, "poke")
	r := startAsync(t, Spec{
		Run:     countedRun(`if [ "$n" = 1 ]; then echo early >&2; echo boom >&2; exit 3; fi`),
		Dir:     dir,
		Refresh: &Refresh{Changed: []string{poke}},
	})
	errs := r.rec.waitForFails(t, 1)
	var exitErr *exec.ExitError
	if got := errs[0].Error(); !errors.As(errs[0], &exitErr) || exitErr.ExitCode() != 3 ||
		!strings.HasPrefix(got, "source: sh -c") || !strings.HasSuffix(got, ": boom") {
		t.Errorf("fail %q, want the Run error for exit status 3", got)
	}

	writeFile(t, poke, "x")
	msgs := r.rec.waitForCards(t, "run2")
	if ended(msgs) || len(failErrs(msgs)) != 1 {
		t.Errorf("got %s, want one fail, run2 and no end", describe(msgs))
	}
}

func TestRefreshStreamLineTriggersRun(t *testing.T) {
	r := startAsync(t, Spec{
		Run: countedRun(":"),
		Dir: t.TempDir(),
		Refresh: &Refresh{Streams: [][]string{
			{"sh", "-c", "sleep 0.05; echo changed; exec sleep 60"},
		}},
	})
	checkGoingOn(t, r.rec.waitForRuns(t, 2))
	stopCanceled(t, r)
}

func TestRefreshEveryTriggers(t *testing.T) {
	r := startAsync(t, Spec{
		Run:     countedRun(":"),
		Dir:     t.TempDir(),
		Refresh: &Refresh{Every: 30 * time.Millisecond},
	})
	checkGoingOn(t, r.rec.waitForRuns(t, 3))
}

func TestRefreshSettleCapUnderSteadyFlow(t *testing.T) {
	// Ticks every 5ms never leave Settle quiet, so only the cap gives run2.
	settle := 40 * time.Millisecond
	began := time.Now()
	r := startAsync(t, Spec{
		Run:     countedRun(":"),
		Dir:     t.TempDir(),
		Refresh: &Refresh{Every: 5 * time.Millisecond, Settle: settle},
	})
	r.rec.waitForRuns(t, 2)
	if took, least := time.Since(began), settleCapFactor*settle; took < least {
		t.Errorf("run2 came %v after start, want at least the cap %v", took, least)
	}
}

func TestSettlerDueAt(t *testing.T) {
	at := func(ms int) time.Time { return time.UnixMilli(int64(ms)) }
	cases := []struct {
		name     string
		settle   time.Duration
		triggers []int // ms
		want     int   // ms
	}{
		{"one trigger", 100 * time.Millisecond, []int{0}, 100},
		{"quiet after the last", 100 * time.Millisecond, []int{0, 30, 60}, 160},
		{
			"capped",
			100 * time.Millisecond,
			[]int{0, 90, 180, 270, 360, 450, 540, 630, 720, 810, 900, 990},
			1000,
		},
		// Due at the first trigger, which is past: at once.
		{"no settle", 0, []int{0, 30}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := settler{settle: tc.settle}
			if _, ok := s.dueAt(); ok {
				t.Fatal("due with no trigger")
			}
			for _, ms := range tc.triggers {
				s.trigger(at(ms))
			}
			if got, ok := s.dueAt(); !ok || !got.Equal(at(tc.want)) {
				t.Errorf("dueAt = %v %v, want %v", got.UnixMilli(), ok, tc.want)
			}
			s.clear()
			if _, ok := s.dueAt(); ok {
				t.Fatal("due after clear")
			}
			s.trigger(at(5000))
			if got, _ := s.dueAt(); !got.Equal(at(5000).Add(tc.settle)) {
				t.Errorf(
					"after clear dueAt = %v, want Settle after the new trigger",
					got.UnixMilli(),
				)
			}
		})
	}
}

func TestRefreshMissingChangedFolderEnds(t *testing.T) {
	dir := t.TempDir()
	msgs, err := runToEnd(t, Spec{
		Run:     countedRun(":"),
		Dir:     dir,
		Refresh: &Refresh{Changed: []string{filepath.Join(dir, "no-such-dir", "file")}},
	})
	if !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "source: watch ") {
		t.Errorf("Start = %v, want a watch error for the missing folder", err)
	}
	if ids := cardIDs(msgs); len(ids) > 0 {
		t.Errorf("cards %v, want no run", ids)
	}
}

func TestRefreshCancelStopsRunAndStreams(t *testing.T) {
	dir := t.TempDir()
	run := `echo "{\"type\":\"card\",\"id\":\"$$\",\"lines\":[\"x\"]}"; sleep 60 | cat`
	stream := `echo $$ >stream.pid; sleep 60 | cat`
	r := startAsync(t, Spec{
		Run:     []string{"sh", "-c", run},
		Dir:     dir,
		Refresh: &Refresh{Streams: [][]string{{"sh", "-c", stream}}, Every: time.Hour},
	})
	msgs := r.rec.waitFor(t, "the first card", func(msgs []tea.Msg) bool {
		return len(cardIDs(msgs)) == 1
	})
	runGroup, err := strconv.Atoi(cardIDs(msgs)[0])
	if err != nil {
		t.Fatal(err)
	}
	streamGroup := waitForPID(t, filepath.Join(dir, "stream.pid"))

	checkStopsQuickly(t, r)
	waitGroupGone(t, runGroup)
	waitGroupGone(t, streamGroup)
}

// checkStopsQuickly cancels r and checks that it ends soon, with
// context.Canceled in one final EndMsg.
func checkStopsQuickly(t *testing.T, r *running) {
	t.Helper()
	began := time.Now()
	stopCanceled(t, r)
	if took := time.Since(began); took > stopGrace+time.Second {
		t.Errorf("Start took %v to return after cancel", took)
	}
}

// waitForPID waits until the file at path holds a pid on a line of its own
// and returns it.
func waitForPID(t *testing.T, path string) int {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(waitLimit)
	for {
		if b, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(b), "\n") {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatalf("%s holds %q, want a pid", path, b)
			}
			return pid
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("no pid in %s", path)
		}
	}
}

func TestRestartRunsCommandAgain(t *testing.T) {
	r := startAsync(t, Spec{Run: countedRun(":"), Dir: t.TempDir(), Restart: 30 * time.Millisecond})
	checkGoingOn(t, r.rec.waitForRuns(t, 3))
	stopCanceled(t, r)
}

func TestRestartFailingCommandSendsFailsWithoutSpin(t *testing.T) {
	restartAfter := 100 * time.Millisecond
	began := time.Now()
	r := startAsync(t, Spec{
		Run:     []string{"sh", "-c", "echo nope >&2; exit 1"},
		Restart: restartAfter,
	})
	errs := r.rec.waitForFails(t, 3)
	// Three runs have two waits between them.
	if took := time.Since(began); took < 2*restartAfter {
		t.Errorf("three runs took %v, want at least %v", took, 2*restartAfter)
	}
	for _, err := range errs {
		var exitErr *exec.ExitError
		if got := err.Error(); !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 ||
			!strings.HasPrefix(got, "source: sh -c") || !strings.HasSuffix(got, ": nope") {
			t.Errorf("fail %q, want the Run error for exit status 1", got)
		}
	}
	if msgs := r.rec.snapshot(); ended(msgs) {
		t.Errorf("got an end while restarting: %s", describe(msgs))
	}
}

func TestRestartCancel(t *testing.T) {
	t.Run("during a run", func(t *testing.T) {
		script := `echo "{\"type\":\"card\",\"id\":\"$$\",\"lines\":[\"x\"]}"; sleep 60 | cat`
		r := startAsync(t, Spec{Run: []string{"sh", "-c", script}, Restart: time.Hour})
		msgs := r.rec.waitFor(t, "the first card", func(msgs []tea.Msg) bool {
			return len(cardIDs(msgs)) == 1
		})
		group, err := strconv.Atoi(cardIDs(msgs)[0])
		if err != nil {
			t.Fatal(err)
		}
		checkStopsQuickly(t, r)
		waitGroupGone(t, group)
	})
	t.Run("while waiting", func(t *testing.T) {
		r := startAsync(t, Spec{Run: countedRun(":"), Dir: t.TempDir(), Restart: time.Hour})
		r.rec.waitForRuns(t, 1)
		checkStopsQuickly(t, r)
	})
}

func TestStartRejectsBadRestartOrRefresh(t *testing.T) {
	run := []string{"true"}
	every := &Refresh{Every: time.Second}
	cases := []struct {
		name string
		spec Spec
		want string
	}{
		{
			"restart and refresh",
			Spec{Run: run, Restart: time.Second, Refresh: every},
			"only one of Restart",
		},
		{"restart with follow", Spec{Follow: "/tmp/f", Restart: time.Second}, "go with Run"},
		{"refresh with follow", Spec{Follow: "/tmp/f", Refresh: every}, "go with Run"},
		{"negative restart", Spec{Run: run, Restart: -time.Second}, "Restart -1s is below 0"},
		{"no trigger", Spec{Run: run, Refresh: &Refresh{Settle: time.Second}}, "no trigger"},
		{"negative every", Spec{Run: run, Refresh: &Refresh{Every: -time.Second}}, "Every -1s"},
		{
			"negative settle",
			Spec{Run: run, Refresh: &Refresh{Every: time.Second, Settle: -time.Second}},
			"Settle -1s",
		},
		{
			"relative changed",
			Spec{Run: run, Refresh: &Refresh{Changed: []string{"cards.jsonl"}}},
			"not an absolute path",
		},
		{
			"empty stream",
			Spec{Run: run, Refresh: &Refresh{Streams: [][]string{{"cat"}, {}}}},
			"argv is empty",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newRecorder()
			err := Start(context.Background(), tc.spec, rec.send)
			if !errors.Is(err, errBadSpec) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Start = %v, want a bad spec error with %q", err, tc.want)
			}
			checkEnd(t, rec.snapshot(), err)
		})
	}
}
