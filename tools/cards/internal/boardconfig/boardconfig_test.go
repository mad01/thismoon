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

// board returns a board file whose panel a is a list and panel b a feed,
// with the flow-mapping entries in a and b added to each panel and
// layoutExtra added to the layout. A panel whose entries set no input runs
// ls (a) or follows f (b).
func board(layoutExtra, a, b string) string {
	join := func(parts ...string) string {
		return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), ", ")
	}
	panel := func(show, input, extra string) string {
		if strings.Contains(extra, "input:") {
			input = ""
		}
		return "{" + join("show: "+show, input, extra) + "}"
	}
	return "layout: {" + join("columns: [a, b]", layoutExtra) + "}\n" +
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
			"panels.a.input.cwd: unknown key; want one of run, follow, last, through",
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
			`panels.a: want a mapping with the keys title, show, style, max, input; got "list"`,
		},
		{
			"missing show", strings.Replace(board("", "", ""), "show: list, ", "", 1),
			"panels.a.show: missing; set list or feed",
		},
		{
			"unknown show", strings.Replace(board("", "", ""), "show: list", "show: grid", 1),
			`panels.a.show: want one of list, feed; got "grid"`,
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
			"panels.b.style.rank: only a list panel takes rank, not a feed",
		},
		{
			"clock on a list", board("", "style: {clock: time}", ""),
			"panels.a.style.clock: only a feed panel takes clock, not a list",
		},
		{
			"max on a list", board("", "max: 10", ""),
			"panels.a.max: only a feed panel takes max, not a list",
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
			"panels.a.input: missing; set run or follow",
		},
		{
			"input sets neither", board("", "", "input: {last: 3}"),
			"panels.b.input: set one of run and follow",
		},
		{
			"input sets both", board("", "input: {run: ls, follow: f}", ""),
			"panels.a.input: set one of run and follow, not both",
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
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.data), dir)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Parse error = %v, want one that wraps ErrInvalid", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse error =\n%v\nwant it to contain\n%s", err, tc.want)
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
	want := "boardconfig: invalid board file: line 10: panels.c.input: set one of run and follow"
	if err == nil || err.Error() != want {
		t.Errorf("Parse error =\n%v\nwant\n%s", err, want)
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
