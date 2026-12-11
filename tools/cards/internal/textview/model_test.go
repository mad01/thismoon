package textview

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mad01/thismoon/tools/cards/internal/frame"
	"github.com/mad01/thismoon/tools/cards/internal/input"
)

var (
	keyUp     = tea.KeyPressMsg{Code: tea.KeyUp}
	keyDown   = tea.KeyPressMsg{Code: tea.KeyDown}
	keyPgUp   = tea.KeyPressMsg{Code: tea.KeyPgUp}
	keyPgDown = tea.KeyPressMsg{Code: tea.KeyPgDown}
	keyHome   = tea.KeyPressMsg{Code: tea.KeyHome}
	keyEnd    = tea.KeyPressMsg{Code: tea.KeyEnd}
	keyCtrlC  = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	scrollKey = []tea.KeyPressMsg{keyUp, keyDown, keyPgUp, keyPgDown, keyHome, keyEnd}
)

// reports are the mode reports that leave each width method on: the zero
// report is about no mode, so wcwidth stays.
var reports = []tea.ModeReportMsg{{}, {Mode: ansi.ModeUnicodeCore, Value: ansi.ModeSet}}

// newModel returns a model sized width by height.
// topRow is the empty row a pane of three rows or more keeps above its
// body.
const topRow = 1

// newModel returns a model sized width cells by rows rows of body and
// footer, with the empty top row above them.
func newModel(width, rows int) *Model {
	m := New()
	m.Update(tea.WindowSizeMsg{Width: width, Height: rows + topRow})
	return m
}

// show sends text to m as the output of a run that went well.
func show(m *Model, text string) { m.Update(input.TextMsg{Text: text}) }

func press(m *Model, keys ...tea.KeyPressMsg) {
	for _, k := range keys {
		m.Update(k)
	}
}

// screen returns the drawn rows with escape codes stripped.
func screen(m *Model) []string { return strings.Split(ansi.Strip(m.View().Content), "\n") }

// body returns the rows above the footer, the frame indent and trailing
// spaces trimmed.
func body(m *Model) []string {
	rows := screen(m)
	out := make([]string, 0, len(rows))
	for _, r := range rows[m.topRows() : len(rows)-1] {
		out = append(out, strings.TrimRight(strings.TrimPrefix(r, frame.Indent), " "))
	}
	return out
}

func footer(m *Model) string {
	rows := screen(m)
	return strings.TrimRight(rows[len(rows)-1], " ")
}

func assertBody(t *testing.T, m *Model, want ...string) {
	t.Helper()
	if got := body(m); !slices.Equal(got, want) {
		t.Errorf("body = %q, want %q", got, want)
	}
}

// assertFooter checks the footer is want after the frame indent, trailing
// spaces trimmed.
func assertFooter(t *testing.T, m *Model, want string) {
	t.Helper()
	want = strings.TrimRight(frame.Indent+want, " ")
	if got := footer(m); got != want {
		t.Errorf("footer = %q, want %q", got, want)
	}
}

func TestATextReplacesTheLastAndScrollsToTheTop(t *testing.T) {
	m := newModel(40, 6)
	show(m, numbered(20))
	press(m, keyEnd)
	assertBody(t, m, "line 16", "line 17", "line 18", "line 19", "line 20")
	assertFooter(t, m, "16-20/20")

	show(m, "fresh\ntext\n")
	assertBody(t, m, "fresh", "text", "", "", "")
	assertFooter(t, m, "1-2/2")
	rows := screen(m)
	if rows[0] != "" || !strings.HasPrefix(rows[topRow], frame.Indent+"fresh") {
		t.Errorf("rows = %q, want an empty top row, then the text after the frame indent", rows[:2])
	}
}

func TestScrollKeys(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   tea.KeyPressMsg
		first string
	}{
		{"up", keyUp, "line 7"},
		{"down", keyDown, "line 9"},
		{"pgup", keyPgUp, "line 3"},
		{"pgdown", keyPgDown, "line 13"},
		{"home", keyHome, "line 1"},
		{"end", keyEnd, "line 16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(40, 6)
			show(m, numbered(20))
			for range 7 {
				press(m, keyDown)
			}
			if got := body(m)[0]; got != "line 8" {
				t.Fatalf("first row after 7 downs = %q, want line 8", got)
			}
			press(m, tc.key)
			if got := body(m)[0]; got != tc.first {
				t.Errorf("first row = %q, want %q", got, tc.first)
			}
		})
	}
}

