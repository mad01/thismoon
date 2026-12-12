package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	// LogTail is about how much memory the end of stderr a TryRecord keeps
	// may take: the newest lines within it, each counted as its text and
	// lineCost. A line with no newline in LogTail bytes is cut there, so one
	// line is never more.
	LogTail = 1 << 20
	// PipeWait bounds the wait for a step's stdout and stderr to close after
	// its process exits or is killed: a process it started may hold them.
	PipeWait = 5 * time.Second
)

// The environment a step gets on top of the service's own.
const (
	envRun   = "FLOWS_RUN"
	envStep  = "FLOWS_STEP"
	envTry   = "FLOWS_TRY"
	envRound = "FLOWS_ROUND" // set only in a repeat
)

// envDropped are the variables of the service's environment a step and
// its launcher do not get: srt-run reads both to widen a sandbox,
// SRT_RUN_ALLOW_DOMAINS by hosts and SRT_RUN_LABEL by another label's
// expansion layer.
var envDropped = []string{"SRT_RUN_ALLOW_DOMAINS", "SRT_RUN_LABEL"}

// envPath is the program between the launcher and a step's argv. srt-run
// puts the mise shims first on the PATH, a directory the sandbox cannot
// read; env gives the step the service's PATH back.
const envPath = "/usr/bin/env"

// Launch is how a run step of a sandboxed workflow starts: as
//
//	<Launcher> <Settings> /usr/bin/env PATH=<the service's PATH> <argv...>
//
// The launcher, srt-run, runs the rest under srt with the settings file,
// whose name less .json is the sandbox label. A workflow with sandbox =
// "off" runs its argv itself and uses no Launch.
type Launch struct {
	Launcher string // the absolute path of srt-run
	Settings string // the absolute path of the workflow's settings file
}

// sandbox says how the commands of one workflow start.
type sandbox struct {
	workflow string
	off      bool // sandbox = "off": the argv runs as it is
	launch   Launch
}

// wrap returns the command line that runs argv, with path as the PATH the
// step gets. It refuses, so that nothing runs outside the sandbox, a
// sandboxed workflow whose Launch is not two absolute paths, and a
// command env would read as a variable.
func (s sandbox) wrap(argv []string, path string) ([]string, error) {
	switch {
	case s.off:
		return argv, nil
	case !filepath.IsAbs(s.launch.Launcher) || !filepath.IsAbs(s.launch.Settings):
		return nil, fmt.Errorf("workflow %s is sandboxed, but flows has no launcher and "+
			"settings file for it; nothing ran", s.workflow)
	case strings.Contains(argv[0], "="):
		return nil, fmt.Errorf("the command %q holds an =, which %s would read as a variable; "+
			"nothing ran", argv[0], envPath)
	}
	return slices.Concat(
		[]string{s.launch.Launcher, s.launch.Settings, envPath, "PATH=" + path},
		argv,
	), nil
}

// TryLog keeps a record of each try of a run step that tries to start its
// command. Record is called once the command has ended (or failed to
// start), before the try returns,
// and tries of several runs may call it at once. It returns nothing: a
// record it cannot keep is its own concern and never fails the try.
type TryLog interface {
	Record(rec TryRecord)
}

// TryRecord is one try of a run step as a TryLog gets it: when it ran,
// how it ended and what it wrote on stderr. It holds nothing of the
// step's argv, env or stdin, any of which may hold a secret.
type TryRecord struct {
	Run  string // the run id
	Step string // the declared step's name, never a round's
	Try  int    // the number of the try, 1 for the first; per round in a repeat
	// Round is the round of a repeat the try belongs to, 1 for the first;
	// 0 for a step that does not repeat.
	Round int
	Start time.Time     // when the command started
	Took  time.Duration // from Start until the command ended
	// End is how the command ended: "exit code 0", "timed out after 30m0s",
	// "stopped before it finished", a signal, or why it did not start.
	End    string
	Stderr []Line // the newest lines of stderr, about LogTail bytes
	// Skipped is about the bytes of stderr before Stderr that were not
	// kept: each line counts one byte for its newline, a cut one too.
	Skipped int
}

