package boardconfig

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mad01/thismoon/tools/cards/internal/feedstore"
	"github.com/mad01/thismoon/tools/cards/internal/feedview"
	"github.com/mad01/thismoon/tools/cards/internal/order"
	"github.com/mad01/thismoon/tools/cards/internal/protocol"
	"github.com/mad01/thismoon/tools/cards/internal/render"
)

const (
	// defaultFirst is the first panel's share of the split, in percent,
	// when the file sets none: an even split.
	defaultFirst = 50
	// minFirst and maxFirst bound the first panel's share, in percent, so
	// each panel keeps room to draw.
	minFirst = 10
	maxFirst = 90
	// listCard and feedCard are the card styles a list and a feed panel
	// take when the file sets none: the defaults of cards list and cards
	// feed (listStyle and feedStyle in internal/cli).
	listCard = render.CardSpace
	feedCard = render.CardNone
	// defaultSettle is how long a burst of refresh triggers is gathered
	// into one run when the file sets none; maxSettle is the most it takes.
	defaultSettle = 200 * time.Millisecond
	maxSettle     = 10 * time.Second
	// minEvery and minRestart are the least time between timed runs and
	// before an ended stream starts again, so neither spins.
	minEvery   = time.Second
	minRestart = time.Second
)

// inputKind is a kind of input: its key and the keys that go with it alone.
type inputKind struct {
	name string
	keys []string
}

// inputKinds are the kinds of input, in the order errors name them.
var inputKinds = []inputKind{
	{"run", []string{"refresh", "settle"}},
	{"follow", []string{"last", "through"}},
	{"stream", []string{"restart"}},
}

// triggerKeys are the kinds of refresh trigger, one per item of the list.
var triggerKeys = []string{"changed", "stream", "every"}

// eventKinds are the keys of an event, one of which it sets, in the order
// errors name them.
var eventKinds = []string{"run", "popup"}

// layout is the layout mapping of a file, checked.
type layout struct {
	split Split
	first int
	// names are the two panels, in order.
	names [2]string
	// at is the place of the list that names them.
	at at
}

// cursorRef is the cursor key of a text panel's input as written: the panel
// name it holds and its place. parsePanels resolves it to a Cursor once both
// panels are read.
type cursorRef struct {
	name string
	at   at
}

// parse checks data and builds the Config, with dir as its directory. Its
// errors name the line and keys at fault, and do not wrap ErrInvalid.
func parse(data []byte, dir string) (Config, error) {
	root, err := document(data)
	if err != nil {
		return Config{}, err
	}
	m, err := field{at: at{line: root.Line}, node: root}.fields("title", "layout", "panels")
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Dir: dir}
	if v, ok := m.values["title"]; ok {
		title, err := v.text()
		if err != nil {
			return Config{}, err
		}
		cfg.Title = protocol.Sanitize(title)
	}
	v, err := m.require("layout", "set columns or rows to the names of two panels")
	if err != nil {
		return Config{}, err
	}
	l, err := parseLayout(v)
	if err != nil {
		return Config{}, err
	}
	cfg.Split, cfg.First = l.split, l.first
	if v, err = m.require("panels", "define the two panels the layout names"); err != nil {
		return Config{}, err
	}
	if cfg.Panels, err = parsePanels(v, l, dir); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// document returns the root of the one YAML document in data.
func document(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) || err == nil && len(doc.Content) == 0 {
		return nil, errors.New("the file is empty; want layout and panels")
	}
	if err != nil {
		return nil, err
	}
	var next yaml.Node
	if err := dec.Decode(&next); err == nil {
		return nil, at{line: next.Line}.errorf("a second YAML document; a board file holds one")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return deref(doc.Content[0]), nil
}

