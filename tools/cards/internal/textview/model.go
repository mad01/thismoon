// Package textview is the Bubble Tea model for a board's text panel: the
// whole output of one run of a command, as input.TextMsg carries it, shown
// as plain text that scrolls. A new TextMsg replaces the text and scrolls to
// the top. The screen is the text rows and one footer row with the rows in
// view, a note when the text was cut at maxLines lines, and the run's error.
//
// Each line is sanitized (docs/adr/0046), its tabs become spaces up to the
// next tab stop, and it wraps to the pane width at a space where it can. No
// color passes through in this version: an ANSI escape sequence in the
// output shows as text, with a space for its escape character.
//
// The model does no I/O and returns no command: the board owns Ctrl+C.
// The scroll keys move the text and every other key is ignored.
package textview

import (
	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/frame"
	"github.com/mad01/thismoon/tools/cards/internal/input"
	"github.com/mad01/thismoon/tools/cards/internal/protocol"
	"github.com/mad01/thismoon/tools/cards/internal/render"
)

// Model is the text panel's state. Construct with New.
type Model struct {
	// cells counts cells the way the renderer does; see render.Cells.
	cells render.Cells
	text  text
	// received is set once a TextMsg has arrived.
	received bool
	// fail is the last run's error, sanitized, or "" when it did not fail.
	fail   string
	width  int
	height int
	// lay is text laid out for the width; Update keeps it current.
	lay layout
	// top is the first row on screen.
	top int
}

// New returns a Model with no text, waiting for its first WindowSizeMsg.
func New() *Model { return &Model{} }

// Init starts nothing: the text arrives as input.TextMsg through the
// program.
func (m *Model) Init() tea.Cmd { return nil }

// Update applies one message and returns the model. It never returns a
// command: the board owns Ctrl+C, and the panel has nothing to start.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.relayout()
	case tea.ModeReportMsg:
		m.cells = m.cells.Report(msg.Mode, msg.Value)
		m.relayout()
	case input.TextMsg:
		m.show(msg)
	case tea.KeyPressMsg:
		m.scroll(msg.Keystroke())
	}
	return m, nil
}

// show replaces the text with msg's and scrolls to the top. The error is
// kept, or cleared when msg has none.
func (m *Model) show(msg input.TextMsg) {
	m.text = split(msg.Text)
	m.received = true
	m.fail = ""
	if msg.Err != nil {
		// An error can quote the command's output (docs/adr/0046).
		m.fail = protocol.Sanitize(msg.Err.Error())
	}
	m.top = 0
	m.relayout()
}

// relayout lays the text out again for the width and the cells, keeping the
// line at the top of the screen there.
func (m *Model) relayout() {
	line := m.lay.lineAt(m.top)
	m.lay = lay(m.cells, m.text.lines, m.textWidth())
	top := 0
	if line < len(m.lay.starts) {
		top = m.lay.starts[line]
	}
	m.top = clampTop(top, len(m.lay.rows), m.page())
}

// scroll moves the screen for a scroll key: up and down by one row, pgup and
// pgdown by one page, home to the first row and end to the last page. Any
// other key changes nothing.
func (m *Model) scroll(key string) {
	top := m.top
	switch key {
	case "up":
		top--
	case "down":
		top++
	case "pgup":
		top -= m.page()
	case "pgdown":
		top += m.page()
	case "home":
		top = 0
	case "end":
		top = len(m.lay.rows)
	default:
		return
	}
	m.top = clampTop(top, len(m.lay.rows), m.page())
}

// textWidth returns the cells a row of text takes, after the frame indent.
func (m *Model) textWidth() int { return m.width - len(frame.Indent) }

// minHeightForTopRow is the lowest pane that keeps the empty top row: one
// row each for it, the body and the footer.
const minHeightForTopRow = 3

// topRows is the empty rows above the body: one, where the list and the
// feed draw their header, so the text of a board's text panel starts on
// the row of the first card beside it. A pane too short for it has none.
func (m *Model) topRows() int {
	if m.height < minHeightForTopRow {
		return 0
	}
	return 1
}

// bodyHeight is the screen rows between the top row and the footer.
func (m *Model) bodyHeight() int { return max(m.height-1-m.topRows(), 0) }

// page is the rows a page key moves and the end of the scroll range
// reserves: the body, and at least one row, so the footer of a pane too
// short for a body still names a row.
func (m *Model) page() int { return max(m.bodyHeight(), 1) }
