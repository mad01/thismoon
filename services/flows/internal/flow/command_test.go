package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/mad01/thismoon/services/flows/internal/config"
)

// recorder is a TryLog that keeps the records it gets.
type recorder struct {
	mu   sync.Mutex
	recs []TryRecord
}

func (r *recorder) Record(rec TryRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
}

// only returns the one record r got.
func (r *recorder) only(t *testing.T) TryRecord {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.recs) != 1 {
		t.Fatalf("got %d records, want 1: %+v", len(r.recs), r.recs)
	}
	return r.recs[0]
}

// tryStdin is the state document a try in these tests reads on stdin.
const tryStdin = `{"token":"stdin-secret"}`

// tryArgv runs one try of a step with argv and timeout, recorded by rec,
// with its workflow's sandbox off.
func tryArgv(t *testing.T, rec *recorder, timeout time.Duration, argv ...string) error {
	t.Helper()
	_, err := tryIn(t, rec, sandbox{workflow: "demo", off: true}, timeout, argv...)
	return err
}

// tryIn runs one try of a step with argv and timeout under sb, recorded by
// rec, and returns its result.
func tryIn(
	t *testing.T, rec *recorder, sb sandbox, timeout time.Duration, argv ...string,
) (json.RawMessage, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	return runCommand(context.Background(), tryCommand(rec, sb, timeout, argv...))
}

// tryCommand is one try of a step with argv and timeout under sb, recorded
// by rec.
func tryCommand(rec *recorder, sb sandbox, timeout time.Duration, argv ...string) command {
	step := config.Step{Name: "s", Kind: config.StepRun, Run: argv, Timeout: timeout}
	return command{
		run: "demo.k1", step: step, try: 2, stdin: []byte(tryStdin), log: rec, sandbox: sb,
	}
}

// standInScript is a stand-in for srt-run that starts no sandbox. Like srt
// it stays up beside the command, as its parent, and exits with its exit
// code; like srt-run it says on stderr that it started and puts a shims
// dir first on the PATH. Beside itself it writes its pid, its argv one per
// line, and the two variables that would widen a sandbox, as it got them.
const standInScript = `#!/bin/sh
dir=$(dirname "$0")
echo $$ >"$dir/pid"
printf '%s\n' "$@" >"$dir/argv"
printf '%s|%s' "${SRT_RUN_ALLOW_DOMAINS-unset}" "${SRT_RUN_LABEL-unset}" >"$dir/env"
echo "srt-run: stand-in" >&2
shift
PATH="/stand-in/shims:$PATH" "$@"
exit $?
`

// standIn writes standInScript to a new directory and returns the Launch
// of a sandboxed workflow demo that starts through it.
func standIn(t *testing.T) Launch {
	t.Helper()
	dir := t.TempDir()
	launcher := filepath.Join(dir, "srt-run")
	if err := os.WriteFile(launcher, []byte(standInScript), 0o700); err != nil {
		t.Fatal(err)
	}
	return Launch{Launcher: launcher, Settings: filepath.Join(t.TempDir(), "flows.demo.json")}
}

// besideLauncher returns the file name the stand-in of l wrote, less its
// trailing newline, or "" when it wrote none: the stand-in never ran.
func besideLauncher(t *testing.T, l Launch, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(l.Launcher), name))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(data), "\n")
}

// TestLaunchStartsTheArgvThroughTheLauncher: a sandboxed try runs
// <launcher> <settings> /usr/bin/env PATH=<the service's PATH> <argv>, the
// state document reaches the command on stdin, its stdout is the result,
// and the try log gets the launcher's stderr and the command's.
func TestLaunchStartsTheArgvThroughTheLauncher(t *testing.T) {
	l, rec := standIn(t), &recorder{}
	script := `cat; echo said >&2`
	got, err := tryIn(t, rec, sandbox{workflow: "demo", launch: l}, 0, "/bin/sh", "-c", script)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != tryStdin {
		t.Errorf("result = %s, want the state document %s", got, tryStdin)
	}
	want := strings.Join([]string{
		l.Settings, "/usr/bin/env", "PATH=" + os.Getenv("PATH"),
		"/bin/sh", "-c", script,
	}, "\n")
	if argv := besideLauncher(t, l, "argv"); argv != want {
		t.Errorf("the launcher got\n%s\nwant\n%s", argv, want)
	}
	if lines := lineTexts(rec.only(t).Stderr); lines != "srt-run: stand-in|said" {
		t.Errorf("try log stderr = %q, want the launcher's line and the command's", lines)
	}
}

