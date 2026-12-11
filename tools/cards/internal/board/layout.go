package board

import "github.com/mad01/thismoon/tools/cards/internal/boardconfig"

// size is a width and a height in cells.
type size struct{ w, h int }

// outer returns the part of the screen each panel gets, frame included.
// Side by side, the panels share the width less the gap between them and
// each gets the full height above the hint. Stacked, they share that height
// and each gets the full width. The first panel takes its share in percent,
// rounded down, and the second the rest.
func (m *Model) outer() [2]size {
	body := max(m.height-hintRows, 0)
	if m.split == boardconfig.Rows {
		h := body * m.first / 100
		return [2]size{{m.width, h}, {m.width, body - h}}
	}
	across := max(m.width-columnGap, 0)
	w := across * m.first / 100
	return [2]size{{w, body}, {across - w, body}}
}

// inside returns what is left of s within frame f, never less than zero.
func (s size) inside(f framing) size {
	return size{max(s.w-2*f.side, 0), max(s.h-f.top-f.bottom, 0)}
}

// framing is the rows and columns a border takes around a panel, and the
// runes it is drawn with.
type framing struct {
	top, bottom, side int
	runes             runes
}

type runes struct {
	line, side                                 string
	topLeft, topRight, bottomLeft, bottomRight string
}

// frameOf returns the framing of border b. A panel with no border still
// takes one row at the top, for its title.
func frameOf(b boardconfig.Border) framing {
	switch b {
	case boardconfig.BorderLine:
		return framing{1, 1, 1, runes{"─", "│", "┌", "┐", "└", "┘"}}
	case boardconfig.BorderRounded:
		return framing{1, 1, 1, runes{"─", "│", "╭", "╮", "╰", "╯"}}
	default:
		return framing{top: 1}
	}
}
