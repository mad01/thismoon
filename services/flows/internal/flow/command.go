package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

// The caps on one try of a run step.
const (
	// MaxResult is the most a step may print on stdout: its result.
	MaxResult = 64 << 10
	// StderrTail is how much of the end of stderr a failed try's error
	// keeps.
	StderrTail = 2 << 10
	// PipeWait bounds the wait for a step's stdout and stderr to close after
	// its process exits or is killed: a process it started may hold them.
	PipeWait = 5 * time.Second
)

// The environment a step gets on top of the service's own.
const (
	envRun  = "FLOWS_RUN"
	envStep = "FLOWS_STEP"
	envTry  = "FLOWS_TRY"
)

// command is one try of a run step.
type command struct {
	run   string // the run id
	step  config.Step
	try   int    // the number of this try, 1 for the first
	stdin []byte // the state document
}

// runCommand runs one try of a run step and returns its result. The step
// contract:
//
//   - The argv runs with no shell, in its own process group, in the home
//     directory. A leading ~ in any element is the home directory.
//   - stdin is the state document; the env is the service's own plus
//     FLOWS_RUN, FLOWS_STEP and FLOWS_TRY, the number of the try (1 for the
//     first).
//   - Exit 0: stdout is the result. Valid JSON stays JSON; anything else is
//     a JSON string, less one trailing newline. Over MaxResult fails the
//     step for good, with no try left: another try would repeat the
//     command's side effects to the same end.
//   - Any other exit, a failure to start, or the step's timeout fails the
//     try with an error that holds the exit code and the tail of stderr.
//   - When ctx ends or the timeout passes, the whole process group is
//     killed. An error returned once ctx has ended is no failed try: the
//     engine leaves the run running and runs the step again.
func runCommand(ctx context.Context, c command) (json.RawMessage, error) {
	if len(c.step.Run) == 0 {
		return nil, workflow.Fatal(errors.New("the step has no command"))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, workflow.Fatal(fmt.Errorf("find the home directory: %w", err))
	}
	argv := expandHome(c.step.Run, home)
	tryCtx, cancel := tryContext(ctx, c.step.Timeout)
	defer cancel()

	var stdout capped
	var stderr tail
	cmd := exec.CommandContext(tryCtx, argv[0], argv[1:]...)
	cmd.Dir = home
	cmd.Stdin = bytes.NewReader(c.stdin)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// PWD follows Dir: the service's own would name the directory it runs in.
	cmd.Env = append(os.Environ(), "PWD="+home,
		envRun+"="+c.run, envStep+"="+c.step.Name, envTry+"="+strconv.Itoa(c.try))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process) }
	cmd.WaitDelay = PipeWait

	runErr := cmd.Run()
	switch {
	case runErr == nil && stdout.over:
		return nil, workflow.Fatal(fmt.Errorf(
			"stdout is more than %d KB, the most a result may be", MaxResult>>10))
	case runErr == nil:
		return result(stdout.buf.Bytes()), nil
	case ctx.Err() != nil:
		return nil, fmt.Errorf("stopped before it finished: %w", ctx.Err())
	case tryCtx.Err() != nil:
		return nil, fmt.Errorf("timed out after %s%s", c.step.Timeout, stderr.text())
	default:
		return nil, fmt.Errorf("%s%s", exitText(runErr), stderr.text())
	}
}

// tryContext returns the context of one try: ctx, ended by the timeout
// when there is one.
func tryContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

// exitText says why a command that did not succeed ended.
func exitText(err error) string {
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return fmt.Sprintf("exit code %d", exit.ExitCode())
	case errors.As(err, &exit):
		return exit.String() // killed by a signal
	case errors.Is(err, exec.ErrWaitDelay):
		return fmt.Sprintf("exited, but a process it started held its output open for %s", PipeWait)
	default:
		return err.Error() // it did not start
	}
}

// result is the step result for stdout: JSON as it is, else a JSON string.
func result(stdout []byte) json.RawMessage {
	if json.Valid(stdout) {
		return stdout
	}
	text, _ := json.Marshal(strings.TrimSuffix(string(stdout), "\n")) // a string always encodes
	return text
}

// killGroup kills the process group p leads.
func killGroup(p *os.Process) error {
	err := syscall.Kill(-p.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// expandHome returns argv with a leading ~ in each element replaced by
// home.
func expandHome(argv []string, home string) []string {
	out := make([]string, len(argv))
	for i, arg := range argv {
		if arg == "~" || strings.HasPrefix(arg, "~/") {
			arg = home + arg[1:]
		}
		out[i] = arg
	}
	return out
}

// capped keeps the first MaxResult bytes written to it, and notes when
// more came. It takes and drops the rest, so the command never blocks.
type capped struct {
	buf  bytes.Buffer
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := MaxResult - c.buf.Len()
	if len(p) > room {
		c.over = true
		c.buf.Write(p[:max(room, 0)])
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}

// tail keeps the last StderrTail bytes written to it.
type tail struct {
	buf []byte
	cut bool // bytes before buf were dropped
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if extra := len(t.buf) - StderrTail; extra > 0 {
		t.buf = append(t.buf[:0:0], t.buf[extra:]...)
		t.cut = true
	}
	return len(p), nil
}

// text is the tail for an error message: empty, or "; stderr: ...".
func (t *tail) text() string {
	s := strings.TrimSpace(string(t.buf))
	if s == "" {
		return ""
	}
	if t.cut {
		s = "..." + s
	}
	return "; stderr: " + s
}
