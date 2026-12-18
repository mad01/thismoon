package board

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
	"github.com/mad01/thismoon/tools/cards/internal/input"
)

var (
	keyTab   = tea.KeyPressMsg{Code: tea.KeyTab}
	keyCtrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	keyEsc   = tea.KeyPressMsg{Code: tea.KeyEscape}
)

// fakeStarter records each argv and each event instead of starting a
// process. runErr is what Run returns, and popupErr what Popup returns.
type fakeStarter struct {
	started [][]string
	ran     []Event
	popups  []Event
	// previews is each Preview as "panel:id" and each ClearPreview as
	// "panel:clear".
	previews []string
	runErr   error
	popupErr error
}

func (f *fakeStarter) Start(argv []string) error {
	f.started = append(f.started, argv)
	return nil
}

func (f *fakeStarter) Run(ev Event) error {
	f.ran = append(f.ran, ev)
	return f.runErr
}

func (f *fakeStarter) Preview(panel int, ev Event) {
	f.previews = append(f.previews, fmt.Sprintf("%d:%s", panel, ev.ID))
}

func (f *fakeStarter) ClearPreview(panel int) {
	f.previews = append(f.previews, fmt.Sprintf("%d:clear", panel))
}

func (f *fakeStarter) Popup(ev Event) (*exec.Cmd, error) {
	f.popups = append(f.popups, ev)
	if f.popupErr != nil {
		return nil, f.popupErr
	}
	return exec.Command("true"), nil
}

// boardFile is a board of a list panel and a feed panel; layout and style
// fill in the rest of the file.
const boardFile = `
title: demo
layout:
  %s
panels:
  todo:
    title: TO DO
    show: list
    style: {border: %s}
    input: {run: [true]}
    on:
      ignore: {run: [ignore.sh, "{id}"]}
      view: {popup: "less $1"}
  log:
    show: feed
    style: {border: %s}
    input: {follow: log.jsonl}
`

// newBoard returns the board of boardFile with layout and both panels'
// border, sized width by height, and the starter of its list panel.
func newBoard(t *testing.T, layout, border string, width, height int) (*Model, *fakeStarter) {
	t.Helper()
	text := strings.Replace(boardFile, "%s", layout, 1)
	text = strings.ReplaceAll(text, "%s", border)
	cfg, err := boardconfig.Parse([]byte(text), t.TempDir())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	starter := &fakeStarter{}
	m := New(cfg, starter)
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return m, starter
}

// feed sends lines to panel i through input.Read, as its input would.
func feed(m *Model, i int, lines ...string) {
	input.Read(strings.NewReader(strings.Join(lines, "\n")), func(msg tea.Msg) {
		m.Update(PanelMsg{Panel: i, Msg: msg})
	})
}

