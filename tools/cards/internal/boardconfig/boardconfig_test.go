package boardconfig

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/tools/cards/internal/feedstore"
	"github.com/mad01/thismoon/tools/cards/internal/feedview"
	"github.com/mad01/thismoon/tools/cards/internal/order"
	"github.com/mad01/thismoon/tools/cards/internal/render"
)

const dir = "/boards"

// fullExample sets every key a board file takes. clock and max sit on the
// feed panel, since a list panel does not take them.
const fullExample = `title: pr-inbox
layout:
  columns: [needs, events]
  first: 30%
panels:
  needs:
    title: NEEDS REVIEW
    show: list
    style:
      card: line
      newest: top
      wrap-last: true
      rank: true
      border: rounded
    input:
      run: [list.sh, --cards, needs]
  events:
    show: feed
    style:
      card: box
      clock: date-time
      border: none
    max: 200
    input:
      follow: events.jsonl
      last: 200
      through: "jq -c -f event-card.jq"
`

// minimal sets only the keys a board file needs.
const minimal = `layout:
  rows: [a, b]
panels:
  a:
    show: list
    input:
      run: ls
  b:
    show: feed
    input:
      follow: /var/log/cards.jsonl
`

// triggersExample sets every key of a run input that refreshes, with
// several triggers of each kind, and of a stream input.
const triggersExample = `layout:
  columns: [inbox, events]
panels:
  inbox:
    show: list
    input:
      run: [list.sh, --cards]
      refresh:
        - changed: [inbox.json, state/]
        - stream: [gh-events, --follow]
        - every: 5m
        - changed: inbox.json
        - stream: "tail -F log"
        - every: 1m
      settle: 50ms
  events:
    show: feed
    input:
      stream: "gh-events --follow --cards"
      restart: 5s
`

// eventsExample gives a list panel one event of each kind, the popup an
// argv and the run a shell line.
const eventsExample = `layout:
  columns: [needs, events]
panels:
  needs:
    show: list
    input:
      run: [list.sh, --cards, needs]
    on:
      open:
        popup: [gh, pr, view, "{id}"]
      ignore:
        run: "./ignore.sh \"$1\""
  events:
    show: feed
    input:
      follow: events.jsonl
`

func mustParse(t *testing.T, data string) Config {
	t.Helper()
	cfg, err := Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return cfg
}

