package source

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// shortStreamDelay sets streamRestartDelay to d for the test. Call it
// before startAsync, so the source has stopped when the cleanup puts the
// delay back.
func shortStreamDelay(t *testing.T, d time.Duration) {
	t.Helper()
	old := streamRestartDelay
	streamRestartDelay = d
	t.Cleanup(func() { streamRestartDelay = old })
}

func TestTriggerStreamEndSendsFailAndStartsAgain(t *testing.T) {
	cases := []struct {
		name  string
		argv  []string
		check func(err error) bool
	}{
		{"failed", []string{"sh", "-c", "echo gone >&2; exit 2"}, func(err error) bool {
			var exitErr *exec.ExitError
			got := err.Error()
			return errors.As(err, &exitErr) && exitErr.ExitCode() == 2 &&
				strings.HasPrefix(got, `source: trigger sh -c "echo gone`) &&
				strings.HasSuffix(got, " ended: exit status 2: gone")
		}},
		{"clean", []string{"true"}, func(err error) bool {
			return err.Error() == "source: trigger true ended"
		}},
		{"not started", []string{"cards-source-test-no-such-program"}, func(err error) bool {
			return errors.Is(err, exec.ErrNotFound) && strings.HasPrefix(
				err.Error(), "source: start trigger cards-source-test-no-such-program: ")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortStreamDelay(t, 20*time.Millisecond)
			r := startAsync(t, Spec{
				Run: countedRun(":"),
				Dir: t.TempDir(),
				// Every shows the other triggers keep working.
				Refresh: &Refresh{Streams: [][]string{tc.argv}, Every: 25 * time.Millisecond},
			})
			// A second fail means the stream was started again.
			for _, err := range r.rec.waitForFails(t, 2) {
				if !tc.check(err) {
					t.Errorf("fail %q does not say how the stream ended", err)
				}
			}
			if msgs := r.rec.waitForRuns(t, 3); ended(msgs) {
				t.Errorf("got an end: %s", describe(msgs))
			}
			stopCanceled(t, r)
		})
	}
}

func TestReadTriggersFiresForCompleteLines(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"no newline", 0},
		{"one\n", 1},
		{"\n", 1},
	}
	for _, tc := range cases {
		fired := 0
		if err := readTriggers(strings.NewReader(tc.in), func() { fired++ }); err != nil {
			t.Fatalf("readTriggers(%q) = %v", tc.in, err)
		}
		if fired != tc.want {
			t.Errorf("readTriggers(%q) fired %d times, want %d", tc.in, fired, tc.want)
		}
	}
}