func typeText(m *Model, s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// screen returns the drawn rows with escape codes stripped.
func screen(m *Model) []string { return strings.Split(ansi.Strip(m.View().Content), "\n") }

func card(id, text string) string {
	return `{"type":"card","id":"` + id + `","lines":["` + text + `"]}`
}

// column returns the cells from to up to to of every row, as text.
func column(rows []string, from, to int) string {
	var b strings.Builder
	for _, r := range rows {
		cells := []rune(r)
		if from < len(cells) {
			b.WriteString(string(cells[from:min(to, len(cells))]))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestColumnsDrawEachPanelInItsHalf(t *testing.T) {
	m, _ := newBoard(t, "columns: [todo, log]", "rounded", 81, 12)
	feed(m, 0, card("a", "fix login"), card("b", "write docs"))
	feed(m, 1, card("x", "build ok"))
	rows := screen(m)

	if len(rows) != 12 {
		t.Fatalf("screen has %d rows, want 12:\n%s", len(rows), strings.Join(rows, "\n"))
	}
	left, right := column(rows, 0, 40), column(rows, 41, 81)
	for _, want := range []string{"TO DO", "fix login", "write docs"} {
		if !strings.Contains(left, want) || strings.Contains(right, want) {
			t.Errorf("%q is not in the left panel only:\n%s", want, strings.Join(rows, "\n"))
		}
	}
	for _, want := range []string{"log", "build ok"} {
		if !strings.Contains(right, want) {
			t.Errorf("%q is not in the right panel:\n%s", want, strings.Join(rows, "\n"))
		}
	}
	if !strings.HasPrefix(rows[0], "╭─ TO DO ─") || !strings.Contains(rows[0], "╮ ╭─ log ─") {
		t.Errorf("top row = %q, want two rounded frames with their titles", rows[0])
	}
	if got := rows[10]; !strings.HasPrefix(got, "╰") || !strings.HasSuffix(got, "╯") {
		t.Errorf("row 11 = %q, want the bottom edges of both frames", got)
	}
	if want := "  demo  tab next panel"; !strings.HasPrefix(rows[11], want) {
		t.Errorf("last row = %q, want the board title and the key hint, %q", rows[11], want)
	}
}

func TestRowsStackThePanels(t *testing.T) {
	m, _ := newBoard(t, "rows: [todo, log]", "line", 40, 13)
	feed(m, 0, card("a", "fix login"))
	feed(m, 1, card("x", "build ok"))
	rows := screen(m)

	if !strings.HasPrefix(rows[0], "┌─ TO DO ─") || !strings.HasPrefix(rows[6], "┌─ log ─") {
		t.Errorf("rows 1 and 7 = %q, %q, want the two top edges:\n%s",
			rows[0], rows[6], strings.Join(rows, "\n"))
	}
	top, bottom := strings.Join(rows[:6], "\n"), strings.Join(rows[6:12], "\n")
	if !strings.Contains(top, "fix login") || !strings.Contains(bottom, "build ok") {
		t.Errorf("cards are not in their panels:\n%s", strings.Join(rows, "\n"))
	}
}

func TestFirstSetsTheShareOfTheFirstPanel(t *testing.T) {
	m, _ := newBoard(t, "columns: [todo, log]\n  first: 25%", "line", 81, 8)
	// 80 cells are shared, so the first panel is 20 wide and the second
	// starts after the gap, at cell 21.
	if got := []rune(screen(m)[0]); string(got[19:22]) != "┐ ┌" {
		t.Errorf("top row = %q, want the first frame to end at cell 20", string(got))
	}
}

func TestNoBorderDrawsTheTitleAlone(t *testing.T) {
	m, _ := newBoard(t, "columns: [todo, log]", "none", 81, 8)
	feed(m, 0, card("a", "fix login"))
	rows := screen(m)
	if !strings.HasPrefix(rows[0], "  TO DO") || strings.ContainsAny(rows[0], "─│┌╭") {
		t.Errorf("top row = %q, want the titles and no frame", rows[0])
	}
	if !strings.Contains(strings.Join(rows[1:], "\n"), "fix login") {
		t.Errorf("the card is not under the title:\n%s", strings.Join(rows, "\n"))
	}
}

func TestNoRowIsWiderThanThePane(t *testing.T) {
	const family = "👨‍👩‍👧‍👦" // one cluster by grapheme width, four wide runes by wcwidth
	for _, layout := range []string{"columns: [todo, log]", "rows: [todo, log]"} {
		for _, report := range []bool{false, true} {
			m, _ := newBoard(t, layout, "rounded", 50, 12)
			if report {
				m.Update(tea.ModeReportMsg{Mode: ansi.ModeUnicodeCore, Value: ansi.ModeSet})
			}
			feed(m, 0, card("a", strings.Repeat(family+" long title ", 6)))
			feed(m, 1, card("x", strings.Repeat(family+" long entry ", 6)))
			for i, row := range strings.Split(m.View().Content, "\n") {
				if w := m.cells.Width(row); w > 50 {
					t.Errorf(
						"%s, mode 2027 reported %v: row %d is %d cells wide, want at most 50: %q",
						layout,
						report,
						i+1,
						w,
						ansi.Strip(row),
					)
				}
			}
		}
	}
}

func TestKeysGoToThePanelWithTheFocus(t *testing.T) {
	m, _ := newBoard(t, "columns: [todo, log]", "line", 81, 12)
	feed(m, 0, card("a", "fix login"), card("b", "write docs"))
	feed(m, 1, card("x", "build ok"), card("y", "fix flaky test"))

	typeText(m, "fix")
	rows := screen(m)
	left, right := column(rows, 0, 40), column(rows, 41, 81)
	if strings.Contains(left, "write docs") || !strings.Contains(left, "fix login") {
		t.Errorf("the filter did not apply to the first panel:\n%s", left)
	}
	if !strings.Contains(right, "build ok") {
		t.Errorf("the filter reached the second panel:\n%s", right)
	}

	m.Update(keyTab)
	typeText(m, "flaky")
	rows = screen(m)
	left, right = column(rows, 0, 40), column(rows, 41, 81)
	if strings.Contains(right, "build ok") || !strings.Contains(right, "fix flaky test") {
		t.Errorf("after tab the filter did not apply to the second panel:\n%s", right)
	}
	if strings.Contains(left, "write docs") || !strings.Contains(left, "> fix ") {
		t.Errorf("after tab the first panel lost its own filter:\n%s", left)
	}

	// Tab again: back on the first panel, whose Esc clears its filter only.
	m.Update(keyTab)
	m.Update(keyEsc)
	rows = screen(m)
	left, right = column(rows, 0, 40), column(rows, 41, 81)
	if !strings.Contains(left, "write docs") || strings.Contains(right, "build ok") {
		t.Errorf("esc did not clear the first panel's filter alone:\n%s", strings.Join(rows, "\n"))
	}
}

func TestTheFocusedPanelHasTheBrightFrame(t *testing.T) {
	m, _ := newBoard(t, "rows: [todo, log]", "line", 40, 13)
	const cyan, dim = "\x1b[36m", "\x1b[2m"
	frames := func() (string, string) {
		rows := strings.Split(m.View().Content, "\n")
		return rows[0], rows[6]
	}
	if first, second := frames(); !strings.HasPrefix(first, cyan) ||
		!strings.HasPrefix(second, dim) {
		t.Errorf("frames = %q, %q, want the first cyan and the second dim", first, second)
	}
	m.Update(keyTab)
	if first, second := frames(); !strings.HasPrefix(first, dim) ||
		!strings.HasPrefix(second, cyan) {
		t.Errorf("after tab frames = %q, %q, want the first dim and the second cyan", first, second)
	}
}

func TestEnterRunsTheListPanelsAction(t *testing.T) {
	m, starter := newBoard(t, "columns: [todo, log]", "line", 81, 12)
	feed(m, 0, `{"type":"card","id":"a","lines":["x"],"actions":{"enter":{"run":["open","a"]}}}`)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(starter.started) != 1 || strings.Join(starter.started[0], " ") != "open a" {
		t.Errorf("started = %v, want [open a]", starter.started)
	}
}

func TestCtrlCInterruptsFromEitherPanel(t *testing.T) {
	m, _ := newBoard(t, "columns: [todo, log]", "line", 81, 12)
	for range 2 {
		_, cmd := m.Update(keyCtrlC)
		if cmd == nil {
			t.Fatal("ctrl+c returned no command, want tea.Interrupt")
		}
		if _, ok := cmd().(tea.InterruptMsg); !ok {
			t.Errorf("ctrl+c command gave %T, want tea.InterruptMsg", cmd())
		}
		m.Update(keyTab)
	}
}

func TestAnInputErrorShowsInItsPanel(t *testing.T) {
	m, _ := newBoard(t, "columns: [todo, log]", "line", 121, 12)
	feed(m, 1, "not json")
	rows := screen(m)
	if left := column(rows, 0, 60); strings.Contains(left, "error") {
		t.Errorf("the first panel shows the second one's error:\n%s", left)
	}
	if right := column(rows, 61, 121); !strings.Contains(right, "1 error") {
		t.Errorf("the second panel does not show its error:\n%s", right)
	}
}

func TestViewIsEmptyBeforeASize(t *testing.T) {
	cfg, err := boardconfig.Parse([]byte(strings.ReplaceAll(
		strings.Replace(boardFile, "%s", "columns: [todo, log]", 1), "%s", "line")), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, &fakeStarter{})
	v := m.View()
	if v.Content != "" || !v.AltScreen {
		t.Errorf("View = content %q, alt screen %v; want empty and true", v.Content, v.AltScreen)
	}
}

func TestATinyPaneDoesNotPanic(t *testing.T) {
	for _, layout := range []string{"columns: [todo, log]", "rows: [todo, log]"} {
		for w := range 8 {
			for h := range 6 {
				m, _ := newBoard(t, layout, "rounded", w, h)
				feed(m, 0, card("a", "fix login"))
				for i, row := range strings.Split(m.View().Content, "\n") {
					if got := m.cells.Width(row); got > w {
						t.Errorf("%s %dx%d: row %d is %d cells wide", layout, w, h, i+1, got)
					}
				}
			}
		}
	}
}

// emitCard is a card whose Enter emits enter and whose x key emits x.
func emitCard(id, enter, x string) string {
	return fmt.Sprintf(
		`{"type":"card","id":%q,"lines":[%q],"actions":{"enter":{"emit":%q},"x":{"emit":%q}}}`,
		id, id, enter, x,
	)
}

func TestAnEmitActionStartsItsRunEvent(t *testing.T) {
	m, starter := newBoard(t, "columns: [todo, log]", "line", 81, 12)
	feed(m, 0, emitCard("a", "ignore", "view"))
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		t.Errorf("a run event returned a command, want none")
	}
	if len(starter.ran) != 1 || starter.ran[0].ID != "a" || starter.ran[0].Action != "ignore" ||
		strings.Join(starter.ran[0].Command.Args, " ") != "ignore.sh {id}" {
		t.Errorf("ran = %+v, want the ignore event of card a", starter.ran)
	}
	if len(starter.popups) != 0 {
		t.Errorf("popups = %+v, want none", starter.popups)
	}
}

func TestAnEmitActionOpensItsPopupOncePerMarkedCard(t *testing.T) {
	m, starter := newBoard(t, "columns: [todo, log]", "line", 81, 12)
	feed(m, 0, emitCard("a", "view", "ignore"), emitCard("b", "view", "ignore"))
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("a popup event returned no command")
	}
	ids := []string{}
	for _, ev := range starter.popups {
		ids = append(ids, ev.ID+":"+ev.Command.Line)
	}
	slices.Sort(ids)
	if want := []string{"a:less $1", "b:less $1"}; !slices.Equal(ids, want) {
		t.Errorf("popups = %v, want %v", ids, want)
	}
	if _, cmd := m.Update(keyTab); cmd != nil {
		t.Errorf("the next update returned a command, want the popups opened once")
	}
}

func TestAFailedRunEventAndAnUnknownEventShowInThePanel(t *testing.T) {
	m, starter := newBoard(t, "rows: [todo, log]", "line", 200, 14)
	starter.runErr = errors.New("start ignore.sh: not found")
	feed(m, 0, emitCard("a", "ignore", "nope"))
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := strings.Join(screen(m), "\n"); !strings.Contains(got, "start ignore.sh: not found") {
		t.Errorf("screen = %q, want the start failure", got)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if got := strings.Join(screen(m), "\n"); !strings.Contains(
		got,
		"emit nope: the panel has no event",
	) {
		t.Errorf("screen = %q, want the unknown event named", got)
	}
}

func TestAFailedPopupShowsInItsPanel(t *testing.T) {
	m, _ := newBoard(t, "columns: [todo, log]", "line", 120, 12)
	p := popup{panel: 0, event: Event{Action: "view", ID: "a"}}
	if msg := popupResult(p)(nil); msg != (popupDoneMsg{}) {
		t.Errorf("a clean popup reported %v, want popupDoneMsg", msg)
	}
	m.Update(popupResult(p)(errors.New("exit status 1")))
	if got := strings.Join(screen(m), "\n"); !strings.Contains(got, "popup view: exit status 1") {
		t.Errorf("screen = %q, want the popup failure in the list panel", got)
	}
}

func TestARefusedPopupShowsInItsPanel(t *testing.T) {
	m, starter := newBoard(t, "rows: [todo, log]", "line", 200, 14)
	starter.popupErr = errors.New("less: card id \"--web\" starts with -")
	feed(m, 0, emitCard("a", "view", "ignore"))
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("a refused popup returned no command, want one that reports it")
	}
	m.Update(cmd())
	if got := strings.Join(screen(m), "\n"); !strings.Contains(
		got,
		`popup view: less: card id "--web" starts with -`,
	) {
		t.Errorf("screen = %q, want the refusal in the list panel", got)
	}
}

// textBoard is a board of a list panel and a text panel that follows it.
const textBoard = `
layout: {columns: [todo, detail]}
panels:
  todo: {show: list, input: {run: [true]}}
  detail:
    show: text
    input: {run: [show.sh, "{id}"], cursor: todo}
`

func newTextBoard(t *testing.T) (*Model, *fakeStarter) {
	t.Helper()
	cfg, err := boardconfig.Parse([]byte(textBoard), t.TempDir())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	starter := &fakeStarter{}
	m := New(cfg, starter)
	m.Update(tea.WindowSizeMsg{Width: 81, Height: 12})
	return m, starter
}

func TestTheTextPanelFollowsTheListCursor(t *testing.T) {
	m, starter := newTextBoard(t)
	if len(starter.previews) != 0 {
		t.Fatalf("previews before any card = %v, want none", starter.previews)
	}
	feed(m, 0, card("a", "alpha"), card("b", "beta"))
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if len(starter.previews) != 3 || starter.previews[0] == starter.previews[1] ||
		starter.previews[0] != starter.previews[2] {
		t.Fatalf("previews = %v, want one per cursor move: first, second, first", starter.previews)
	}
	m.Update(keyTab)
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if len(starter.previews) != 3 {
		t.Errorf("previews after keys in the text panel = %v, want no new one", starter.previews)
	}
	m.Update(keyTab)
	typeText(m, "zzz")
	if last := starter.previews[len(starter.previews)-1]; last != "1:clear" {
		t.Errorf("last preview = %q with no card shown, want 1:clear", last)
	}
}

func TestTheTextPanelShowsTheOutputItIsSent(t *testing.T) {
	m, _ := newTextBoard(t)
	m.Update(PanelMsg{Panel: 1, Msg: input.TextMsg{Text: "line one\nline two"}})
	if got := strings.Join(screen(m), "\n"); !strings.Contains(got, "line one") ||
		!strings.Contains(got, "line two") {
		t.Errorf("screen = %q, want the text in the text panel", got)
	}
	for y, row := range screen(m) {
		if w := ansi.StringWidth(row); w > 81 {
			t.Errorf("row %d is %d cells wide, want at most 81", y, w)
		}
	}
}

func TestTheTextStartsOnTheRowOfTheFirstCard(t *testing.T) {
	m, _ := newTextBoard(t)
	feed(m, 0, card("a", "FIRSTCARD"))
	m.Update(PanelMsg{Panel: 1, Msg: input.TextMsg{Text: "FIRSTTEXT"}})
	cardRow, textRow := -1, -2
	for y, row := range screen(m) {
		if strings.Contains(row, "FIRSTCARD") {
			cardRow = y
		}
		if strings.Contains(row, "FIRSTTEXT") {
			textRow = y
		}
	}
	if cardRow != textRow {
		t.Errorf(
			"the card is on row %d and the text on row %d, want the same row",
			cardRow,
			textRow,
		)
	}
}
