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
// l names and no other, and returns them in l's order.
func parsePanels(v field, l layout, dir string) ([2]Panel, error) {
	var out [2]Panel
	es, err := v.entries()
	if err != nil {
		return out, err
	}
	var defined [2]bool
	for _, e := range es {
		i := slices.Index(l.names[:], e.key)
		if i < 0 {
			return out, e.at.errorf("not in %s, which places the board's two panels", l.at.path)
		}
		if out[i], err = parsePanel(e.key, e.field, dir); err != nil {
			return out, err
		}
		defined[i] = true
	}
	for i, name := range l.names {
		if !defined[i] {
			return out, l.at.errorf("panel %q is not defined under panels", name)
		}
	}
	return out, nil
}

// parsePanel reads the panel named name from v.
func parsePanel(name string, v field, dir string) (Panel, error) {
	m, err := v.fields("title", "show", "style", "max", "input", "on")
	if err != nil {
		return Panel{}, err
	}
	p := Panel{Name: name}
	show, err := m.require("show", "set list or feed")
	if err != nil {
		return Panel{}, err
	}
	if err := show.enum(&p.Show, showNames[:]); err != nil {
		return Panel{}, err
	}
	title := ""
	if t, ok := m.values["title"]; ok {
		if title, err = t.text(); err != nil {
			return Panel{}, err
		}
	}
	p.Title = protocol.Sanitize(cmp.Or(title, name))
	if p.Style, err = parseStyle(m, p.Show); err != nil {
		return Panel{}, err
	}
	if p.Max, err = parseMax(m, p.Show); err != nil {
		return Panel{}, err
	}
	in, err := m.require("input", "set run, follow or stream")
	if err != nil {
		return Panel{}, err
	}
	if p.Input, err = parseInput(in, dir); err != nil {
		return Panel{}, err
	}
	if p.On, err = parseOn(m, p.Show); err != nil {
		return Panel{}, err
	}
	return p, nil
}

// parseStyle reads the style of a panel that shows show from the panel
// mapping m, starting from the defaults of its mode.
func parseStyle(m mapping, show Show) (Style, error) {
	s := Style{Card: listCard, Border: BorderLine}
	if show == ShowFeed {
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
	if err := sm.only("rank", show == ShowList, "only a list panel takes rank, not a feed"); err != nil {
		return Style{}, err
	}
	if err := sm.only("clock", show == ShowFeed, "only a feed panel takes clock, not a list"); err != nil {
		return Style{}, err
	}
	sets := []struct {
		key string
		set func(field) error
	}{
		{"card", func(v field) error { return v.enum(&s.Card, render.CardStyleNames()) }},
		{"newest", func(v field) error { return v.enum(&s.Newest, order.Names()) }},
		{"wrap-last", func(v field) error { return v.boolean(&s.WrapLast) }},
		{"rank", func(v field) error { return v.boolean(&s.Rank) }},
		{"clock", func(v field) error { return v.enum(&s.Clock, feedview.ClockNames()) }},
		{"border", func(v field) error { return v.enum(&s.Border, borderNames[:]) }},
	}
	for _, k := range sets {
		if v, ok := sm.values[k.key]; ok {
			if err := k.set(v); err != nil {
				return Style{}, err
			}
		}
	}
	return s, nil
}

// parseMax reads how many entries a panel that shows show keeps, from the
// panel mapping m: feedstore.DefaultMax unless set, and 0 for a list.
func parseMax(m mapping, show Show) (int, error) {
	if err := m.only("max", show == ShowFeed, "only a feed panel takes max, not a list"); err != nil {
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
	if err := m.only("on", show == ShowList, "only a list panel takes on, not a feed"); err != nil {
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

// parseInput reads a panel's input: a command to run, a file to follow or
// a command to stream. Relative paths resolve against dir.
func parseInput(v field, dir string) (Input, error) {
	var names, known []string
	for _, k := range inputKinds {
		names = append(names, k.name)
		known = append(append(known, k.name), k.keys...)
	}
	m, err := v.fields(known...)
	if err != nil {
		return Input{}, err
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
func andList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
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