// parseLayout reads the layout mapping: the split, the names of its two
// panels, and the share of the first.
func parseLayout(v field) (layout, error) {
	m, err := v.fields("columns", "rows", "first")
	if err != nil {
		return layout{}, err
	}
	l := layout{first: defaultFirst}
	cols, hasCols := m.values["columns"]
	rows, hasRows := m.values["rows"]
	switch {
	case hasCols && hasRows:
		return layout{}, v.at.errorf("set one of columns and rows, not both")
	case hasCols:
		l.split, l.at = Columns, cols.at
		err = l.setNames(cols)
	case hasRows:
		l.split, l.at = Rows, rows.at
		err = l.setNames(rows)
	default:
		return layout{}, v.at.errorf("set one of columns and rows")
	}
	if err != nil {
		return layout{}, err
	}
	if f, ok := m.values["first"]; ok {
		if l.first, err = parseFirst(f); err != nil {
			return layout{}, err
		}
	}
	return l, nil
}

// setNames sets l's names from the list v: two different panel names.
func (l *layout) setNames(v field) error {
	names, err := v.texts()
	if err != nil {
		return err
	}
	switch {
	case len(names) != 2:
		return v.at.errorf("want two panel names; got %d", len(names))
	case slices.Contains(names, ""):
		return v.at.errorf("want two panel names; got an empty one")
	case names[0] == names[1]:
		return v.at.errorf("names panel %q twice; want two different panels", names[0])
	}
	l.names = [2]string(names)
	return nil
}

// parseFirst reads the first panel's share: a whole percent from minFirst
// to maxFirst, written with its percent sign.
func parseFirst(v field) (int, error) {
	s, err := v.text()
	if err != nil {
		return 0, err
	}
	digits, hasSign := strings.CutSuffix(s, "%")
	n, err := strconv.Atoi(digits)
	if !hasSign || err != nil || n < minFirst || n > maxFirst {
		return 0, v.at.errorf("want a whole percent from %d%% to %d%%, such as 50%%; got %q",
			minFirst, maxFirst, s)
	}
	return n, nil
}

// parsePanels reads the panels mapping, which must define the two panels
// l names and no other, and returns them in l's order. A text panel's
// cursor must name the other panel, a list.
func parsePanels(v field, l layout, dir string) ([2]Panel, error) {
	var out [2]Panel
	es, err := v.entries()
	if err != nil {
		return out, err
	}
	var defined [2]bool
	var cursors [2]cursorRef
	for _, e := range es {
		i := slices.Index(l.names[:], e.key)
		if i < 0 {
			return out, e.at.errorf("not in %s, which places the board's two panels", l.at.path)
		}
		if out[i], cursors[i], err = parsePanel(e.key, e.field, dir); err != nil {
			return out, err
		}
		defined[i] = true
	}
	for i, name := range l.names {
		if !defined[i] {
			return out, l.at.errorf("panel %q is not defined under panels", name)
		}
	}
	for i := range out {
		if out[i].Show != ShowText {
			continue
		}
		j, err := resolveCursor(cursors[i], i, out, l)
		if err != nil {
			return out, err
		}
		out[i].Input.Cursor = &Cursor{Panel: j}
	}
	return out, nil
}

// resolveCursor returns the index of the panel that c, the cursor of text
// panel i, follows: the other panel, which must be a list. It checks the
// other panel's show before the name c holds, since no name fits when that
// panel is no list.
func resolveCursor(c cursorRef, i int, panels [2]Panel, l layout) (int, error) {
	j := 1 - i
	other := panels[j]
	switch {
	case other.Show == ShowText:
		return 0, c.at.errorf("panel %q shows text too; a text panel follows the cursor of "+
			"a list panel, so at most one panel shows text", other.Name)
	case other.Show != ShowList:
		return 0, c.at.errorf("panel %q beside this one shows %s; a text panel follows the "+
			"cursor of a list panel", other.Name, other.Show)
	case c.name == l.names[i]:
		return 0, c.at.errorf("names this panel; want %q, the list panel beside it", other.Name)
	case c.name != other.Name:
		return 0, c.at.errorf("panel %q is not in %s; want %q, the list panel beside this one",
			c.name, l.at.path, other.Name)
	}
	return j, nil
}