// Line is one line a command wrote on stderr, less its newline.
type Line struct {
	At   time.Time // when its first byte came
	Text string
}

// command is one try of a run step.
type command struct {
	run     string // the run id
	step    config.Step
	try     int    // the number of this try, 1 for the first; per round in a repeat
	round   int    // the round of a repeat, 1 for the first; 0 outside one
	stdin   []byte // the state document
	log     TryLog // gets the record of the try; nil keeps none
	sandbox sandbox
}

// runCommand runs one try of a run step and returns its result. The step
// contract:
//
//   - The argv runs with no shell, in its own process group, in the home
//     directory. A leading ~ in any element is the home directory.
//   - A sandboxed workflow's argv runs through its Launch, which stays in
//     that process group; one with sandbox = "off" runs it as it is. A
//     sandboxed workflow with no Launch fails the step for good, and so
//     does a command that holds an =: nothing runs.
//   - stdin is the state document; the env is the service's own less
//     envDropped, plus FLOWS_RUN, FLOWS_STEP (the declared step's name)
//     and FLOWS_TRY, the number of the try (1 for the first), and in a
//     repeat FLOWS_ROUND, the number of the round (1 for the first), whose
//     tries FLOWS_TRY counts. The PATH is the service's, under the sandbox
//     too.
//   - Exit 0: stdout is the result. Valid JSON stays JSON; anything else is
//     a JSON string, less one trailing newline. Over MaxResult fails the
//     step for good, with no try left: another try would repeat the
//     command's side effects to the same end.
//   - Any other exit, a failure to start, or the step's timeout fails the
//     try with an error that holds the exit code and the tail of stderr.
//   - When ctx ends or the timeout passes, the whole process group is
//     killed. An error returned once ctx has ended is no failed try: the
//     engine leaves the run running and runs the step again.
//   - Each try that tries to start the command, whether it starts or not,
//     goes to c.log as a TryRecord before runCommand returns.
func runCommand(ctx context.Context, c command) (json.RawMessage, error) {
	if len(c.step.Run) == 0 {
		return nil, workflow.Fatal(errors.New("the step has no command"))
	}
	tryCtx, cancel := tryContext(ctx, c.step.Timeout)
	defer cancel()
	cmd, err := c.cmd(tryCtx)
	if err != nil {
		return nil, workflow.Fatal(err)
	}

	var stdout capped
	var stderr tail
	var logged lineTail
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if c.log != nil {
		cmd.Stderr = io.MultiWriter(&stderr, &logged)
	}

	start := time.Now()
	runErr := cmd.Run()
	end := endText(ctx, tryCtx, c.step.Timeout, runErr)
	if c.log != nil {
		c.log.Record(TryRecord{
			Run: c.run, Step: c.step.Name, Try: c.try, Round: c.round,
			Start: start, Took: time.Since(start),
			End: end, Stderr: logged.done(), Skipped: logged.skipped,
		})
	}
	switch {
	case runErr == nil && stdout.over:
		return nil, workflow.Fatal(fmt.Errorf(
			"stdout is more than %d KB, the most a result may be", MaxResult>>10))
	case runErr == nil:
		return result(stdout.buf.Bytes()), nil
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s: %w", end, ctx.Err())
	default:
		return nil, fmt.Errorf("%s%s", end, stderr.text())
	}
}

// cmd returns the process of the try c as runCommand's contract has it,
// its output left to the caller: the step's argv with ~ expanded, wrapped
// by c's sandbox with the service's PATH, run in the home directory.
func (c command) cmd(ctx context.Context) (*exec.Cmd, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory: %w", err)
	}
	argv, err := c.sandbox.wrap(expandHome(c.step.Run, home), os.Getenv("PATH"))
	if err != nil {
		return nil, err
	}
	return newCmd(ctx, c, argv, home), nil
}

// probeName is the run id and the step name a probe's env holds.
const probeName = "probe"

