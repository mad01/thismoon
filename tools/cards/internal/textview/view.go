package textview

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/frame"
	"github.com/mad01/thismoon/tools/cards/internal/protocol"
	"github.com/mad01/thismoon/tools/cards/internal/render"
)

// gap separates two parts of the footer, as in frame.Footer.
const gap = "  "

// View draws the screen in the alternate screen buffer.
func (m *Model) View() tea.View {
	v := tea.NewView(m.screen())
	v.AltScreen = true
	return v
}

// screen draws the empty top row, the body and the footer, exactly height
// rows, every row cut to the pane width. It is empty until the first
// WindowSizeMsg.
func (m *Model) screen() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	rows := make([]string, m.topRows(), m.height)
	rows = append(append(rows, m.body()...), m.footerRow())
	for i, r := range rows {
		rows[i] = m.cells.Cut(r, m.width)
	}
	return strings.Join(rows, "\n")
}

// body draws exactly bodyHeight rows: the text rows from the top row on,
// after the frame indent, then blank rows when the text does not fill the
// screen. With no text and no error, its first row is a dim hint instead.
func (m *Model) body() []string {
	height := m.bodyHeight()
	rows := make([]string, 0, height)
	if len(m.lay.rows) == 0 && m.fail == "" {
		rows = append(rows, m.hint())
	}
	for _, r := range m.lay.rows[m.top:min(m.top+height, len(m.lay.rows))] {
		rows = append(rows, frame.Indent+r)
	}
	rows = rows[:min(len(rows), height)]
	for len(rows) < height {
		rows = append(rows, "")
	}
	return rows
}

// hint draws the body row shown while there is no text: waiting until the
// first run's output arrives, and no output after a run that wrote none.
func (m *Model) hint() string {
	text := "waiting for output"
	if m.received {
		text = "no output"
	}
	return frame.Indent + render.Paint(text, protocol.ColorDim, false)
}

// footerRow draws the footer: the rows in view and the row count, as in
// "1-20/120", once there is a row; that lines were cut, in yellow; and the
// run's error, in red as the other modes draw an error.
func (m *Model) footerRow() string {
	var parts []string
	if n := len(m.lay.rows); n > 0 {
		parts = append(parts, fmt.Sprintf("%d-%d/%d", m.top+1, min(m.top+m.page(), n), n))
	}
	if m.text.cut {
		cut := fmt.Sprintf("cut after %d lines", maxLines)
		parts = append(parts, render.Paint(cut, protocol.ColorYellow, false))
	}
	if m.fail != "" {
		parts = append(parts, render.Paint(m.fail, protocol.ColorRed, false))
	}
	return frame.Indent + strings.Join(parts, gap)
}