// parsePanel reads the panel named name from v. For a text panel it also
// returns the cursor key as written, for parsePanels to resolve.
func parsePanel(name string, v field, dir string) (Panel, cursorRef, error) {
	m, err := v.fields("title", "show", "style", "max", "input", "on")
	if err != nil {
		return Panel{}, cursorRef{}, err
	}
	p := Panel{Name: name}
	show, err := m.require("show", "set "+orList(showNames[:]))
	if err != nil {
		return Panel{}, cursorRef{}, err
	}
	if err := show.enum(&p.Show, showNames[:]); err != nil {
		return Panel{}, cursorRef{}, err
	}
	title := ""
	if t, ok := m.values["title"]; ok {
		if title, err = t.text(); err != nil {
			return Panel{}, cursorRef{}, err
		}
	}
	p.Title = protocol.Sanitize(cmp.Or(title, name))
	if p.Style, err = parseStyle(m, p.Show); err != nil {
		return Panel{}, cursorRef{}, err
	}
	if p.Max, err = parseMax(m, p.Show); err != nil {
		return Panel{}, cursorRef{}, err
	}
	var cursor cursorRef
	if p.Input, cursor, err = parseInput(m, p.Show, dir); err != nil {
		return Panel{}, cursorRef{}, err
	}
	if p.On, err = parseOn(m, p.Show); err != nil {
		return Panel{}, cursorRef{}, err
	}
	return p, cursor, nil
}

// onlyFor returns an error when m holds key and show is not one of takers,
// the shows whose panels take key.
func onlyFor(m mapping, key string, show Show, takers ...Show) error {
	names := make([]string, len(takers))
	for i, t := range takers {
		names[i] = t.String()
	}
	why := fmt.Sprintf("only a %s panel takes %s, not a %s panel", orList(names), key, show)
	return m.only(key, slices.Contains(takers, show), why)
}

// parseStyle reads the style of a panel that shows show from the panel
// mapping m, starting from the defaults of its mode. A text panel takes
// border only.
func parseStyle(m mapping, show Show) (Style, error) {
	s := Style{Border: BorderLine}
	switch show {
	case ShowList:
		s.Card = listCard
	case ShowFeed:
		s.Card = feedCard
	}
	v, ok := m.values["style"]
	if !ok {
		return s, nil
	}
	sm, err := v.fields("card", "newest", "wrap-last", "rank", "clock", "border")
	if err != nil {
		return Style{}, err
	}
	listOrFeed := []Show{ShowList, ShowFeed}
	sets := []struct {
		key   string
		shows []Show // the shows whose panels take key
		set   func(field) error
	}{
		{"card", listOrFeed, func(v field) error {
			return v.enum(&s.Card, render.CardStyleNames())
		}},
		{"newest", listOrFeed, func(v field) error { return v.enum(&s.Newest, order.Names()) }},
		{"wrap-last", listOrFeed, func(v field) error { return v.boolean(&s.WrapLast) }},
		{"rank", []Show{ShowList}, func(v field) error { return v.boolean(&s.Rank) }},
		{"clock", []Show{ShowFeed}, func(v field) error {
			return v.enum(&s.Clock, feedview.ClockNames())
		}},
		{"border", []Show{ShowList, ShowFeed, ShowText}, func(v field) error {
			return v.enum(&s.Border, borderNames[:])
		}},
	}
	for _, k := range sets {
		if err := onlyFor(sm, k.key, show, k.shows...); err != nil {
			return Style{}, err
		}
		if v, ok := sm.values[k.key]; ok {
			if err := k.set(v); err != nil {
				return Style{}, err
			}
		}
	}
	return s, nil
}