func TestScrollStopsAtBothEnds(t *testing.T) {
	m := newModel(40, 6)
	show(m, numbered(20))
	press(m, keyUp, keyPgUp, keyHome)
	assertFooter(t, m, "1-5/20")

	press(m, keyEnd, keyDown, keyPgDown, keyEnd)
	assertBody(t, m, "line 16", "line 17", "line 18", "line 19", "line 20")
	assertFooter(t, m, "16-20/20")

	press(m, keyHome, keyPgDown, keyPgDown, keyPgDown, keyPgDown)
	assertFooter(t, m, "16-20/20")

	show(m, numbered(3))
	press(m, keyDown, keyPgDown, keyEnd)
	assertBody(t, m, "line 1", "line 2", "line 3", "", "")
	assertFooter(t, m, "1-3/3")
}

func TestOtherKeysChangeNothingAndNoMessageReturnsACommand(t *testing.T) {
	m := newModel(40, 6)
	show(m, numbered(20))
	press(m, keyDown, keyDown)
	before := m.View().Content

	for _, k := range []tea.KeyPressMsg{
		{Code: 'q', Text: "q"},
		{Code: 'j', Text: "j"},
		{Code: tea.KeySpace, Text: " "},
		{Code: tea.KeyEnter},
		{Code: tea.KeyEscape},
		{Code: tea.KeyTab},
		{Code: tea.KeyBackspace},
		keyCtrlC,
	} {
		if _, cmd := m.Update(k); cmd != nil {
			t.Errorf("%s returned a command", k.Keystroke())
		}
	}
	if m.View().Content != before {
		t.Errorf("screen changed on keys that do not scroll:\n%s", strings.Join(screen(m), "\n"))
	}

	msgs := []tea.Msg{
		tea.WindowSizeMsg{Width: 30, Height: 4},
		reports[1],
		input.TextMsg{Text: "x", Err: errors.New("exit status 1")},
		tea.PasteMsg{Content: "pasted"},
	}
	for _, k := range scrollKey {
		msgs = append(msgs, k)
	}
	for _, msg := range msgs {
		if _, cmd := m.Update(msg); cmd != nil {
			t.Errorf("%T returned a command", msg)
		}
	}
}

func TestALongLineWrapsAtASpace(t *testing.T) {
	m := newModel(20, 6) // 18 cells of text after the indent
	show(m, "the quick brown fox jumps over the lazy dog\n"+strings.Repeat("x", 40))
	assertBody(t, m,
		"the quick brown", "fox jumps over the", "lazy dog",
		strings.Repeat("x", 18), strings.Repeat("x", 18))
	assertFooter(t, m, "1-5/6")
}

func TestWrapFollowsTheWidthMethod(t *testing.T) {
	// 18 cells of text hold 3 families by wcwidth and 9 by grapheme width.
	for i, want := range []string{"1-3/3", "1-1/1"} {
		m := newModel(20, 6)
		m.Update(reports[i])
		show(m, strings.Repeat(family, 9))
		assertFooter(t, m, want)
	}
}

func TestNoRowIsWiderThanThePaneWithAZWJEmoji(t *testing.T) {
	text := strings.Repeat("fix "+family+" login ", 6) + "\n" + strings.Repeat(family, 12)
	for _, report := range reports {
		for width := 1; width <= 40; width++ {
			m := newModel(width, 6)
			m.Update(report)
			show(m, text)
			assertContract(
				t,
				m,
				fmt.Sprintf("method %d %dx6", m.cells.Method, width),
				width,
				6+topRow,
			)
			press(m, keyEnd)
			assertContract(
				t,
				m,
				fmt.Sprintf("method %d %dx6 at end", m.cells.Method, width),
				width,
				6+topRow,
			)
		}
	}
}

// assertContract checks what the board needs to frame m's view: exactly
// height rows, none wider than width cells as m counts them.
func assertContract(t *testing.T, m *Model, name string, width, height int) {
	t.Helper()
	rows := strings.Split(m.View().Content, "\n")
	if len(rows) != height {
		t.Errorf("%s: %d rows, want %d", name, len(rows), height)
	}
	for i, r := range rows {
		if w := m.cells.Width(r); w > width {
			t.Errorf("%s: row %d = %q is %d cells wide", name, i, ansi.Strip(r), w)
		}
	}
}

func TestEscapesAndTabsAreSanitized(t *testing.T) {
	m := newModel(40, 6)
	show(m, "\x1b[31mred\x1b[0m\n\tindented\n")
	assertBody(t, m, " [31mred [0m", strings.Repeat(" ", 8)+"indented", "", "", "")
	raw := strings.Split(m.View().Content, "\n")
	for i, r := range raw[:len(raw)-1] {
		if strings.ContainsAny(r, "\x1b\t") {
			t.Errorf("body row %d = %q, want no escape or tab", i, r)
		}
	}
}