// TestLaunchPassesTheExitCode: the command's exit code comes back through
// the launcher, with the tail of stderr, the launcher's line in it.
func TestLaunchPassesTheExitCode(t *testing.T) {
	l, rec := standIn(t), &recorder{}
	_, err := tryIn(t, rec, sandbox{workflow: "demo", launch: l}, 0,
		"/bin/sh", "-c", `echo boom >&2; exit 7`)
	if err == nil || err.Error() != "exit code 7; stderr: srt-run: stand-in\nboom" {
		t.Errorf("err = %v, want exit code 7 and the stderr tail", err)
	}
	if end := rec.only(t).End; end != "exit code 7" {
		t.Errorf("try log end = %q, want exit code 7", end)
	}
}

// TestLaunchEnv: neither the launcher nor the command gets the variables
// that would widen a sandbox; the command gets the rest of the service's
// env, the FLOWS_ variables, and the service's PATH, not the launcher's.
// The same env rule holds with the sandbox off.
func TestLaunchEnv(t *testing.T) {
	t.Setenv("SRT_RUN_ALLOW_DOMAINS", "wide.example")
	t.Setenv("SRT_RUN_LABEL", "agent-shell")
	t.Setenv("SRT_RUN_RUNTIME", "node")
	t.Setenv("FLOWS_TEST_VALUE", "from-service")
	script := `printf '%s|%s|%s|%s|%s|%s' "$PATH" "${SRT_RUN_ALLOW_DOMAINS-unset}" ` +
		`"${SRT_RUN_LABEL-unset}" "$SRT_RUN_RUNTIME" "$FLOWS_TEST_VALUE" "$FLOWS_RUN"`
	want := strconv.Quote(os.Getenv("PATH") + "|unset|unset|node|from-service|demo.k1")
	for _, off := range []bool{false, true} {
		t.Run(fmt.Sprintf("off=%t", off), func(t *testing.T) {
			l := standIn(t)
			got, err := tryIn(t, &recorder{}, sandbox{workflow: "demo", off: off, launch: l}, 0,
				"/bin/sh", "-c", script)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Errorf("the command's env = %s, want %s", got, want)
			}
			if env := besideLauncher(t, l, "env"); !off && env != "unset|unset" {
				t.Errorf("the launcher's widening variables = %q, want both unset", env)
			}
		})
	}
}

// TestLaunchStopKillsTheGroup: a try stopped while its command runs kills
// the launcher and every process it started, since all stay in its group.
// The stop comes only once the command has written its pid, so how long
// the launcher takes to start never decides the test.
func TestLaunchStopKillsTheGroup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	l := standIn(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, stop := context.WithCancel(context.Background())
	done, exited := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { stop(); <-exited }) // no try outlives the test's dirs
	go func() {
		defer close(exited)
		_, err := runCommand(ctx, tryCommand(&recorder{}, sandbox{workflow: "demo", launch: l}, 0,
			"/bin/sh", "-c", `echo $$ >"$1"; exec sleep 30`, "sh", pidFile))
		done <- err
	}()
	command := pidOnce(t, pidFile, done)
	stop()
	if err := <-done; err == nil || !strings.HasPrefix(err.Error(), "stopped before it finished") {
		t.Errorf("err = %v, want a stop", err)
	}
	launcher, err := strconv.Atoi(besideLauncher(t, l, "pid"))
	if err != nil {
		t.Fatalf("launcher pid: %v", err)
	}
	groupEnded(t, launcher) // the launcher leads the group
	wantEnded(t, command)
}

// TestLaunchTimeoutEndsTheTry: the step's timeout ends a launched try that
// would run on, whether it passes before the launcher starts or after.
func TestLaunchTimeoutEndsTheTry(t *testing.T) {
	_, err := tryIn(t, &recorder{}, sandbox{workflow: "demo", launch: standIn(t)},
		100*time.Millisecond, "/bin/sleep", "30")
	if err == nil || !strings.HasPrefix(err.Error(), "timed out after 100ms") {
		t.Errorf("err = %v, want a timeout", err)
	}
}