// parseMax reads how many entries a panel that shows show keeps, from the
// panel mapping m: feedstore.DefaultMax unless set, and 0 for a list or text
// panel.
func parseMax(m mapping, show Show) (int, error) {
	if err := onlyFor(m, "max", show, ShowFeed); err != nil {
		return 0, err
	}
	if show != ShowFeed {
		return 0, nil
	}
	n := feedstore.DefaultMax
	if v, ok := m.values["max"]; ok {
		if err := v.count(&n, 1); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// parseOn reads the events of a panel that shows show, from the panel
// mapping m: a mapping from an event name to an event. It returns nil when
// the panel sets none.
func parseOn(m mapping, show Show) (map[string]Event, error) {
	if err := onlyFor(m, "on", show, ShowList); err != nil {
		return nil, err
	}
	v, ok := m.values["on"]
	if !ok {
		return nil, nil
	}
	es, err := v.entries()
	if err != nil {
		return nil, err
	}
	if len(es) == 0 {
		return nil, nil
	}
	on := make(map[string]Event, len(es))
	for _, e := range es {
		if e.key == "" {
			return nil, at{path: v.at.path, line: e.at.line}.errorf(
				"want an event name; got an empty one")
		}
		if on[e.key], err = parseEvent(e.field); err != nil {
			return nil, err
		}
	}
	return on, nil
}

// parseEvent reads the event v holds: a command to run in the background or
// to start as a popup.
func parseEvent(v field) (Event, error) {
	m, err := v.fields(eventKinds...)
	if err != nil {
		return Event{}, err
	}
	kind, err := pickOne(v, m, eventKinds)
	if err != nil {
		return Event{}, err
	}
	c, err := m.values[kind].command()
	if err != nil {
		return Event{}, err
	}
	if kind == "popup" {
		return Event{Popup: c}, nil
	}
	return Event{Run: c}, nil
}

// parseInput reads the input of a panel that shows show, from the panel
// mapping pm. For a text panel it also returns the cursor key as written.
// Relative paths resolve against dir.
func parseInput(pm mapping, show Show, dir string) (Input, cursorRef, error) {
	hint := "set run, follow or stream"
	if show == ShowText {
		hint = "set run and cursor"
	}
	v, err := pm.require("input", hint)
	if err != nil {
		return Input{}, cursorRef{}, err
	}
	m, err := v.fields(inputKeys()...)
	if err != nil {
		return Input{}, cursorRef{}, err
	}
	if show == ShowText {
		return parseTextInput(m)
	}
	if err := onlyFor(m, "cursor", show, ShowText); err != nil {
		return Input{}, cursorRef{}, err
	}
	in, err := parseKind(v, m, dir)
	return in, cursorRef{}, err
}

// inputKeys returns the keys of an input mapping: each kind of input and the
// keys that go with it alone, then cursor, which a text panel's input takes.
func inputKeys() []string {
	var keys []string
	for _, k := range inputKinds {
		keys = append(append(keys, k.name), k.keys...)
	}
	return append(keys, "cursor")
}

// parseTextInput reads a text panel's input from the input mapping m: the
// command to run for the cursor card, and the cursor key as written.
func parseTextInput(m mapping) (Input, cursorRef, error) {
	for _, key := range inputKeys() {
		if key == "run" || key == "cursor" {
			continue
		}
		if err := onlyFor(m, key, ShowText, ShowList, ShowFeed); err != nil {
			return Input{}, cursorRef{}, err
		}
	}
	run, err := m.require("run", "set the command whose output this panel shows")
	if err != nil {
		return Input{}, cursorRef{}, err
	}
	c, err := run.command()
	if err != nil {
		return Input{}, cursorRef{}, err
	}
	cursor, err := m.require("cursor", "set the name of the list panel whose cursor card this "+
		"panel shows")
	if err != nil {
		return Input{}, cursorRef{}, err
	}
	name, err := cursor.text()
	if err != nil {
		return Input{}, cursorRef{}, err
	}
	if name == "" {
		return Input{}, cursorRef{}, cursor.at.errorf("want a panel name; got an empty string")
	}
	return Input{Run: c}, cursorRef{name: name, at: cursor.at}, nil
}

// parseKind reads the input of a list or feed panel from the input mapping
// m, held by v: a command to run, a file to follow or a command to stream.
func parseKind(v field, m mapping, dir string) (Input, error) {
	names := make([]string, len(inputKinds))
	for i, k := range inputKinds {
		names[i] = k.name
	}
	kind, err := pickOne(v, m, names)
	if err != nil {
		return Input{}, err
	}
	for _, other := range inputKinds {
		for _, key := range other.keys {
			why := "only " + other.name + " takes " + key + ", not " + kind
			if err := m.only(key, other.name == kind, why); err != nil {
				return Input{}, err
			}
		}
	}
	src := m.values[kind]
	switch kind {
	case "run":
		return parseRun(src, m, dir)
	case "follow":
		return parseFollow(src, m, dir)
	}
	return parseStream(src, m)
}

// pickOne returns the one key out of names that the mapping m, held by v,
// sets.
func pickOne(v field, m mapping, names []string) (string, error) {
	var set []string
	for _, name := range names {
		if _, ok := m.values[name]; ok {
			set = append(set, name)
		}
	}
	switch {
	case len(set) == 1:
		return set[0], nil
	case len(set) == 0:
		return "", v.at.errorf("set one of %s", andList(names))
	case len(names) == 2:
		return "", v.at.errorf("set one of %s, not both", andList(names))
	}
	return "", v.at.errorf("set only one of %s; got %s", andList(names), andList(set))
}

// andList joins words as a sentence lists them: a, b and c.
func andList(words []string) string { return joinWords(words, "and") }

// orList joins words as a sentence offers them: a, b or c.
func orList(words []string) string { return joinWords(words, "or") }

// joinWords joins words with commas, and with conj before the last.
func joinWords(words []string, conj string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " " + conj + " " + words[len(words)-1]
}

// parseRun reads an input that runs the command v holds, from the input
// mapping m: once, or again on the triggers of its refresh.
func parseRun(v field, m mapping, dir string) (Input, error) {
	c, err := v.command()
	if err != nil {
		return Input{}, err
	}
	in := Input{Run: c}
	r, ok := m.values["refresh"]
	if !ok {
		if err := m.only("settle", false, "goes with refresh; set refresh or drop settle"); err != nil {
			return Input{}, err
		}
		return in, nil
	}
	if in.Refresh, err = parseRefresh(r, dir); err != nil {
		return Input{}, err
	}
	if s, ok := m.values["settle"]; ok {
		if in.Refresh.Settle, err = s.duration(0, maxSettle); err != nil {
			return Input{}, err
		}
	}
	return in, nil
}

// parseRefresh reads the refresh list v holds: at least one trigger, each
// an item with one key out of triggerKeys. Changed paths resolve against
// dir.
func parseRefresh(v field, dir string) (*Refresh, error) {
	if v.node.Kind != yaml.SequenceNode {
		return nil, v.at.errorf("want a list of triggers, such as \"- every: 5m\"; got %s",
			describe(v.node))
	}
	if len(v.node.Content) == 0 {
		return nil, v.at.errorf("want at least one trigger out of %s; got an empty list",
			strings.Join(triggerKeys, ", "))
	}
	r := &Refresh{Settle: defaultSettle}
	for i, n := range v.node.Content {
		n = deref(n)
		e, err := trigger(field{at: at{path: v.at.path, line: n.Line}, node: n}, i+1)
		if err != nil {
			return nil, err
		}
		if err := r.add(e, dir); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// trigger returns the one key of item, the n-th of a refresh list, and its
// value.
func trigger(item field, n int) (entry, error) {
	keys := strings.Join(triggerKeys, ", ")
	if item.node.Kind != yaml.MappingNode {
		return entry{}, item.at.errorf("item %d: want a mapping with one key out of %s; got %s",
			n, keys, describe(item.node))
	}
	es, err := item.entries()
	if err != nil {
		return entry{}, err
	}
	for _, e := range es {
		if !slices.Contains(triggerKeys, e.key) {
			return entry{}, e.at.errorf("unknown key; want one of %s", keys)
		}
	}
	if len(es) != 1 {
		return entry{}, item.at.errorf("item %d: want one key out of %s; got %d", n, keys, len(es))
	}
	return es[0], nil
}

// add adds the trigger e to r: changed paths merge into Changed, a stream
// joins Streams, and of several every the smallest wins.
func (r *Refresh) add(e entry, dir string) error {
	switch e.key {
	case "changed":
		paths, err := parseChanged(e.field, dir)
		if err != nil {
			return err
		}
		for _, p := range paths {
			if !slices.Contains(r.Changed, p) {
				r.Changed = append(r.Changed, p)
			}
		}
	case "stream":
		c, err := e.command()
		if err != nil {
			return err
		}
		r.Streams = append(r.Streams, *c)
	case "every":
		d, err := e.duration(minEvery, noMost)
		if err != nil {
			return err
		}
		if r.Every == 0 || d < r.Every {
			r.Every = d
		}
	}
	return nil
}

// parseChanged returns the absolute paths the changed trigger v names: one
// path or a list of them, each a file or a folder, resolved against dir as
// a follow path is. A trailing slash is dropped.
func parseChanged(v field, dir string) ([]string, error) {
	s, single := scalar(v.node)
	ps := []string{s}
	if !single {
		if v.node.Kind != yaml.SequenceNode {
			return nil, v.at.errorf("want a path or a list of paths; got %s", describe(v.node))
		}
		var err error
		if ps, err = v.texts(); err != nil {
			return nil, err
		}
		if len(ps) == 0 {
			return nil, v.at.errorf("want at least one path; got an empty list")
		}
	}
	out := make([]string, len(ps))
	for i, p := range ps {
		if p == "" {
			item := ""
			if !single {
				item = fmt.Sprintf("item %d: ", i+1)
			}
			return nil, v.at.errorf("%swant a file or folder path; got an empty string", item)
		}
		var err error
		if out[i], err = resolvePath(p, dir); err != nil {
			return nil, v.at.wrap(err)
		}
	}
	return out, nil
}

// parseStream reads an input that streams the command v holds, from the
// input mapping m.
func parseStream(v field, m mapping) (Input, error) {
	c, err := v.command()
	if err != nil {
		return Input{}, err
	}
	s := &Stream{Command: *c}
	if r, ok := m.values["restart"]; ok {
		if s.Restart, err = r.duration(minRestart, noMost); err != nil {
			return Input{}, err
		}
	}
	return Input{Stream: s}, nil
}

// parseFollow reads an input that follows the file v names, from the input
// mapping m, resolving a relative path against dir.
func parseFollow(v field, m mapping, dir string) (Input, error) {
	p, err := v.text()
	if err != nil {
		return Input{}, err
	}
	if p == "" {
		return Input{}, v.at.errorf("want a file path; got an empty string")
	}
	f := &Follow{}
	if f.Path, err = resolvePath(p, dir); err != nil {
		return Input{}, v.at.wrap(err)
	}
	if v, ok := m.values["last"]; ok {
		if err := v.count(&f.Last, 0); err != nil {
			return Input{}, err
		}
	}
	if v, ok := m.values["through"]; ok {
		if f.Through, err = v.command(); err != nil {
			return Input{}, err
		}
	}
	return Input{Follow: f}, nil
}

// resolvePath expands a leading ~/ in p to the home directory, and joins a
// relative p to dir.
func resolvePath(p, dir string) (string, error) {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand ~/: %w", err)
		}
		return filepath.Join(home, rest), nil
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	return filepath.Join(dir, p), nil
}
