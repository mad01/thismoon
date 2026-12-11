// Package board is the Bubble Tea model for board mode: two panels in one
// split, each a list or a feed with its own input, filter and cursor. The
// panels are the models of list mode and feed mode as they are; the board
// gives each its part of the screen, draws a title and a frame around it,
// and sends keys to the one panel that has the focus. Tab moves the focus.
// A third kind of panel, a text panel, shows the output of a command for
// the card under the other panel's cursor.
//
// The board does no I/O of its own. A panel's input arrives as a PanelMsg
// that wraps what input.Read sends, so two inputs stay apart. Only the board
// ends the program: Ctrl+C interrupts, which the command reports as a
// cancel, and a command a panel returns is dropped.
//
// An emit action on a card names an event under the panel's on key in the
// board file. The board hands a run event to its Launcher at once, and has
// the program open a popup event with the terminal handed over, one popup
// at a time; the board draws again when it ends.
//
// Every width is counted by render.Cells, the way the Bubble Tea renderer
// counts it, and the board cuts and pads each panel row itself. Lip Gloss
// joins and borders measure by grapheme cluster whatever the terminal
// does, so a row with an emoji sequence could push the next panel off its
// column.
package board

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
	"github.com/mad01/thismoon/tools/cards/internal/feedview"
	"github.com/mad01/thismoon/tools/cards/internal/frame"
	"github.com/mad01/thismoon/tools/cards/internal/listview"
	"github.com/mad01/thismoon/tools/cards/internal/protocol"
	"github.com/mad01/thismoon/tools/cards/internal/render"
	"github.com/mad01/thismoon/tools/cards/internal/textview"
)

// PanelMsg carries a message for one panel: an input.LineMsg, an
// input.FailMsg or an input.EndMsg from that panel's input, or an
// input.TextMsg for a text panel. Panel indexes the board file's
// layout, 0 or 1.
type PanelMsg struct {
	Panel int
	Msg   tea.Msg
}

const (
	// columnGap is the blank space between two panels side by side.
	columnGap = 1
	// hintRows is the rows the title and the key hint take under the panels.
	hintRows = 1
	// hint names the keys the board itself takes.
	hint = "tab next panel  ctrl+c quit"
)

// panel is one half of the board: a list or feed model and its frame.
type panel struct {
	title  string
	border boardconfig.Border
	model  tea.Model
	// preview is set on a list panel a text panel follows; see follow.
	preview *preview
}

// Model is the board-mode state. Construct with New.
type Model struct {
	title  string
	split  boardconfig.Split
	first  int
	panels [2]panel
	// focus indexes the panel that takes keys and pastes.
	focus int
	// cells counts cells the way the renderer does; see render.Cells.
	cells  render.Cells
	width  int
	height int
	// launcher starts run actions and events.
	launcher Launcher
	// popups are the popup events the last update queued; see openPopups.
	popups []popup
}

// New returns the board cfg describes, with no cards, the focus on the first
// panel, waiting for its first WindowSizeMsg. launcher starts the run
// actions and the events of the list panels.
func New(cfg boardconfig.Config, launcher Launcher) *Model {
	m := &Model{title: cfg.Title, split: cfg.Split, first: cfg.First, launcher: launcher}
	for i, p := range cfg.Panels {
		m.panels[i] = panel{title: p.Title, border: p.Style.Border, model: m.newView(i, p)}
	}
	for i, p := range cfg.Panels {
		if c := p.Input.Cursor; c != nil {
			m.panels[c.Panel].preview = &preview{panel: i, command: *p.Input.Run}
		}
	}
	return m
}

// newView returns the list, feed or text model panel i asks for with p. A
// list panel always gets an emitter, so an emit action with no event says
// so.
func (m *Model) newView(i int, p boardconfig.Panel) tea.Model {
	if p.Show == boardconfig.ShowText {
		return textview.New()
	}
	if p.Show == boardconfig.ShowFeed {
		return feedview.New(feedview.Config{
			Max:      p.Max,
			Style:    p.Style.Card,
			Newest:   p.Style.Newest,
			WrapLast: p.Style.WrapLast,
			Clock:    p.Style.Clock,
		})
	}
	return listview.New(listview.Config{
		Starter:  m.launcher,
		Emitter:  &emitter{board: m, panel: i, on: p.On},
		Style:    p.Style.Card,
		Newest:   p.Style.Newest,
		WrapLast: p.Style.WrapLast,
		Rank:     p.Style.Rank,
	})
}

// Init starts nothing: input arrives as PanelMsg through the program.
func (m *Model) Init() tea.Cmd { return nil }

// Update applies one message and returns the model, with tea.Interrupt on
// Ctrl+C and else the command that opens the popups the message asked for.
// A key or a paste goes to the panel with the focus, a PanelMsg to its
// panel, and a mode report to both.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.resize()
	case tea.ModeReportMsg:
		m.cells = m.cells.Report(msg.Mode, msg.Value)
		m.send(0, msg)
		m.send(1, msg)
	case tea.KeyPressMsg:
		switch msg.Keystroke() {
		case "ctrl+c":
			return m, tea.Interrupt
		case "tab", "shift+tab":
			m.focus = 1 - m.focus
		default:
			m.send(m.focus, msg)
		}
	case tea.PasteMsg:
		m.send(m.focus, msg)
	case PanelMsg:
		if msg.Panel >= 0 && msg.Panel < len(m.panels) {
			m.send(msg.Panel, msg.Msg)
		}
	}
	return m, m.openPopups()
}