func TestParseFullExample(t *testing.T) {
	want := Config{
		Title: "pr-inbox",
		Split: Columns,
		First: 30,
		Dir:   dir,
		Panels: [2]Panel{{
			Name:  "needs",
			Title: "NEEDS REVIEW",
			Show:  ShowList,
			Style: Style{
				Card:     render.CardLine,
				Newest:   order.Top,
				WrapLast: true,
				Rank:     true,
				Border:   BorderRounded,
			},
			Input: Input{Run: &Command{Args: []string{"list.sh", "--cards", "needs"}}},
		}, {
			Name:  "events",
			Title: "events",
			Show:  ShowFeed,
			Style: Style{Card: render.CardBox, Clock: feedview.ClockDateTime, Border: BorderNone},
			Max:   200,
			Input: Input{Follow: &Follow{
				Path:    "/boards/events.jsonl",
				Last:    200,
				Through: &Command{Line: "jq -c -f event-card.jq"},
			}},
		}},
	}
	if got := mustParse(t, fullExample); !reflect.DeepEqual(got, want) {
		t.Errorf("Parse =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseMinimalAppliesDefaults(t *testing.T) {
	want := Config{
		Split: Rows,
		First: 50,
		Dir:   dir,
		Panels: [2]Panel{{
			Name:  "a",
			Title: "a",
			Show:  ShowList,
			Style: Style{Card: render.CardSpace, Newest: order.Bottom, Border: BorderLine},
			Input: Input{Run: &Command{Line: "ls"}},
		}, {
			Name:  "b",
			Title: "b",
			Show:  ShowFeed,
			Style: Style{
				Card:   render.CardNone,
				Newest: order.Bottom,
				Clock:  feedview.ClockTime,
				Border: BorderLine,
			},
			Max:   feedstore.DefaultMax,
			Input: Input{Follow: &Follow{Path: "/var/log/cards.jsonl"}},
		}},
	}
	if got := mustParse(t, minimal); !reflect.DeepEqual(got, want) {
		t.Errorf("Parse =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseTriggersExample(t *testing.T) {
	cfg := mustParse(t, triggersExample)
	wantInbox := Input{
		Run: &Command{Args: []string{"list.sh", "--cards"}},
		Refresh: &Refresh{
			Changed: []string{"/boards/inbox.json", "/boards/state"},
			Streams: []Command{{Args: []string{"gh-events", "--follow"}}, {Line: "tail -F log"}},
			Every:   time.Minute,
			Settle:  50 * time.Millisecond,
		},
	}
	if got := cfg.Panels[0].Input; !reflect.DeepEqual(got, wantInbox) {
		t.Errorf("inbox Input =\n%+v\nwant\n%+v", got, wantInbox)
	}
	wantEvents := Input{Stream: &Stream{
		Command: Command{Line: "gh-events --follow --cards"},
		Restart: 5 * time.Second,
	}}
	if got := cfg.Panels[1].Input; !reflect.DeepEqual(got, wantEvents) {
		t.Errorf("events Input =\n%+v\nwant\n%+v", got, wantEvents)
	}
	for i, p := range cfg.Panels {
		if p.On != nil {
			t.Errorf("panel %d On = %+v, want nil", i+1, p.On)
		}
	}
}

func TestParseEventsExample(t *testing.T) {
	cfg := mustParse(t, eventsExample)
	want := map[string]Event{
		"open":   {Popup: &Command{Args: []string{"gh", "pr", "view", "{id}"}}},
		"ignore": {Run: &Command{Line: `./ignore.sh "$1"`}},
	}
	if got := cfg.Panels[0].On; !reflect.DeepEqual(got, want) {
		t.Errorf("needs On =\n%+v\nwant\n%+v", got, want)
	}
	if got := cfg.Panels[1].On; got != nil {
		t.Errorf("events On = %+v, want nil", got)
	}
}

// textSecond places a text panel beside the list it follows, its command an
// argv.
const textSecond = `layout: {columns: [needs, detail]}
panels:
  needs:
    show: list
    input: {run: [./list.sh]}
  detail:
    show: text
    style: {border: rounded}
    input:
      run: [gh, pr, view, "{id}"]
      cursor: needs
`

// textFirst places a text panel above the list it follows, its command a
// shell line, and defines the panels in the other order than the layout.
const textFirst = `layout:
  rows: [detail, needs]
panels:
  needs:
    show: list
    input: {run: ./list.sh}
  detail:
    title: PR
    show: text
    input:
      run: 'gh pr view "$1"'
      cursor: needs
`

func TestParseTextPanel(t *testing.T) {
	needs := func(run Command) Panel {
		return Panel{
			Name:  "needs",
			Title: "needs",
			Show:  ShowList,
			Style: Style{Card: render.CardSpace, Border: BorderLine},
			Input: Input{Run: &run},
		}
	}
	tests := []struct {
		name  string
		data  string
		split Split
		want  [2]Panel
	}{
		{"text second, argv", textSecond, Columns, [2]Panel{
			needs(Command{Args: []string{"./list.sh"}}),
			{
				Name:  "detail",
				Title: "detail",
				Show:  ShowText,
				Style: Style{Border: BorderRounded},
				Input: Input{
					Run:    &Command{Args: []string{"gh", "pr", "view", "{id}"}},
					Cursor: &Cursor{Panel: 0},
				},
			},
		}},
		{"text first, shell line", textFirst, Rows, [2]Panel{
			{
				Name:  "detail",
				Title: "PR",
				Show:  ShowText,
				Style: Style{Border: BorderLine},
				Input: Input{Run: &Command{Line: `gh pr view "$1"`}, Cursor: &Cursor{Panel: 1}},
			},
			needs(Command{Line: "./list.sh"}),
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := Config{Split: tc.split, First: 50, Dir: dir, Panels: tc.want}
			if got := mustParse(t, tc.data); !reflect.DeepEqual(got, want) {
				t.Errorf("Parse =\n%+v\nwant\n%+v", got, want)
			}
		})
	}
}

func TestShowNames(t *testing.T) {
	for _, s := range []Show{ShowList, ShowFeed, ShowText} {
		var got Show
		if err := got.UnmarshalText([]byte(s.String())); err != nil || got != s {
			t.Errorf("UnmarshalText(%q) = %d, %v; want %d", s, got, err, s)
		}
	}
	if got := ShowText.String(); got != "text" {
		t.Errorf("ShowText.String() = %q, want text", got)
	}
	if got := Show(99).String(); got != "list" {
		t.Errorf("Show(99).String() = %q, want list", got)
	}
}

// joinEntries joins the flow-mapping entries that are not empty.
func joinEntries(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), ", ")
}

// pair returns a board file of the panels a and b side by side, each the
// flow mapping of its entries.
func pair(a, b string) string {
	return "layout: {columns: [a, b]}\npanels:\n  a: {" + a + "}\n  b: {" + b + "}\n"
}

const (
	// listA is a list panel that runs ls.
	listA = "show: list, input: {run: ls}"
	// feedA is a feed panel that follows f.
	feedA = "show: feed, input: {follow: f}"
	// textB is a text panel that runs cat for the cursor card of panel a.
	textB = "show: text, input: {run: cat, cursor: a}"
)

// textBoard returns a board file of the list panel a and the text panel b
// that runs cat for its cursor card, with the flow-mapping entries in panel
// added to b and those in input added to b's input.
func textBoard(panel, input string) string {
	return pair(listA, joinEntries("show: text", panel,
		"input: {"+joinEntries("run: cat", "cursor: a", input)+"}"))
}

// board returns a board file whose panel a is a list and panel b a feed,
// with the flow-mapping entries in a and b added to each panel and
// layoutExtra added to the layout. A panel whose entries set no input runs
// ls (a) or follows f (b).
func board(layoutExtra, a, b string) string {
	panel := func(show, input, extra string) string {
		if strings.Contains(extra, "input:") {
			input = ""
		}
		return "{" + joinEntries("show: "+show, input, extra) + "}"
	}
	return "layout: {" + joinEntries("columns: [a, b]", layoutExtra) + "}\n" +
		"panels:\n" +
		"  a: " + panel("list", "input: {run: ls}", a) + "\n" +
		"  b: " + panel("feed", "input: {follow: f}", b) + "\n"
}

func TestParseValues(t *testing.T) {
	tests := []struct {
		name string
		data string
		get  func(Config) any
		want any
	}{
		{"first default", board("", "", ""), func(c Config) any { return c.First }, 50},
		{"first low", board("first: 10%", "", ""), func(c Config) any { return c.First }, 10},
		{"first high", board("first: 90%", "", ""), func(c Config) any { return c.First }, 90},
		{
			"title empty is the name", board("", "title: ''", ""),
			func(c Config) any { return c.Panels[0].Title }, "a",
		},
		{
			"card on list", board("", "style: {card: none}", ""),
			func(c Config) any { return c.Panels[0].Style.Card }, render.CardNone,
		},
		{
			"newest on feed", board("", "", "style: {newest: top}"),
			func(c Config) any { return c.Panels[1].Style.Newest }, order.Top,
		},
		{
			"wrap-last false", board("", "style: {wrap-last: false}", ""),
			func(c Config) any { return c.Panels[0].Style.WrapLast }, false,
		},
		{
			"border line", board("", "style: {border: line}", ""),
			func(c Config) any { return c.Panels[0].Style.Border }, BorderLine,
		},
		{
			"empty style keeps defaults", board("", "style: {}", ""),
			func(c Config) any { return c.Panels[0].Style },
			Style{Card: render.CardSpace, Border: BorderLine},
		},
		{
			"null style keeps defaults", board("", "style: ~", ""),
			func(c Config) any { return c.Panels[0].Style },
			Style{Card: render.CardSpace, Border: BorderLine},
		},
		{"max 1", board("", "", "max: 1"), func(c Config) any { return c.Panels[1].Max }, 1},
		{"last 0", board("", "", "input: {follow: f, last: 0}"), func(c Config) any {
			return c.Panels[1].Input.Follow.Last
		}, 0},
		{
			"through as a list", board("", "", "input: {follow: f, through: [jq, -c, .]}"),
			func(c Config) any { return c.Panels[1].Input.Follow.Through.Argv() },
			[]string{"jq", "-c", "."},
		},
		{
			"no through", board("", "", ""),
			func(c Config) any { return c.Panels[1].Input.Follow.Through }, (*Command)(nil),
		},
		{
			"run a number as text", board("", "input: {run: [sleep, 5]}", ""),
			func(c Config) any { return c.Panels[0].Input.Run.Argv() },
			[]string{"sleep", "5"},
		},
		{
			"panels in layout order", "layout: {rows: [b, a]}\npanels:\n" +
				"  a: {show: list, input: {run: ls}}\n  b: {show: feed, input: {follow: f}}\n",
			func(c Config) any { return []string{c.Panels[0].Name, c.Panels[1].Name} },
			[]string{"b", "a"},
		},
		{
			"an alias reads as its anchor",
			"layout: {columns: [a, b]}\npanels:\n" +
				"  a: {show: feed, style: &s {border: none}, input: {follow: f}}\n" +
				"  b: {show: feed, style: *s, input: {follow: g}}\n",
			func(c Config) any { return c.Panels[1].Style.Border }, BorderNone,
		},
		{
			"leading document marker", "---\n" + minimal,
			func(c Config) any { return c.Split }, Rows,
		},
		{
			"run without refresh runs once", board("", "", ""),
			func(c Config) any { return c.Panels[0].Input.Refresh }, (*Refresh)(nil),
		},
		{
			"null refresh is not set", board("", "input: {run: ls, refresh: ~}", ""),
			func(c Config) any { return c.Panels[0].Input.Refresh }, (*Refresh)(nil),
		},
		{
			"refresh defaults", board("", "input: {run: ls, refresh: [{every: 5m}]}", ""),
			func(c Config) any { return *c.Panels[0].Input.Refresh },
			Refresh{Every: 5 * time.Minute, Settle: 200 * time.Millisecond},
		},
		{
			"changed alone sets no timer",
			board("", "input: {run: ls, refresh: [{changed: inbox.json}]}", ""),
			func(c Config) any { return *c.Panels[0].Input.Refresh },
			Refresh{Changed: []string{"/boards/inbox.json"}, Settle: 200 * time.Millisecond},
		},
		{
			"changed items merge without duplicates",
			board("", "input: {run: ls, refresh: [{changed: [a, b/]}, {every: 5m}, "+
				"{changed: [b, ./a, c]}]}", ""),
			func(c Config) any { return c.Panels[0].Input.Refresh.Changed },
			[]string{"/boards/a", "/boards/b", "/boards/c"},
		},
		{
			"each stream trigger counts",
			board(
				"",
				"input: {run: ls, refresh: [{stream: x}, {stream: x}, {stream: [y, -f]}]}",
				"",
			),
			func(c Config) any { return c.Panels[0].Input.Refresh.Streams },
			[]Command{{Line: "x"}, {Line: "x"}, {Args: []string{"y", "-f"}}},
		},
		{
			"smallest every wins",
			board("", "input: {run: ls, refresh: [{every: 1h30m}, {every: 1s}, {every: 2m}]}", ""),
			func(c Config) any { return c.Panels[0].Input.Refresh.Every }, time.Second,
		},
		{
			"settle 0s", board("", "input: {run: ls, refresh: [{every: 5m}], settle: 0s}", ""),
			func(c Config) any { return c.Panels[0].Input.Refresh.Settle }, time.Duration(0),
		},
		{
			"settle 10s", board("", "input: {run: ls, refresh: [{every: 5m}], settle: 10s}", ""),
			func(c Config) any { return c.Panels[0].Input.Refresh.Settle }, 10 * time.Second,
		},
		{
			"stream as a string", board("", "", "input: {stream: 'gh-events --follow'}"),
			func(c Config) any { return *c.Panels[1].Input.Stream },
			Stream{Command: Command{Line: "gh-events --follow"}},
		},
		{
			"stream as a list with restart", board("", "", "input: {stream: [tail, -F, x], restart: 1s}"),
			func(c Config) any { return *c.Panels[1].Input.Stream },
			Stream{Command: Command{Args: []string{"tail", "-F", "x"}}, Restart: time.Second},
		},
		{
			"stream sets no run or follow", board("", "", "input: {stream: x}"),
			func(c Config) any { return c.Panels[1].Input.Run == nil && c.Panels[1].Input.Follow == nil },
			true,
		},
		{
			"popup as a shell line", board("", "on: {open: {popup: 'gh pr view \"$1\"'}}", ""),
			func(c Config) any { return c.Panels[0].On },
			map[string]Event{"open": {Popup: &Command{Line: `gh pr view "$1"`}}},
		},
		{
			"run as a list", board("", "on: {ignore: {run: [./ignore.sh, '{id}']}}", ""),
			func(c Config) any { return c.Panels[0].On },
			map[string]Event{"ignore": {Run: &Command{Args: []string{"./ignore.sh", "{id}"}}}},
		},
		{
			"null run beside popup is not set", board("", "on: {open: {run: ~, popup: x}}", ""),
			func(c Config) any { return c.Panels[0].On },
			map[string]Event{"open": {Popup: &Command{Line: "x"}}},
		},
		{
			"no on sets no events", board("", "", ""),
			func(c Config) any { return c.Panels[0].On }, map[string]Event(nil),
		},
		{
			"empty on sets no events", board("", "on: {}", ""),
			func(c Config) any { return c.Panels[0].On }, map[string]Event(nil),
		},
		{
			"null on is not set", board("", "on: ~", ""),
			func(c Config) any { return c.Panels[0].On }, map[string]Event(nil),
		},
		{
			"null on on a feed is not set", board("", "", "on: ~"),
			func(c Config) any { return c.Panels[1].On }, map[string]Event(nil),
		},
		{
			"list and feed have no cursor", board("", "", ""),
			func(c Config) any { return []*Cursor{c.Panels[0].Input.Cursor, c.Panels[1].Input.Cursor} },
			[]*Cursor{nil, nil},
		},
		{
			"null cursor on a list is not set", board("", "input: {run: ls, cursor: ~}", ""),
			func(c Config) any { return c.Panels[0].Input.Cursor }, (*Cursor)(nil),
		},
		{
			"text style defaults to a line border", pair(listA, textB),
			func(c Config) any { return c.Panels[1].Style },
			Style{Border: BorderLine},
		},
		{
			"empty style on text keeps defaults", textBoard("style: {}", ""),
			func(c Config) any { return c.Panels[1].Style },
			Style{Border: BorderLine},
		},
		{
			"border none on text", textBoard("style: {border: none}", ""),
			func(c Config) any { return c.Panels[1].Style },
			Style{Border: BorderNone},
		},
		{
			"text has no max or events", pair(listA, textB),
			func(c Config) any { return c.Panels[1].Max == 0 && c.Panels[1].On == nil }, true,
		},
		{
			"null keys on text are not set",
			textBoard("max: ~, on: ~, style: {card: ~}", "follow: ~, refresh: ~"),
			func(c Config) any { return c.Panels[1].Input },
			Input{Run: &Command{Line: "cat"}, Cursor: &Cursor{Panel: 0}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.get(mustParse(t, tc.data)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{"empty file", "", "the file is empty"},
		{"comments only", "# nothing here\n", "the file is empty"},
		{"not YAML", "layout: [a\n", "yaml:"},
		{"second document", minimal + "---\ntitle: x\n", "a second YAML document"},
		{
			"not a mapping",
			"- a\n",
			"want a mapping with the keys title, layout, panels; got a list",
		},
		{
			"unknown top key", "colour: red\n" + minimal,
			"line 1: colour: unknown key; want one of title, layout, panels",
		},
		{
			"unknown style key", board("", "style: {colour: red}", ""),
			"panels.a.style.colour: unknown key; " +
				"want one of card, newest, wrap-last, rank, clock, border",
		},
		{
			"unknown input key", board("", "input: {run: ls, cwd: /}", ""),
			"panels.a.input.cwd: unknown key; " +
				"want one of run, refresh, settle, follow, last, through, stream, restart, cursor",
		},
		{
			"key set twice", "layout: {columns: [a, b]}\npanels:\n" +
				"  a: {show: list, input: {run: ls}}\n" +
				"  b:\n    show: feed\n    input: {follow: f}\n    show: list\n",
			"line 7: panels.b.show: set twice, first on line 5",
		},
		{"title not text", "title: [a]\n" + minimal, "title: want text; got a list"},
		{
			"missing layout", "panels: {}\n",
			"layout: missing; set columns or rows to the names of two panels",
		},
		{"no split", board("", "", "")[len("layout: {columns: [a, b]}"):], "layout: missing"},
		{
			"both splits", strings.Replace(board("", "", ""), "columns: [a, b]",
				"columns: [a, b], rows: [a, b]", 1),
			"layout: set one of columns and rows, not both",
		},
		{
			"neither split", strings.Replace(board("", "", ""), "columns: [a, b]", "first: 50%", 1),
			"layout: set one of columns and rows",
		},
		{
			"split not a list", strings.Replace(board("", "", ""), "[a, b]", "a", 1),
			`layout.columns: want a list; got "a"`,
		},
		{
			"three panels", strings.Replace(board("", "", ""), "[a, b]", "[a, b, c]", 1),
			"layout.columns: want two panel names; got 3",
		},
		{
			"one panel", strings.Replace(board("", "", ""), "[a, b]", "[a]", 1),
			"layout.columns: want two panel names; got 1",
		},
		{
			"empty panel name", strings.Replace(board("", "", ""), "[a, b]", "[a, '']", 1),
			"layout.columns: want two panel names; got an empty one",
		},
		{
			"same panel twice", strings.Replace(board("", "", ""), "[a, b]", "[a, a]", 1),
			`layout.columns: names panel "a" twice; want two different panels`,
		},
		{
			"panel name not text", strings.Replace(board("", "", ""), "[a, b]", "[a, [b]]", 1),
			"layout.columns: item 2: want text; got a list",
		},
		{
			"layout panel not defined",
			"layout: {columns: [a, c]}\npanels:\n  a: {show: list, input: {run: ls}}\n",
			`line 1: layout.columns: panel "c" is not defined under panels`,
		},
		{
			"panel not placed", board("", "", "") + "  c: {show: list, input: {run: ls}}\n",
			"panels.c: not in layout.columns, which places the board's two panels",
		},
		{
			"first too low",
			board("first: 9%", "", ""),
			`layout.first: want a whole percent from 10% to 90%, such as 50%; got "9%"`,
		},
		{"first too high", board("first: 91%", "", ""), `layout.first: want a whole percent`},
		{"first without sign", board("first: 50", "", ""), `layout.first: want a whole percent`},
		{"first not whole", board("first: 50.5%", "", ""), `layout.first: want a whole percent`},
		{"missing panels", "layout: {columns: [a, b]}\n", "panels: missing; define the two panels"},
		{
			"panels not a mapping", "layout: {columns: [a, b]}\npanels: [a, b]\n",
			"panels: want a mapping; got a list",
		},
		{
			"panel not a mapping", strings.Replace(board("", "", ""),
				"{show: list, input: {run: ls}}", "list", 1),
			`panels.a: want a mapping with the keys title, show, style, max, input, on; got "list"`,
		},
		{
			"missing show", strings.Replace(board("", "", ""), "show: list, ", "", 1),
			"panels.a.show: missing; set list, feed or text",
		},
		{
			"unknown show", strings.Replace(board("", "", ""), "show: list", "show: grid", 1),
			`panels.a.show: want one of list, feed, text; got "grid"`,
		},
		{
			"unknown card", board("", "style: {card: lines}", ""),
			`panels.a.style.card: want one of none, space, line, box; got "lines"`,
		},
		{
			"unknown newest", board("", "", "style: {newest: up}"),
			`panels.b.style.newest: want one of bottom, top; got "up"`,
		},
		{
			"unknown clock", board("", "", "style: {clock: iso}"),
			`panels.b.style.clock: want one of time, date-time; got "iso"`,
		},
		{
			"unknown border", board("", "style: {border: double}", ""),
			`panels.a.style.border: want one of none, line, rounded; got "double"`,
		},
		{
			"wrap-last not a bool", board("", "style: {wrap-last: yes}", ""),
			`panels.a.style.wrap-last: want true or false; got "yes"`,
		},
		{
			"rank not a bool", board("", "style: {rank: 1}", ""),
			`panels.a.style.rank: want true or false; got "1"`,
		},
		{
			"rank on a feed", board("", "", "style: {rank: true}"),
			"panels.b.style.rank: only a list panel takes rank, not a feed panel",
		},
		{
			"clock on a list", board("", "style: {clock: time}", ""),
			"panels.a.style.clock: only a feed panel takes clock, not a list panel",
		},
		{
			"max on a list", board("", "max: 10", ""),
			"panels.a.max: only a feed panel takes max, not a list panel",
		},
		{
			"max zero", board("", "", "max: 0"),
			`panels.b.max: want a whole number of at least 1; got "0"`,
		},
		{
			"max not a number", board("", "", "max: lots"),
			`panels.b.max: want a whole number of at least 1; got "lots"`,
		},
		{
			"max not whole", board("", "", "max: 1.5"),
			`panels.b.max: want a whole number of at least 1; got "1.5"`,
		},
		{
			"missing input", strings.Replace(board("", "", ""), ", input: {run: ls}", "", 1),
			"panels.a.input: missing; set run, follow or stream",
		},
		{
			"input sets neither", board("", "", "input: {last: 3}"),
			"panels.b.input: set one of run, follow and stream",
		},
		{
			"input sets both", board("", "input: {run: ls, follow: f}", ""),
			"panels.a.input: set only one of run, follow and stream; got run and follow",
		},
		{
			"last with run", board("", "input: {run: ls, last: 3}", ""),
			"panels.a.input.last: only follow takes last, not run",
		},
		{
			"through with run", board("", "input: {run: ls, through: cat}", ""),
			"panels.a.input.through: only follow takes through, not run",
		},
		{
			"last below zero", board("", "", "input: {follow: f, last: -1}"),
			`panels.b.input.last: want a whole number of at least 0; got "-1"`,
		},
		{
			"empty run string", board("", "input: {run: ''}", ""),
			"panels.a.input.run: want a shell line; got an empty string",
		},
		{
			"blank run string", board("", "input: {run: '  '}", ""),
			"panels.a.input.run: want a shell line; got an empty string",
		},
		{
			"empty run list", board("", "input: {run: []}", ""),
			"panels.a.input.run: want an argv list that starts with a program name",
		},
		{
			"empty program name", board("", "input: {run: ['', x]}", ""),
			"panels.a.input.run: want an argv list that starts with a program name",
		},
		{
			"run item not text", board("", "input: {run: [ls, {a: b}]}", ""),
			"panels.a.input.run: item 2: want text; got a mapping",
		},
		{
			"run a mapping", board("", "input: {run: {cmd: ls}}", ""),
			"panels.a.input.run: want a shell line or an argv list; got a mapping",
		},
		{
			"empty through", board("", "", "input: {follow: f, through: ''}"),
			"panels.b.input.through: want a shell line; got an empty string",
		},
		{
			"empty follow", board("", "", "input: {follow: ''}"),
			"panels.b.input.follow: want a file path; got an empty string",
		},
		{
			"follow a list", board("", "", "input: {follow: [f]}"),
			"panels.b.input.follow: want text; got a list",
		},
		{
			"input sets run and stream", board("", "input: {run: ls, stream: x}", ""),
			"panels.a.input: set only one of run, follow and stream; got run and stream",
		},
		{
			"input sets all three", board("", "input: {run: ls, follow: f, stream: x}", ""),
			"panels.a.input: set only one of run, follow and stream; got run, follow and stream",
		},
		{
			"refresh with follow", board("", "", "input: {follow: f, refresh: [{every: 5m}]}"),
			"panels.b.input.refresh: only run takes refresh, not follow",
		},
		{
			"refresh with stream", board("", "", "input: {stream: x, refresh: [{every: 5m}]}"),
			"panels.b.input.refresh: only run takes refresh, not stream",
		},
		{
			"settle with follow", board("", "", "input: {follow: f, settle: 1s}"),
			"panels.b.input.settle: only run takes settle, not follow",
		},
		{
			"settle with stream", board("", "", "input: {stream: x, settle: 1s}"),
			"panels.b.input.settle: only run takes settle, not stream",
		},
		{
			"settle without refresh", board("", "input: {run: ls, settle: 1s}", ""),
			"panels.a.input.settle: goes with refresh; set refresh or drop settle",
		},
		{
			"restart with run", board("", "input: {run: ls, restart: 5s}", ""),
			"panels.a.input.restart: only stream takes restart, not run",
		},
		{
			"restart with follow", board("", "", "input: {follow: f, restart: 5s}"),
			"panels.b.input.restart: only stream takes restart, not follow",
		},
		{
			"last with stream", board("", "", "input: {stream: x, last: 3}"),
			"panels.b.input.last: only follow takes last, not stream",
		},
		{
			"through with stream", board("", "", "input: {stream: x, through: cat}"),
			"panels.b.input.through: only follow takes through, not stream",
		},
		{
			"refresh a mapping", board("", "input: {run: ls, refresh: {every: 5m}}", ""),
			`panels.a.input.refresh: want a list of triggers, such as "- every: 5m"; got a mapping`,
		},
		{
			"refresh empty", board("", "input: {run: ls, refresh: []}", ""),
			"panels.a.input.refresh: want at least one trigger out of changed, stream, every; " +
				"got an empty list",
		},
		{
			"trigger not a mapping", board("", "input: {run: ls, refresh: [{every: 5m}, 5m]}", ""),
			"panels.a.input.refresh: item 2: want a mapping with one key out of " +
				`changed, stream, every; got "5m"`,
		},
		{
			"trigger with two keys",
			board("", "input: {run: ls, refresh: [{every: 5m, changed: f}]}", ""),
			"panels.a.input.refresh: item 1: want one key out of changed, stream, every; got 2",
		},
		{
			"trigger with no key", board("", "input: {run: ls, refresh: [{}]}", ""),
			"panels.a.input.refresh: item 1: want one key out of changed, stream, every; got 0",
		},
		{
			"unknown trigger", board("", "input: {run: ls, refresh: [{when: 5m}]}", ""),
			"panels.a.input.refresh.when: unknown key; want one of changed, stream, every",
		},
		{
			"trigger key twice", board("", "input: {run: ls, refresh: [{every: 5m, every: 1m}]}", ""),
			"panels.a.input.refresh.every: set twice",
		},
		{
			"changed empty string", board("", "input: {run: ls, refresh: [{changed: ''}]}", ""),
			"panels.a.input.refresh.changed: want a file or folder path; got an empty string",
		},
		{
			"changed list with an empty path",
			board("", "input: {run: ls, refresh: [{changed: [a, '']}]}", ""),
			"panels.a.input.refresh.changed: item 2: want a file or folder path; got an empty string",
		},
		{
			"changed empty list", board("", "input: {run: ls, refresh: [{changed: []}]}", ""),
			"panels.a.input.refresh.changed: want at least one path; got an empty list",
		},
		{
			"changed nothing", board("", "input: {run: ls, refresh: [{changed: ~}]}", ""),
			"panels.a.input.refresh.changed: want a path or a list of paths; got nothing",
		},
		{
			"changed a mapping", board("", "input: {run: ls, refresh: [{changed: {a: b}}]}", ""),
			"panels.a.input.refresh.changed: want a path or a list of paths; got a mapping",
		},
		{
			"changed item not text", board("", "input: {run: ls, refresh: [{changed: [[a]]}]}", ""),
			"panels.a.input.refresh.changed: item 1: want text; got a list",
		},
		{
			"refresh stream empty", board("", "input: {run: ls, refresh: [{stream: ''}]}", ""),
			"panels.a.input.refresh.stream: want a shell line; got an empty string",
		},
		{
			"every without a unit", board("", "input: {run: ls, refresh: [{every: 5}]}", ""),
			`panels.a.input.refresh.every: add a unit to "5", such as ms, s or m`,
		},
		{
			"every a fraction without a unit",
			board("", "input: {run: ls, refresh: [{every: 1.5}]}", ""),
			`panels.a.input.refresh.every: add a unit to "1.5", such as ms, s or m`,
		},
		{
			"every below 1s", board("", "input: {run: ls, refresh: [{every: 500ms}]}", ""),
			`panels.a.input.refresh.every: want a duration of at least 1s; got "500ms"`,
		},
		{
			"every below zero", board("", "input: {run: ls, refresh: [{every: -5s}]}", ""),
			`panels.a.input.refresh.every: want a duration of at least 1s; got "-5s"`,
		},
		{
			"every not a duration", board("", "input: {run: ls, refresh: [{every: soon}]}", ""),
			`panels.a.input.refresh.every: want a duration such as 200ms, 5s or 5m; got "soon"`,
		},
		{
			"every a list", board("", "input: {run: ls, refresh: [{every: [5m]}]}", ""),
			"panels.a.input.refresh.every: want a duration such as 200ms, 5s or 5m; got a list",
		},
		{
			"every nothing", board("", "input: {run: ls, refresh: [{every: ~}]}", ""),
			"panels.a.input.refresh.every: want a duration such as 200ms, 5s or 5m; got nothing",
		},
		{
			"settle 0 without a unit",
			board("", "input: {run: ls, refresh: [{every: 5m}], settle: 0}", ""),
			`panels.a.input.settle: add a unit to "0", such as ms, s or m`,
		},
		{
			"settle above 10s", board("", "input: {run: ls, refresh: [{every: 5m}], settle: 11s}", ""),
			`panels.a.input.settle: want a duration from 0s to 10s; got "11s"`,
		},
		{
			"settle below zero", board("", "input: {run: ls, refresh: [{every: 5m}], settle: -1ms}", ""),
			`panels.a.input.settle: want a duration from 0s to 10s; got "-1ms"`,
		},
		{
			"empty stream", board("", "", "input: {stream: ''}"),
			"panels.b.input.stream: want a shell line; got an empty string",
		},
		{
			"stream a mapping", board("", "", "input: {stream: {cmd: x}}"),
			"panels.b.input.stream: want a shell line or an argv list; got a mapping",
		},
		{
			"restart below 1s", board("", "", "input: {stream: x, restart: 500ms}"),
			`panels.b.input.restart: want a duration of at least 1s; got "500ms"`,
		},
		{
			"restart without a unit", board("", "", "input: {stream: x, restart: 5}"),
			`panels.b.input.restart: add a unit to "5", such as ms, s or m`,
		},
		{
			"on on a feed", board("", "", "on: {open: {run: x}}"),
			"panels.b.on: only a list panel takes on, not a feed panel",
		},
		{
			"empty on on a feed", board("", "", "on: {}"),
			"panels.b.on: only a list panel takes on, not a feed panel",
		},
		{"on a list", board("", "on: [open]", ""), "panels.a.on: want a mapping; got a list"},
		{"on text", board("", "on: open", ""), `panels.a.on: want a mapping; got "open"`},
		{
			"event a command", board("", "on: {open: [gh, pr]}", ""),
			"panels.a.on.open: want a mapping with the keys run, popup; got a list",
		},
		{
			"event nothing", board("", "on: {open: ~}", ""),
			"panels.a.on.open: want a mapping with the keys run, popup; got nothing",
		},
		{
			"event run nothing", board("", "on: {open: {run: ~}}", ""),
			"panels.a.on.open: set one of run and popup",
		},
		{
			"empty popup string", board("", "on: {open: {popup: ''}}", ""),
			"panels.a.on.open.popup: want a shell line; got an empty string",
		},
		{
			"empty event run list", board("", "on: {open: {run: []}}", ""),
			"panels.a.on.open.run: want an argv list that starts with a program name",
		},
		{
			"popup a mapping", board("", "on: {open: {popup: {cmd: x}}}", ""),
			"panels.a.on.open.popup: want a shell line or an argv list; got a mapping",
		},
		{
			"cursor on a list", board("", "input: {run: ls, cursor: b}", ""),
			"panels.a.input.cursor: only a text panel takes cursor, not a list panel",
		},
		{
			"cursor alone on a list", board("", "input: {cursor: b}", ""),
			"panels.a.input.cursor: only a text panel takes cursor, not a list panel",
		},
		{
			"cursor on a feed", board("", "", "input: {follow: f, cursor: a}"),
			"panels.b.input.cursor: only a text panel takes cursor, not a feed panel",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { checkParseError(t, tc.data, tc.want) })
	}
}

// checkParseError checks that Parse fails on data with an error that wraps
// ErrInvalid and contains want.
func checkParseError(t *testing.T, data, want string) {
	t.Helper()
	_, err := Parse([]byte(data), dir)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Parse error = %v, want one that wraps ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("Parse error =\n%v\nwant it to contain\n%s", err, want)
	}
}

func TestParseTextPanelErrors(t *testing.T) {
	notText := func(key, takers string) string {
		return "only a " + takers + " panel takes " + key + ", not a text panel"
	}
	tests := []struct {
		name string
		data string
		want string
	}{
		{"missing input", pair(listA, "show: text"), "panels.b.input: missing; set run and cursor"},
		{
			"missing cursor", pair(listA, "show: text, input: {run: cat}"),
			"panels.b.input.cursor: missing; " +
				"set the name of the list panel whose cursor card this panel shows",
		},
		{
			"null cursor", pair(listA, "show: text, input: {run: cat, cursor: ~}"),
			"panels.b.input.cursor: missing",
		},
		{
			"missing run", pair(listA, "show: text, input: {cursor: a}"),
			"panels.b.input.run: missing; set the command whose output this panel shows",
		},
		{
			"empty run", pair(listA, "show: text, input: {run: '', cursor: a}"),
			"panels.b.input.run: want a shell line; got an empty string",
		},
		{
			"unknown input key", textBoard("", "cwd: /"),
			"panels.b.input.cwd: unknown key; " +
				"want one of run, refresh, settle, follow, last, through, stream, restart, cursor",
		},
		{
			"follow instead of run", pair(listA, "show: text, input: {follow: f, cursor: a}"),
			"panels.b.input.follow: " + notText("follow", "list or feed"),
		},
		{
			"stream instead of run", pair(listA, "show: text, input: {stream: x, cursor: a}"),
			"panels.b.input.stream: " + notText("stream", "list or feed"),
		},
		{
			"refresh", textBoard("", "refresh: [{every: 5m}]"),
			"panels.b.input.refresh: " + notText("refresh", "list or feed"),
		},
		{
			"settle",
			textBoard("", "settle: 1s"),
			"panels.b.input.settle: " + notText("settle", "list or feed"),
		},
		{
			"restart", textBoard("", "restart: 5s"),
			"panels.b.input.restart: " + notText("restart", "list or feed"),
		},
		{
			"last",
			textBoard("", "last: 3"),
			"panels.b.input.last: " + notText("last", "list or feed"),
		},
		{
			"through", textBoard("", "through: cat"),
			"panels.b.input.through: " + notText("through", "list or feed"),
		},
		{
			"empty cursor", pair(listA, "show: text, input: {run: cat, cursor: ''}"),
			"panels.b.input.cursor: want a panel name; got an empty string",
		},
		{
			"cursor a list", pair(listA, "show: text, input: {run: cat, cursor: [a]}"),
			"panels.b.input.cursor: want text; got a list",
		},
		{
			"cursor names no panel", pair(listA, "show: text, input: {run: cat, cursor: c}"),
			`panels.b.input.cursor: panel "c" is not in layout.columns; ` +
				`want "a", the list panel beside this one`,
		},
		{
			"cursor names its own panel", pair(listA, "show: text, input: {run: cat, cursor: b}"),
			`panels.b.input.cursor: names this panel; want "a", the list panel beside it`,
		},
		{
			"cursor names a feed", pair(feedA, textB),
			`panels.b.input.cursor: panel "a" beside this one shows feed; ` +
				"a text panel follows the cursor of a list panel",
		},
		{
			"cursor beside a feed names no panel", pair(feedA, "show: text, input: {run: cat, cursor: c}"),
			`panels.b.input.cursor: panel "a" beside this one shows feed`,
		},
		{
			"two text panels", pair("show: text, input: {run: cat, cursor: b}", textB),
			`panels.a.input.cursor: panel "b" shows text too; ` +
				"a text panel follows the cursor of a list panel, so at most one panel shows text",
		},
		{
			"two text panels, one naming itself", pair("show: text, input: {run: cat, cursor: a}", textB),
			`panels.a.input.cursor: panel "b" shows text too`,
		},
		{
			"card",
			textBoard("style: {card: line}", ""),
			"panels.b.style.card: " + notText("card", "list or feed"),
		},
		{
			"newest", textBoard("style: {newest: top}", ""),
			"panels.b.style.newest: " + notText("newest", "list or feed"),
		},
		{
			"wrap-last", textBoard("style: {wrap-last: true}", ""),
			"panels.b.style.wrap-last: " + notText("wrap-last", "list or feed"),
		},
		{
			"rank",
			textBoard("style: {rank: true}", ""),
			"panels.b.style.rank: " + notText("rank", "list"),
		},
		{
			"clock",
			textBoard("style: {clock: time}", ""),
			"panels.b.style.clock: " + notText("clock", "feed"),
		},
		{"max", textBoard("max: 10", ""), "panels.b.max: " + notText("max", "feed")},
		{"on", textBoard("on: {open: {run: x}}", ""), "panels.b.on: " + notText("on", "list")},
		{
			"unknown border", textBoard("style: {border: double}", ""),
			`panels.b.style.border: want one of none, line, rounded; got "double"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { checkParseError(t, tc.data, tc.want) })
	}
}

func TestParseCursorErrorNamesLineAndKeys(t *testing.T) {
	head := "layout:\n  columns: [needs, detail]\npanels:\n  needs:\n"
	tests := []struct {
		name   string
		needs  string
		detail string
		want   string
	}{
		{
			"beside a feed", "    show: feed\n    input: {follow: f}\n",
			"    show: text\n    input:\n      run: cat\n      cursor: needs\n",
			`line 11: panels.detail.input.cursor: panel "needs" beside this one shows feed; ` +
				"a text panel follows the cursor of a list panel",
		},
		{
			"missing cursor", "    show: list\n    input: {run: ls}\n",
			"    show: text\n    input:\n      run: cat\n",
			"line 9: panels.detail.input.cursor: missing; " +
				"set the name of the list panel whose cursor card this panel shows",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(head+tc.needs+"  detail:\n"+tc.detail), dir)
			want := "boardconfig: invalid board file: " + tc.want
			if err == nil || err.Error() != want {
				t.Errorf("Parse error =\n%v\nwant\n%s", err, want)
			}
		})
	}
}

func TestParseErrorNamesLineAndKeys(t *testing.T) {
	data := minimal + "  c:\n    show: feed\n    input: {}\n"
	data = strings.Replace(data, "rows: [a, b]", "rows: [a, c]", 1)
	data = strings.Replace(
		data,
		"  b:\n    show: feed\n    input:\n      follow: /var/log/cards.jsonl\n",
		"",
		1,
	)
	_, err := Parse([]byte(data), dir)
	want := "boardconfig: invalid board file: line 10: panels.c.input: set one of run, follow and stream"
	if err == nil || err.Error() != want {
		t.Errorf("Parse error =\n%v\nwant\n%s", err, want)
	}
}

func TestParseTriggerErrorNamesItsLine(t *testing.T) {
	head := "layout:\n  rows: [a, b]\npanels:\n  a:\n    show: list\n    input:\n" +
		"      run: ls\n      refresh:\n        - every: 5m\n"
	tail := "  b:\n    show: feed\n    input:\n      stream: x\n"
	tests := []struct {
		name string
		item string
		want string
	}{
		{
			"bad value", "        - every: 5\n",
			`line 10: panels.a.input.refresh.every: add a unit to "5", such as ms, s or m`,
		},
		{
			"bad item", "        - 5m\n",
			"line 10: panels.a.input.refresh: item 2: want a mapping with one key out of " +
				`changed, stream, every; got "5m"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(head+tc.item+tail), dir)
			want := "boardconfig: invalid board file: " + tc.want
			if err == nil || err.Error() != want {
				t.Errorf("Parse error =\n%v\nwant\n%s", err, want)
			}
		})
	}
}

func TestParseEventErrorNamesLineAndKeys(t *testing.T) {
	head := "layout:\n  rows: [a, b]\npanels:\n  a:\n    show: list\n    input: {run: ls}\n" +
		"    on:\n"
	tail := "  b:\n    show: feed\n    input: {follow: f}\n"
	tests := []struct {
		name string
		on   string
		want string
	}{
		{
			"sets neither", "      open: {}\n",
			"line 8: panels.a.on.open: set one of run and popup",
		},
		{
			"sets both", "      open: {run: x, popup: y}\n",
			"line 8: panels.a.on.open: set one of run and popup, not both",
		},
		{
			"unknown key", "      open:\n        popup: x\n        cwd: /\n",
			"line 10: panels.a.on.open.cwd: unknown key; want one of run, popup",
		},
		{
			"empty name", "      open: {run: x}\n      '': {popup: y}\n",
			"line 9: panels.a.on: want an event name; got an empty one",
		},
		{
			"name set twice", "      open: {run: x}\n      open: {popup: y}\n",
			"line 9: panels.a.on.open: set twice, first on line 8",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(head+tc.on+tail), dir)
			want := "boardconfig: invalid board file: " + tc.want
			if err == nil || err.Error() != want {
				t.Errorf("Parse error =\n%v\nwant\n%s", err, want)
			}
		})
	}
}

