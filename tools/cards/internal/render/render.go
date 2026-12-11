// Package render turns protocol lines into styled terminal strings, for every
// cards mode. Colors are the 16 terminal colors, so the user's theme picks
// the shades, and dim is the faint attribute rather than a hue. Every width
// here is in terminal cells, counted by Cells the way the Bubble Tea
// renderer counts them: a wide rune counts as two, escape codes count as
// none, and a line cut to fit ends in Ellipsis.
//
// A CardStyle sets each card apart from the next, the same way in every
// mode, and says how many rows and cells that costs a mode's layout.
package render

import (
	"image/color"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mad01/thismoon/tools/cards/internal/protocol"
)

// Ellipsis ends a line that was cut to fit.
const Ellipsis = "…"

// hues maps each protocol color with a hue to its terminal color index.
// ColorDefault and ColorDim have none.
var hues = map[protocol.Color]color.Color{
	protocol.ColorRed:     lipgloss.Red,
	protocol.ColorGreen:   lipgloss.Green,
	protocol.ColorYellow:  lipgloss.Yellow,
	protocol.ColorBlue:    lipgloss.Blue,
	protocol.ColorMagenta: lipgloss.Magenta,
	protocol.ColorCyan:    lipgloss.Cyan,
	protocol.ColorWhite:   lipgloss.White,
}

// Cells counts and cuts text in terminal cells by one width method, which
// must be the one the Bubble Tea renderer uses: a row cut to fit by another
// method can be wider for the renderer, and then its tail, an Ellipsis or a
// grid column to its right, falls off the screen. The two methods differ on
// a ZWJ emoji sequence, which ansi.WcWidth counts code point by code point
// and ansi.GraphemeWidth as one wide cluster.
//
// The renderer starts on ansi.WcWidth and moves to ansi.GraphemeWidth when
// the terminal answers its query for Unicode core mode (2027); Report makes
// the same move. The zero Cells counts with ansi.WcWidth.
type Cells struct {
	Method ansi.Method
}

// Report returns the cells to count with once the terminal reports value
// for mode, as a tea.ModeReportMsg carries them. It switches to
// ansi.GraphemeWidth on the reports for mode 2027 that make Bubble Tea's
// renderer switch (set, reset or permanently set) and returns c unchanged
// for any other report.
func (c Cells) Report(mode ansi.Mode, value ansi.ModeSetting) Cells {
	if mode != ansi.ModeUnicodeCore {
		return c
	}
	switch value {
	case ansi.ModeSet, ansi.ModeReset, ansi.ModePermanentlySet:
		return Cells{Method: ansi.GraphemeWidth}
	}
	return c
}

// Width returns how many cells s takes; escape codes take none.
func (c Cells) Width(s string) int { return c.Method.StringWidth(s) }

// Line renders l as one row at most width cells wide. A span in ColorDefault
// takes tone; a span with a color of its own keeps it. A span with a link
// is a terminal hyperlink, and text the filter matched is underlined and
// bold. A line wider than width is cut and ends in Ellipsis.
func (c Cells) Line(l protocol.Line, tone protocol.Color, width int) string {
	var b strings.Builder
	for _, s := range l {
		if s.Color == protocol.ColorDefault {
			s.Color = tone
		}
		b.WriteString(paint(s))
	}
	return c.Cut(b.String(), width)
}

// Paint styles text in color c, bold when bold is set. ColorDefault leaves
// the color to the terminal; ColorDim makes the text faint.
func Paint(text string, c protocol.Color, bold bool) string {
	return paint(protocol.Span{Text: text, Color: c, Bold: bold})
}

// paint styles s's text: its color as Paint reads it, bold, the underline
// and bold of a filter hit, and its link as an Operating System Command 8
// (OSC 8) hyperlink, which a terminal without them shows as plain text.
func paint(s protocol.Span) string {
	if s.Text == "" {
		return ""
	}
	style := lipgloss.NewStyle().Bold(s.Bold || s.Hit)
	if s.Hit {
		style = style.Underline(true)
	}
	if s.Color == protocol.ColorDim {
		style = style.Faint(true)
	} else if hue, ok := hues[s.Color]; ok {
		style = style.Foreground(hue)
	}
	if s.Link != "" {
		style = style.Hyperlink(s.Link)
	}
	return style.Render(s.Text)
}

// Cut shortens s, which may hold escape codes, to at most width cells. A cut
// string ends in Ellipsis; a width of zero or less gives "".
func (c Cells) Cut(s string, width int) string {
	switch {
	case width <= 0:
		return ""
	case c.Width(s) <= width:
		return s
	}
	return c.truncate(s, width, Ellipsis)
}

// truncate cuts s, which must be wider than width cells and width at least
// zero, to the longest start of s that leaves room for tail, then adds tail.
func (c Cells) truncate(s string, width int, tail string) string {
	// ansi's Truncate returns s whole when it fits by grapheme width,
	// whatever method it was given, so a string wider only by wcwidth would
	// stay uncut. Spaces past the end make s too wide by either method; the
	// cut falls inside s, so none of them is kept.
	return c.Method.Truncate(s+strings.Repeat(" ", width+1), width, tail)
}

// Pad fills s with spaces on the right to width cells. A string already that
// wide or wider comes back unchanged.
func (c Cells) Pad(s string, width int) string {
	if gap := width - c.Width(s); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
}

// Bold returns a copy of l with every span bold.
func Bold(l protocol.Line) protocol.Line {
	out := make(protocol.Line, len(l))
	for i, s := range l {
		s.Bold = true
		out[i] = s
	}
	return out
}

// Plain reports whether l carries no styling of its own: no span has a
// color or is bold.
func Plain(l protocol.Line) bool {
	for _, s := range l {
		if s.Color != protocol.ColorDefault || s.Bold {
			return false
		}
	}
	return true
}

// Mark returns lines with Hit set on the text at hits: rising byte offsets
// into the lines' texts joined with single spaces, as protocol.Card.Text
// joins them, each the start of a rune. A span that holds hits is split, and
// its parts keep its style. With no hits, lines comes back as it is. Mark
// never changes lines.
func Mark(lines []protocol.Line, hits []int) []protocol.Line {
	if len(hits) == 0 {
		return lines
	}
	out := make([]protocol.Line, len(lines))
	base := 0
	for i, l := range lines {
		out[i], base = markLine(l, hits, base), base+len(lineText(l))+1
	}
	return out
}

// markLine returns l, whose text starts at byte base of the joined text,
// with each span split where a run of hits starts or ends.
func markLine(l protocol.Line, hits []int, base int) protocol.Line {
	out := make(protocol.Line, 0, len(l))
	for _, s := range l {
		text, start := s.Text, 0
		for i := range text {
			_, hit := slices.BinarySearch(hits, base+i)
			if hit == s.Hit {
				continue
			}
			if i > start {
				s.Text = text[start:i]
				out = append(out, s)
			}
			s.Hit, start = hit, i
		}
		if start < len(text) {
			s.Text = text[start:]
			out = append(out, s)
		}
		s.Hit = false
		base += len(text)
	}
	return out
}