// pidOnce waits for the pid a try's command writes to path, a line, and
// returns it. It fails the test when the try ends first, or when no pid
// comes within a deadline of its own, which no timeout of the try shares.
func pidOnce(t *testing.T, path string, done <-chan error) int {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(data), "\n") {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatalf("pid file %q: %v", data, err)
			}
			return pid
		}
		select {
		case err := <-done:
			t.Fatalf("the try ended before its command wrote its pid: %v", err)
		case <-deadline:
			t.Fatal("the command wrote no pid in 10s")
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// groupEnded fails the test unless every process of the group pgid ends
// soon.
func groupEnded(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	t.Errorf("a process of group %d still runs; the group was not killed", pgid)
}

// TestLaunchRefusals: a sandboxed try with no usable Launch, or whose
// command env would read as a variable, fails with no try left, and
// neither the launcher nor the command runs.
func TestLaunchRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		launch func(Launch) Launch
		cmd    string
		want   string
	}{
		{"no launch", func(Launch) Launch { return Launch{} }, "/usr/bin/true", "has no launcher"},
		{
			"relative launcher", func(l Launch) Launch { l.Launcher = "srt-run"; return l },
			"/usr/bin/true", "has no launcher",
		},
		{
			"relative settings", func(l Launch) Launch { l.Settings = "flows.demo.json"; return l },
			"/usr/bin/true", "has no launcher",
		},
		{"= in the command", func(l Launch) Launch { return l }, "/tmp/a=b", "holds an ="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, rec := standIn(t), &recorder{}
			_, err := tryIn(t, rec, sandbox{workflow: "demo", launch: tc.launch(l)}, 0, tc.cmd)
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(err.Error(), "nothing ran") {
				t.Fatalf("err = %v, want one that says %q and nothing ran", err, tc.want)
			}
			if argv := besideLauncher(t, l, "argv"); len(rec.recs) != 0 || argv != "" {
				t.Errorf(
					"%d try records, launcher argv %q: want nothing started",
					len(rec.recs),
					argv,
				)
			}
		})
	}
}

// TestLaunchOffRunsTheArgvItself: with the sandbox off, the argv runs as it is
// and the launcher, even when one is set, does not.
func TestLaunchOffRunsTheArgvItself(t *testing.T) {
	l := standIn(t)
	got, err := tryIn(t, &recorder{}, sandbox{workflow: "demo", off: true, launch: l}, 0,
		"/bin/echo", "bare")
	if err != nil || string(got) != `"bare"` {
		t.Errorf("result = %s, %v; want \"bare\"", got, err)
	}
	if argv := besideLauncher(t, l, "argv"); argv != "" {
		t.Errorf("the launcher ran with %q", argv)
	}
}

// wantEnded fails the test unless the process pid ends soon.
func wantEnded(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("process %d still runs; the group was not killed", pid)
}

func TestTryLogHoldsStderrAndEnd(t *testing.T) {
	rec := &recorder{}
	before := time.Now()
	err := tryArgv(t, rec, 0, "/bin/sh", "-c", `echo one >&2; printf two >&2; exit 3`)
	if err == nil || err.Error() != "exit code 3; stderr: one\ntwo" {
		t.Errorf("err = %v, want the exit code and the stderr tail as before", err)
	}
	got := rec.only(t)
	if got.Run != "demo.k1" || got.Step != "s" || got.Try != 2 || got.End != "exit code 3" {
		t.Errorf("record = %+v, want run demo.k1, step s, try 2, end exit code 3", got)
	}
	if got.Start.Before(before) || got.Took <= 0 || got.Skipped != 0 {
		t.Errorf(
			"record start %v, took %v, skipped %d; want a start after %v, a time, none skipped",
			got.Start,
			got.Took,
			got.Skipped,
			before,
		)
	}
	if texts := lineTexts(got.Stderr); texts != "one|two" {
		t.Errorf("stderr lines = %q, want one|two", texts)
	}
	for _, line := range got.Stderr {
		if line.At.Before(got.Start) || line.At.After(got.Start.Add(got.Took)) {
			t.Errorf(
				"line %q came at %v, outside the try %v + %v",
				line.Text,
				line.At,
				got.Start,
				got.Took,
			)
		}
	}
}

func TestTryLogOfEachEnd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		argv    []string
		end     string // a prefix of the record's End
	}{
		{"no stderr", 0, []string{"/usr/bin/true"}, "exit code 0"},
		{"timeout", 100 * time.Millisecond, []string{"/bin/sleep", "5"}, "timed out after 100ms"},
		{"not started", 0, []string{"/nonexistent/tool"}, "fork/exec /nonexistent/tool"},
		{"signal", 0, []string{"/bin/sh", "-c", "kill -TERM $$"}, "signal: terminated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			_ = tryArgv(t, rec, tc.timeout, tc.argv...)
			got := rec.only(t)
			if !strings.HasPrefix(got.End, tc.end) || len(got.Stderr) != 0 {
				t.Errorf(
					"record end %q with %d stderr lines, want %q and none",
					got.End,
					len(got.Stderr),
					tc.end,
				)
			}
		})
	}
}