// send applies msg to panel i, then has the text panel that follows it
// show the card now under its cursor. The command the panel returns is
// dropped: a panel never ends the board.
func (m *Model) send(i int, msg tea.Msg) {
	m.panels[i].model, _ = m.panels[i].model.Update(msg)
	m.follow(i)
}

// resize tells each panel the size of its part of the screen, frame left
// out.
func (m *Model) resize() {
	for i, o := range m.outer() {
		in := o.inside(frameOf(m.panels[i].border))
		m.send(i, tea.WindowSizeMsg{Width: in.w, Height: in.h})
	}
}

// View draws the screen in the alternate screen buffer. The board's title
// is drawn in the last row and not set as the window title: with
// tea.View.WindowTitle set, Bubble Tea 2.1.2 drew nothing and left the
// terminal out of raw mode when run in a pseudo terminal.
func (m *Model) View() tea.View {
	v := tea.NewView(m.screen())
	v.AltScreen = true
	return v
}

// screen draws the two panels and under them the last row, with the
// board's title and the key hint, every row cut to the pane width. It is
// empty until the first WindowSizeMsg.
func (m *Model) screen() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	outer := m.outer()
	a, b := m.draw(0, outer[0]), m.draw(1, outer[1])
	rows := make([]string, 0, m.height)
	if m.split == boardconfig.Rows {
		rows = append(append(rows, a...), b...)
	} else {
		for y := range a {
			rows = append(rows, a[y]+strings.Repeat(" ", columnGap)+b[y])
		}
	}
	rows = append(rows, m.last())
	rows = rows[:min(len(rows), m.height)]
	for i, r := range rows {
		rows[i] = m.cells.Cut(r, m.width)
	}
	return strings.Join(rows, "\n")
}

// last draws the row under the panels: the board's title in bold when it
// has one, then the keys the board itself takes.
func (m *Model) last() string {
	keys := render.Paint(hint, protocol.ColorDim, false)
	if m.title == "" {
		return frame.Indent + keys
	}
	return frame.Indent + render.Paint(m.title, protocol.ColorDefault, true) + "  " + keys
}

// draw returns panel i in a part of the screen of size o, frame included:
// exactly o.h rows, each exactly o.w cells wide. The frame and the title
// are cyan on the panel with the focus and dim on the other.
func (m *Model) draw(i int, o size) []string {
	p := m.panels[i]
	f := frameOf(p.border)
	in := o.inside(f)
	edge := protocol.ColorDim
	if i == m.focus {
		edge = protocol.ColorCyan
	}
	side := ""
	if f.side > 0 {
		side = render.Paint(f.runes.side, edge, false)
	}
	content := strings.Split(p.model.View().Content, "\n")
	rows := make([]string, 0, o.h)
	rows = append(rows, m.top(p.title, f, o.w, edge))
	for y := range in.h {
		row := ""
		if y < len(content) {
			row = content[y]
		}
		rows = append(rows, side+m.cells.Pad(m.cells.Cut(row, in.w), in.w)+side)
	}
	if f.bottom > 0 {
		rows = append(rows, m.rule(f.runes.bottomLeft, "", f.runes.bottomRight, f, o.w, edge))
	}
	for len(rows) < o.h {
		rows = append(rows, "")
	}
	rows = rows[:o.h]
	for y, r := range rows {
		rows[y] = m.cells.Pad(m.cells.Cut(r, o.w), o.w)
	}
	return rows
}

// top draws a panel's first row, width cells wide: the title in the top
// edge of its frame, or the title alone, at the indent of the rows under
// it, when the panel has no frame.
func (m *Model) top(title string, f framing, width int, edge protocol.Color) string {
	if f.side == 0 {
		return frame.Indent + render.Paint(m.cells.Cut(title, width-len(frame.Indent)), edge, true)
	}
	return m.rule(f.runes.topLeft, title, f.runes.topRight, f, width, edge)
}

// rule draws one horizontal edge of a frame, width cells wide: left, the
// line with title set into it when there is one, and right. A title too
// wide for the edge is cut.
func (m *Model) rule(left, title, right string, f framing, width int, edge protocol.Color) string {
	room := width - m.cells.Width(left) - m.cells.Width(right)
	if room < 0 {
		return ""
	}
	line := f.runes.line
	// The title sits one line rune in, with a space on each side.
	const around = 2
	if title == "" || room < m.cells.Width(line)+around+1 {
		return render.Paint(left+strings.Repeat(line, room)+right, edge, false)
	}
	title = m.cells.Cut(title, room-m.cells.Width(line)-around)
	rest := room - m.cells.Width(line) - around - m.cells.Width(title)
	return render.Paint(left+line+" ", edge, false) +
		render.Paint(title, edge, true) +
		render.Paint(" "+strings.Repeat(line, rest)+right, edge, false)
}
