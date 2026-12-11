package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

// stopGrace is how long a stopped command's process group has between
// SIGTERM and SIGKILL, and how long Wait waits for the command's stderr to
// close once it has exited.
const stopGrace = time.Second

// stderrTailBytes bounds the stderr kept per command, for the line an error
// shows.
const stderrTailBytes = 512

// maxNameBytes bounds the command name an error shows, so the stderr line
// after it stays in sight.
const maxNameBytes = 60

// command is one argv to start.
type command struct {
	argv []string
	dir  string
	// env is added to this process's environment for the command. Nil
	// leaves the command this process's environment as it is.
	env []string
	// stdin, when set, is the command's standard input. It is closed in this
	// process once the command has started or failed to, so a write to its
	// other end fails once the command is gone. Nil means /dev/null.
	stdin *os.File
}

// process is a started command.
type process struct {
	cmd    *exec.Cmd
	stdout *os.File // the read end of the command's standard output
	stderr *stderrTail
}

// run starts c, passes the lines of its standard output to send as
// input.LineMsg and returns once c has exited: nil on a clean exit, else an
// error naming c that ends with the last line of its stderr. When ctx is
// done it stops c's process group.
func (c command) run(ctx context.Context, send func(tea.Msg)) error {
	name := commandName(c.argv)
	end, err := c.runReading(ctx, func(r io.Reader) error { return readLines(r, send) })
	if err != nil {
		return startError(name, err)
	}
	return exitError(name, end)
}

// startError says the command called name did not start, and why.
func startError(name string, err error) error {
	return fmt.Errorf("source: start %s: %w", name, err)
}

// exit is how a started command ended.
type exit struct {
	waitErr    error  // what Wait returned
	readErr    error  // why reading its standard output failed
	stderrLine string // the last line of its stderr with text in it
}

// runReading starts c, hands its standard output to read and returns how c
// ended once it has exited. The error is set only when c did not start.
// When ctx is done it stops c's process group.
func (c command) runReading(ctx context.Context, read func(io.Reader) error) (exit, error) {
	p, err := c.start()
	if err != nil {
		return exit{}, err
	}
	waited := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { p.stopOnDone(ctx, waited) })

	readErr := read(p.stdout)
	_ = p.stdout.Close()
	waitErr := p.cmd.Wait()
	close(waited)
	wg.Wait()
	return exit{waitErr: waitErr, readErr: readErr, stderrLine: p.stderr.lastLine()}, nil
}

// start starts c in a process group of its own, so a stop reaches every
// process it starts, with its standard output on a pipe.
func (c command) start() (*process, error) {
	if c.stdin != nil {
		defer c.stdin.Close()
	}
	stdout, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer w.Close() // the command holds its own copy

	cmd := exec.Command(c.argv[0], c.argv[1:]...)
	cmd.Dir = c.dir
	if c.env != nil {
		cmd.Env = append(os.Environ(), c.env...)
	}
	if c.stdin != nil {
		cmd.Stdin = c.stdin
	}
	stderr := &stderrTail{}
	cmd.Stdout, cmd.Stderr = w, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = stopGrace
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		return nil, err
	}
	return &process{cmd: cmd, stdout: stdout, stderr: stderr}, nil
}

// stopOnDone stops p's process group once ctx is done: SIGTERM, then after
// stopGrace SIGKILL and a close of stdout, which a process outside the
// group may still hold open. It returns once waited is closed, after the
// command was waited for, and sends no signal after that.
func (p *process) stopOnDone(ctx context.Context, waited <-chan struct{}) {
	select {
	case <-waited:
		return
	case <-ctx.Done():
	}
	pgid := p.cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	grace := time.NewTimer(stopGrace)
	defer grace.Stop()
	select {
	case <-waited:
		return
	case <-grace.C:
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	_ = p.stdout.Close()
}

// exitError says how the command called name ended, or returns nil for a
// clean exit.
func exitError(name string, end exit) error {
	if cause := end.failure(); cause != nil {
		return fmt.Errorf("source: %s: %w", name, cause)
	}
	if end.readErr != nil {
		return fmt.Errorf("source: read %s: %w", name, end.readErr)
	}
	return nil
}

// failure is why the command exited with a failure: the Wait error, then
// the last line of its stderr when it wrote one. It is nil for a clean exit.
func (e exit) failure() error {
	// ErrWaitDelay means the command exited cleanly and something it left
	// running held its stderr open: only the stderr tail is lost.
	if e.waitErr == nil || errors.Is(e.waitErr, exec.ErrWaitDelay) {
		return nil
	}
	if e.stderrLine == "" {
		return e.waitErr
	}
	return fmt.Errorf("%w: %s", e.waitErr, e.stderrLine)
}

// commandName names argv in an error: its words joined by spaces, a word
// that is empty or holds white space quoted, cut to maxNameBytes.
func commandName(argv []string) string {
	words := make([]string, len(argv))
	for i, word := range argv {
		if word == "" || strings.ContainsFunc(word, unicode.IsSpace) {
			word = strconv.Quote(word)
		}
		words[i] = word
	}
	name := strings.Join(words, " ")
	if len(name) <= maxNameBytes {
		return name
	}
	cut := maxNameBytes
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut] + "..."
}

// stderrTail keeps the last stderrTailBytes a command writes to its stderr.
// exec copies into it from one goroutine and Wait returns after that copy
// ends, so reading it after Wait needs no lock.
type stderrTail struct {
	buf []byte
}

// Write keeps the end of what was written so far. It never fails.
func (s *stderrTail) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > stderrTailBytes {
		p = p[len(p)-stderrTailBytes:]
	}
	s.buf = append(s.buf, p...)
	if over := len(s.buf) - stderrTailBytes; over > 0 {
		s.buf = append(s.buf[:0], s.buf[over:]...)
	}
	return n, nil
}

// lastLine returns the last line with text in it, trimmed. Of a line longer
// than the tail it keeps the end.
func (s *stderrTail) lastLine() string {
	text := strings.TrimSpace(strings.ToValidUTF8(string(s.buf), ""))
	return strings.TrimSpace(text[strings.LastIndexByte(text, '\n')+1:])
}