// TestTryLogHoldsNoSecret: the argv (where an env value may sit) and the
// stdin never reach the record; only what the command wrote on stderr.
func TestTryLogHoldsNoSecret(t *testing.T) {
	rec := &recorder{}
	_ = tryArgv(
		t,
		rec,
		0,
		"/usr/bin/env",
		"FLOWS_TEST_SECRET=hunter2",
		"/bin/sh",
		"-c",
		"cat >/dev/null; exit 1",
	)
	text := fmt.Sprintf("%+v", rec.only(t))
	for _, secret := range []string{"hunter2", "FLOWS_TEST_SECRET", "stdin-secret"} {
		if strings.Contains(text, secret) {
			t.Errorf("record %s holds %q", text, secret)
		}
	}
}

func TestLogTailKeepsTheNewestLines(t *testing.T) {
	var lt lineTail
	line := strings.Repeat("x", 999) + "\n"
	written := 0
	for i := range 3 * LogTail / len(line) {
		n, err := lt.Write([]byte(fmt.Sprintf("%06d", i) + line[6:]))
		if n != len(line) || err != nil {
			t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(line))
		}
		written += n
	}
	lines := lt.done()
	kept := 0
	for _, l := range lines {
		kept += len(l.Text) + 1
	}
	if kept > LogTail || kept+lt.skipped != written {
		t.Errorf("kept %d bytes and skipped %d of %d, want at most %d kept and none lost",
			kept, lt.skipped, written, LogTail)
	}
	if last := fmt.Sprintf("%06d", written/len(line)-1); !strings.HasPrefix(
		lines[len(lines)-1].Text,
		last,
	) {
		t.Errorf("the last line kept is not the last written, %s", last)
	}
}

func TestLogTailBounds(t *testing.T) {
	t.Run("a line with no newline is cut at LogTail", func(t *testing.T) {
		var lt lineTail
		long := strings.Repeat("y", LogTail*5/2)
		for chunk := range pieces(long, 32<<10) {
			_, _ = lt.Write([]byte(chunk))
		}
		lines := lt.done()
		if len(lines) != 1 || len(lines[0].Text) != LogTail/2 || lt.skipped != 2*(LogTail+1) {
			t.Errorf(
				"got %d lines (last %d bytes), skipped %d; want the last %d bytes, 2 cut lines skipped",
				len(lines),
				len(lines[len(lines)-1].Text),
				lt.skipped,
				LogTail/2,
			)
		}
	})
	t.Run("a flood of empty lines keeps about LogTail of memory", func(t *testing.T) {
		var lt lineTail
		written := 2 * LogTail
		_, _ = lt.Write([]byte(strings.Repeat("\n", written)))
		lines := lt.done()
		held := len(lines) * int(unsafe.Sizeof(Line{})) // an empty line's Text holds no bytes
		if held > LogTail || len(lines)+lt.skipped != written {
			t.Errorf("kept %d empty lines in %d bytes, skipped %d of %d bytes; "+
				"want at most %d bytes kept and none lost", len(lines), held, lt.skipped, written,
				LogTail)
		}
	})
	t.Run("a line keeps the time of its first byte", func(t *testing.T) {
		var lt lineTail
		before := time.Now()
		_, _ = lt.Write([]byte("a"))
		after := time.Now()
		time.Sleep(5 * time.Millisecond)
		_, _ = lt.Write([]byte("b\nc"))
		lines := lt.done()
		if len(lines) != 2 || lines[0].Text != "ab" || lines[0].At.Before(before) ||
			lines[0].At.After(after) {
			t.Errorf(
				"lines = %+v, want ab first at its first write between %v and %v",
				lines,
				before,
				after,
			)
		}
	})
}

// pieces yields s in pieces of n bytes.
func pieces(s string, n int) func(func(string) bool) {
	return func(yield func(string) bool) {
		for len(s) > 0 {
			k := min(n, len(s))
			if !yield(s[:k]) {
				return
			}
			s = s[k:]
		}
	}
}

func lineTexts(lines []Line) string {
	texts := make([]string, len(lines))
	for i, l := range lines {
		texts[i] = l.Text
	}
	return strings.Join(texts, "|")
}
