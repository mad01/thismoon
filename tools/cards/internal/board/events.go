package board

import (
	"fmt"
	"os/exec"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
	"github.com/mad01/thismoon/tools/cards/internal/input"
	"github.com/mad01/thismoon/tools/cards/internal/listview"
)

// Event is one emit action on one card, matched to the command the board
// file gives that action under the panel's on key.
type Event struct {
	// Command is the command to start, as the board file wrote it.
	Command boardconfig.Command
	// Action is the emit action's name, and ID the card's id.
	Action string
	ID     string
}

// Launcher starts what a board starts for its cards. The board itself does
// no I/O: it hands each start to its Launcher.
type Launcher interface {
	// Starter starts a card's own run action.
	listview.Starter
	// Run starts the command of a run event without waiting for it.
	Run(ev Event) error
	// Popup returns the command of a popup event, not started. The board
	// has the program run it with the terminal handed over.
	Popup(ev Event) *exec.Cmd
}

// popupDoneMsg reports a popup that ended cleanly. Nothing reads it; the
// program draws the board again after any message.
type popupDoneMsg struct{}

// emitter is the listview.Emitter of one list panel. It turns an emit
// action into the event the panel's on key names.
type emitter struct {
	board *Model
	panel int
	on    map[string]boardconfig.Event
}

// Emit starts the run event that action names, or queues its popup for the
// board to open once the panel's update is done. An action the panel has no
// event for is an error, which the panel shows in its footer.
func (e *emitter) Emit(action, id string) error {
	spec, ok := e.on[action]
	if !ok {
		return fmt.Errorf("emit %s: the panel has no event of that name under on", action)
	}
	if spec.Run != nil {
		return e.board.launcher.Run(Event{Command: *spec.Run, Action: action, ID: id})
	}
	e.board.popups = append(e.board.popups, popup{
		panel: e.panel,
		event: Event{Command: *spec.Popup, Action: action, ID: id},
	})
	return nil
}

// popup is a popup event waiting to open, with the panel it came from.
type popup struct {
	panel int
	event Event
}

// openPopups returns the command that opens the queued popups one after
// the other, each with the terminal to itself, and empties the queue. It is
// nil when none is queued. A popup that fails reports to its panel as an
// input.FailMsg, which the panel shows in its footer.
func (m *Model) openPopups() tea.Cmd {
	if len(m.popups) == 0 {
		return nil
	}
	cmds := make([]tea.Cmd, 0, len(m.popups))
	for _, p := range m.popups {
		cmds = append(cmds, tea.ExecProcess(m.launcher.Popup(p.event), popupResult(p)))
	}
	m.popups = nil
	return tea.Sequence(cmds...)
}

// popupResult returns the callback that turns the end of popup p into a
// message for the board.
func popupResult(p popup) tea.ExecCallback {
	return func(err error) tea.Msg {
		if err == nil {
			return popupDoneMsg{}
		}
		return PanelMsg{
			Panel: p.panel,
			Msg:   input.FailMsg{Err: fmt.Errorf("popup %s: %w", p.event.Action, err)},
		}
	}
}