// ProbeCmd returns the process that starts argv as a step of the
// sandboxed workflow named workflow starts under l, for a check that a
// launch works on this machine: the same command line, directory,
// process group and env as the first try of a step, with FLOWS_RUN and
// FLOWS_STEP set to probe. ctx ending kills its process group. Its output
// is left to the caller.
func ProbeCmd(ctx context.Context, workflow string, l Launch, argv []string) (*exec.Cmd, error) {
	if len(argv) == 0 {
		return nil, errors.New("the probe has no command")
	}
	c := command{
		run:     probeName,
		step:    config.Step{Name: probeName, Kind: config.StepRun, Run: argv},
		try:     1,
		sandbox: sandbox{workflow: workflow, launch: l},
	}
	return c.cmd(ctx)
}

// newCmd returns the command line argv of the try c, run in home with its
// output left to the caller.
func newCmd(ctx context.Context, c command, argv []string, home string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = home
	cmd.Stdin = bytes.NewReader(c.stdin)
	cmd.Env = stepEnv(os.Environ(), c, home)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process) }
	cmd.WaitDelay = PipeWait
	return cmd
}

// stepEnv returns the env of the try c: base less envDropped, with PWD set
// to home, since the service's own would name the directory it runs in,
// and the FLOWS_ variables. A FLOWS_ROUND in base goes too, so a step that
// does not repeat never sees one.
func stepEnv(base []string, c command, home string) []string {
	env := slices.DeleteFunc(slices.Clone(base), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(envDropped, name) || name == envRound
	})
	env = append(env, "PWD="+home,
		envRun+"="+c.run, envStep+"="+c.step.Name, envTry+"="+strconv.Itoa(c.try))
	if c.round > 0 {
		env = append(env, envRound+"="+strconv.Itoa(c.round))
	}
	return env
}

// tryContext returns the context of one try: ctx, ended by the timeout
// when there is one.
func tryContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

// endText says how the command of a try with context tryCtx, under ctx,
// ended with runErr. A command that exited 0 succeeded, even when ctx
// ended as it did.
func endText(ctx, tryCtx context.Context, timeout time.Duration, runErr error) string {
	switch {
	case runErr == nil:
		return "exit code 0"
	case ctx.Err() != nil:
		return "stopped before it finished"
	case tryCtx.Err() != nil:
		return "timed out after " + timeout.String()
	default:
		return exitText(runErr)
	}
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

// lineCost is what lineTail counts for a line beside its text: its
// newline, and the Line that holds it (a time and a string header, 40
// bytes on a 64-bit Mac) with room to spare. So the memory the lines keep
// stays near LogTail however short they are: a flood of empty lines keeps
// about LogTail/lineCost of them, not one per byte.
const lineCost = 64

// lineTail keeps the newest lines written to it, within about LogTail
// bytes of memory, each with the time its first byte came. It counts each
// line as its text and lineCost, so a flood of empty lines is bounded too.
type lineTail struct {
	lines   []Line
	size    int       // the text of lines plus lineCost for each
	part    []byte    // the start of a line whose newline has not come
	partAt  time.Time // when part's first byte came
	skipped int       // the bytes of the lines dropped from the front, each with its newline
}

func (t *lineTail) Write(p []byte) (int, error) {
	now, n := time.Now(), len(p)
	for len(p) > 0 {
		if len(t.part) == 0 {
			t.partAt = now
		}
		chunk := p[:min(len(p), LogTail-len(t.part))]
		if i := bytes.IndexByte(chunk, '\n'); i >= 0 {
			t.part = append(t.part, chunk[:i]...)
			t.endLine()
			p = p[i+1:]
			continue
		}
		t.part = append(t.part, chunk...)
		p = p[len(chunk):]
		if len(t.part) == LogTail {
			t.endLine()
		}
	}
	return n, nil
}

// endLine ends the line in part, then drops the oldest lines while the
// lines pass LogTail, keeping the newest.
func (t *lineTail) endLine() {
	t.lines = append(t.lines, Line{At: t.partAt, Text: string(t.part)})
	t.size += len(t.part) + lineCost
	t.part = t.part[:0]
	for t.size > LogTail && len(t.lines) > 1 {
		t.size -= len(t.lines[0].Text) + lineCost
		t.skipped += len(t.lines[0].Text) + 1
		t.lines = t.lines[1:]
	}
}

// done ends a last line that had no newline and returns the lines.
func (t *lineTail) done() []Line {
	if len(t.part) > 0 {
		t.endLine()
	}
	return t.lines
}