func TestParseSanitizesDrawnText(t *testing.T) {
	data := "title: \"pr\\e[2Jinbox\"\n" +
		"layout: {columns: [\"n\\tx\", b]}\n" +
		"panels:\n" +
		"  \"n\\tx\": {show: list, input: {run: ls}}\n" +
		"  b: {title: \"b\\x9b31m\", show: feed, input: {follow: f}}\n"
	cfg := mustParse(t, data)
	if cfg.Title != "pr [2Jinbox" {
		t.Errorf("Title = %q, want the escape replaced with a space", cfg.Title)
	}
	if p := cfg.Panels[0]; p.Name != "n\tx" || p.Title != "n x" {
		t.Errorf("panel 1 Name, Title = %q, %q; want the name verbatim and its title sanitized",
			p.Name, p.Title)
	}
	if got := cfg.Panels[1].Title; got != "b 31m" {
		t.Errorf("panel 2 Title = %q, want the C1 CSI replaced with a space", got)
	}
}

func TestCommandArgv(t *testing.T) {
	tests := []struct {
		name string
		cmd  Command
		want []string
	}{
		{"list as is", Command{Args: []string{"list.sh", "--cards", "a b"}}, []string{
			"list.sh", "--cards", "a b",
		}},
		{"string through sh", Command{Line: "jq -c . | head"}, []string{
			"sh", "-c", "jq -c . | head",
		}},
		{"zero", Command{}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cmd.Argv(); !slices.Equal(got, tc.want) {
				t.Errorf("Argv = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCommandArgvIsACopy(t *testing.T) {
	c := Command{Args: []string{"ls"}}
	c.Argv()[0] = "rm"
	if c.Args[0] != "ls" {
		t.Errorf("Args[0] = %q after a change to Argv, want ls", c.Args[0])
	}
}

func TestParseCommandForms(t *testing.T) {
	tests := []struct {
		name string
		run  string
		want Command
	}{
		{"plain string", "run: list.sh needs", Command{Line: "list.sh needs"}},
		{"quoted string", `run: "a | b"`, Command{Line: "a | b"}},
		{"flow list", `run: [list.sh, "--cards needs"]`, Command{
			Args: []string{"list.sh", "--cards needs"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mustParse(t, board("", "input: {"+tc.run+"}", ""))
			if got := cfg.Panels[0].Input.Run; !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("Run = %#v, want %#v", *got, tc.want)
			}
		})
	}
}

func TestParseFollowPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	tests := []struct {
		follow string
		want   string
	}{
		{"events.jsonl", "/boards/events.jsonl"},
		{"logs/../events.jsonl", "/boards/events.jsonl"},
		{"../events.jsonl", "/events.jsonl"},
		{"/var/log/events.jsonl", "/var/log/events.jsonl"},
		{"~/logs/events.jsonl", filepath.Join(home, "logs", "events.jsonl")},
		{"~user/events.jsonl", "/boards/~user/events.jsonl"},
	}
	for _, tc := range tests {
		t.Run(tc.follow, func(t *testing.T) {
			cfg := mustParse(t, board("", "", "input: {follow: '"+tc.follow+"'}"))
			if got := cfg.Panels[1].Input.Follow.Path; got != tc.want {
				t.Errorf("Path = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseChangedPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	tests := []struct {
		changed string
		want    []string
	}{
		{"inbox.json", []string{"/boards/inbox.json"}},
		{"state/", []string{"/boards/state"}},
		{"../shared/", []string{"/shared"}},
		{"/var/run/cards/", []string{"/var/run/cards"}},
		{"'~/inbox/'", []string{filepath.Join(home, "inbox")}},
		{"[a, ./a, a/, b]", []string{"/boards/a", "/boards/b"}},
		{"['/', '~/']", []string{"/", home}},
	}
	for _, tc := range tests {
		t.Run(tc.changed, func(t *testing.T) {
			cfg := mustParse(
				t,
				board("", "input: {run: ls, refresh: [{changed: "+tc.changed+"}]}", ""),
			)
			if got := cfg.Panels[0].Input.Refresh.Changed; !slices.Equal(got, tc.want) {
				t.Errorf("Changed = %q, want %q", got, tc.want)
			}
		})
	}
}

func writeBoard(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "board.yaml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadRecordsDirAndResolvesAgainstIt(t *testing.T) {
	path := writeBoard(t, fullExample)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	wantDir := filepath.Dir(path)
	if cfg.Dir != wantDir {
		t.Errorf("Dir = %q, want %q", cfg.Dir, wantDir)
	}
	if got, want := cfg.Panels[1].Input.Follow.Path, filepath.Join(wantDir, "events.jsonl"); got != want {
		t.Errorf("follow Path = %q, want %q", got, want)
	}
}

func TestLoadResolvesChangedAgainstDir(t *testing.T) {
	path := writeBoard(t, triggersExample)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	d := filepath.Dir(path)
	want := []string{filepath.Join(d, "inbox.json"), filepath.Join(d, "state")}
	if got := cfg.Panels[0].Input.Refresh.Changed; !slices.Equal(got, want) {
		t.Errorf("Changed = %q, want %q", got, want)
	}
}

func TestLoadRelativePathGivesAbsoluteDir(t *testing.T) {
	path := writeBoard(t, minimal)
	t.Chdir(filepath.Dir(path))
	cfg, err := Load("board.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !filepath.IsAbs(cfg.Dir) || filepath.Base(cfg.Dir) != filepath.Base(filepath.Dir(path)) {
		t.Errorf("Dir = %q, want the absolute directory of %s", cfg.Dir, path)
	}
}

func TestLoadErrors(t *testing.T) {
	t.Run("missing file is no invalid file", func(t *testing.T) {
		_, err := Load(filepath.Join(t.TempDir(), "none.yaml"))
		if !errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrInvalid) {
			t.Errorf("Load error = %v, want a not-exist error that is not ErrInvalid", err)
		}
	})
	t.Run("invalid file names the file", func(t *testing.T) {
		path := writeBoard(t, "layout: {}\n")
		_, err := Load(path)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("Load error = %v, want ErrInvalid", err)
		}
		want := "boardconfig: invalid board file: " + path +
			": line 1: layout: set one of columns and rows"
		if err.Error() != want {
			t.Errorf("Load error =\n%v\nwant\n%s", err, want)
		}
	})
}
