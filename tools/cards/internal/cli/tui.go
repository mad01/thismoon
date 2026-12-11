package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/mad01/thismoon/tools/cards/internal/input"
)

// ttyPath is the controlling terminal. Stdin is the card stream, so every
// mode reads keys from this terminal and draws on it.
const ttyPath = "/dev/tty"

// checkPipe returns a usage error when stdin is a terminal; mode names the
// command in the message.
func checkPipe(stdin io.Reader, mode string) error {
	if isTerminal(stdin) {
		return fmt.Errorf("%w: stdin is a terminal; pipe card messages in: producer | cards %s",
			ErrUsage, mode)
	}
	return nil
}

// runTUI shows model on the terminal, feeding it the lines of stdin, until
// the user quits. It returns ErrCanceled when Ctrl+C or an interrupt signal
// ended it.
func runTUI(stdin io.Reader, model tea.Model) error {
	return runProgram(model, func(send func(tea.Msg)) (stop func()) {
		// Read returns at the end of stdin; when the user quits first, the
		// process exits with it still blocked on the pipe.
		go input.Read(stdin, send)
		return func() {}
	})
}

// runProgram shows model on the terminal until the user quits. feed starts
// whatever sends the model its input, and the stop it returns runs once the
// program has ended. It returns ErrCanceled when Ctrl+C or an interrupt
// signal ended the program.
func runProgram(model tea.Model, feed func(send func(tea.Msg)) (stop func())) error {
	tty, err := os.OpenFile(ttyPath, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open terminal: %w", err)
	}
	defer tty.Close()

	p := tea.NewProgram(model, tea.WithInput(tty), tea.WithOutput(tty))
	stop := feed(p.Send)
	defer stop()
	if _, err = p.Run(); errors.Is(err, tea.ErrInterrupted) {
		return ErrCanceled
	}
	return err
}

// isTerminal reports whether r is a terminal rather than a pipe or a file.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