func TestARunErrorShowsInTheFooterUntilTheNextRun(t *testing.T) {
	m := newModel(60, 6)
	m.Update(input.TextMsg{
		Text: "partial\n",
		Err:  errors.New("check.sh: exit status 2: \x1b[2Jboom"),
	})
	assertBody(t, m, "partial", "", "", "", "")
	assertFooter(t, m, "1-1/1  check.sh: exit status 2:  [2Jboom")
	raw := m.View().Content
	if !strings.Contains(raw, "\x1b[31mcheck.sh") {
		t.Errorf("view = %q, want the error in red", raw)
	}
	if strings.Contains(raw, "\x1b[2J") {
		t.Errorf("view = %q, want the escape in the error replaced", raw)
	}

	show(m, "done\n")
	assertFooter(t, m, "1-1/1")
}

func TestARunErrorWithNoTextShowsNoHint(t *testing.T) {
	m := newModel(60, 4)
	m.Update(input.TextMsg{Err: errors.New("check.sh: not found")})
	assertBody(t, m, "", "", "")
	assertFooter(t, m, "check.sh: not found")
}

func TestTheHintWithNoText(t *testing.T) {
	m := newModel(40, 4)
	assertBody(t, m, "waiting for output", "", "")
	assertFooter(t, m, "")
	if raw := m.View().Content; !strings.Contains(raw, "\x1b[2mwaiting") {
		t.Errorf("view = %q, want the hint dim", raw)
	}

	for _, text := range []string{"", "\n"} {
		show(m, text)
		assertBody(t, m, "no output", "", "")
	}
}

func TestOnlyTheFirstLinesShow(t *testing.T) {
	m := newModel(40, 6)
	show(m, numbered(maxLines+10))
	assertFooter(t, m, fmt.Sprintf("1-5/%d  cut after %d lines", maxLines, maxLines))
	press(m, keyEnd)
	if rows := body(m); rows[len(rows)-1] != fmt.Sprintf("line %d", maxLines) {
		t.Errorf("last row at the end = %q, want line %d", rows[len(rows)-1], maxLines)
	}

	show(m, numbered(maxLines))
	if f := footer(m); strings.Contains(f, "cut") {
		t.Errorf("footer = %q, want no cut with exactly %d lines", f, maxLines)
	}
}

func TestResizeKeepsTheTopLine(t *testing.T) {
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d with some words", i+1)
	}
	m := newModel(40, 6)
	show(m, strings.Join(lines, "\n"))
	press(m, keyDown, keyDown, keyDown, keyDown)

	m.Update(tea.WindowSizeMsg{Width: 16, Height: 6 + topRow}) // 14 cells of text
	assertBody(t, m, "line 5 with", "some words", "line 6 with", "some words", "line 7 with")
	assertFooter(t, m, "9-13/40")

	m.Update(tea.WindowSizeMsg{Width: 16, Height: 60})
	if got := body(m)[0]; got != "line 1 with" {
		t.Errorf("first row once all rows fit = %q, want line 1 with", got)
	}
}

func TestTinySizesKeepTheContract(t *testing.T) {
	text := "\tfix " + family + " login\n" + strings.Repeat("日本", 10) + "\n\n" + numbered(30)
	for _, report := range reports {
		for width := range 12 {
			for height := range 5 {
				m := New()
				m.Update(report)
				m.Update(input.TextMsg{Text: text, Err: errors.New("exit status 1")})
				m.Update(tea.WindowSizeMsg{Width: width, Height: height})
				press(m, scrollKey...)
				press(m, keyPgDown, keyDown)
				name := fmt.Sprintf("method %d %dx%d", m.cells.Method, width, height)
				if width == 0 || height == 0 {
					if c := m.View().Content; c != "" {
						t.Errorf("%s: view = %q, want empty", name, c)
					}
					continue
				}
				assertContract(t, m, name, width, height)
			}
		}
	}
}

func TestViewIsEmptyBeforeASize(t *testing.T) {
	m := New()
	show(m, numbered(3))
	v := m.View()
	if v.Content != "" || !v.AltScreen {
		t.Errorf("View = content %q, alt screen %v; want empty and true", v.Content, v.AltScreen)
	}

	m.Update(tea.WindowSizeMsg{Width: 40, Height: 4 + topRow})
	assertBody(t, m, "line 1", "line 2", "line 3")
}

func TestAPaneTooShortForTheTopRowHasNone(t *testing.T) {
	for height, want := range map[int][]string{
		1: {"  1-1/3"},
		2: {"  line 1", "  1-1/3"},
		3: {"", "  line 1", "  1-1/3"},
	} {
		m := New()
		m.Update(tea.WindowSizeMsg{Width: 40, Height: height})
		show(m, numbered(3))
		got := screen(m)
		for i := range got {
			got[i] = strings.TrimRight(got[i], " ")
		}
		if !slices.Equal(got, want) {
			t.Errorf("height %d: rows = %q, want %q", height, got, want)
		}
	}
}
