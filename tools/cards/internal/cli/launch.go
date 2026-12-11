package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/board"
	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
	"github.com/mad01/thismoon/tools/cards/internal/listview"
	"github.com/mad01/thismoon/tools/cards/internal/source"
)

const (
	// idPlaceholder is what an event's argv list writes where the card's id
	// goes.
	idPlaceholder = "{id}"
	// shellName is $0 of an event's shell line, so the card's id is $1.
	shellName = "cards"
	// envID and envAction name the card's id and the emit action in the
	// environment of an event's command.
	envID     = "CARDS_ID"
	envAction = "CARDS_ACTION"
)

// launcher starts what a board starts for its cards: a card's own run
// action as list mode starts it, and the events of the board file in dir,
// the board file's folder.
type launcher struct {
	listview.ProcessStarter
	dir string
	// previews holds the runner of each text panel, by panel; see attach.
	previews [2]*source.Preview
}

// attach gives each text panel of cfg the runner of its command, sending
// to that panel through send. Call it before the program runs. The close
// it returns stops the runs and waits for them.
func (l *launcher) attach(cfg boardconfig.Config, send func(tea.Msg)) (closeAll func()) {
	for i, p := range cfg.Panels {
		if p.Input.Cursor != nil {
			l.previews[i] = source.NewPreview(func(msg tea.Msg) {
				send(board.PanelMsg{Panel: i, Msg: msg})
			})
		}
	}
	return func() {
		for _, p := range l.previews {
			if p != nil {
				p.Close()
			}
		}
	}
}

// Preview runs the command of ev for text panel panel, in place of the run
// still going for it, if any.
func (l *launcher) Preview(panel int, ev board.Event) {
	if p := l.previews[panel]; p != nil {
		p.Show(source.Request{Argv: eventArgv(ev), Env: eventEnv(ev), Dir: l.dir})
	}
}

// ClearPreview empties text panel panel and stops its run.
func (l *launcher) ClearPreview(panel int) {
	if p := l.previews[panel]; p != nil {
		p.Show(source.Request{})
	}
}

// Run starts the command of ev in a session of its own, so it outlives the
// board and never reads the terminal. Its output is discarded. A goroutine
// waits for it, which reaps it when it exits.
func (l *launcher) Run(ev board.Event) error {
	cmd := l.command(ev)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %q: %w", cmd.Args[0], err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// Popup returns the command of ev, not started and with no input or output
// set: the program gives it the terminal.
func (l *launcher) Popup(ev board.Event) *exec.Cmd { return l.command(ev) }

// command returns the command of ev, set to start in the board file's
// folder with the card's id and the action's name in its environment.
func (l *launcher) command(ev board.Event) *exec.Cmd {
	argv := eventArgv(ev)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = l.dir
	cmd.Env = append(os.Environ(), eventEnv(ev)...)
	return cmd
}

// eventEnv returns what ev adds to the environment of its command.
func eventEnv(ev board.Event) []string {
	return []string{envID + "=" + ev.ID, envAction + "=" + ev.Action}
}

// eventArgv returns the argv of ev with the card's id filled in. An argv
// list gets the id wherever an argument holds {id}. A shell line gets it as
// $1 and is never rewritten, so no card id is read as shell.
func eventArgv(ev board.Event) []string {
	if ev.Command.Line != "" {
		return append(ev.Command.Argv(), shellName, ev.ID)
	}
	argv := ev.Command.Argv()
	for i, arg := range argv {
		argv[i] = strings.ReplaceAll(arg, idPlaceholder, ev.ID)
	}
	return argv
}
