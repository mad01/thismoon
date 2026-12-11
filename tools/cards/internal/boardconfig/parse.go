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
)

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
	m, err := v.fields("title", "show", "style", "max", "input")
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
	in, err := m.require("input", "set run or follow")
	if err != nil {
		return Panel{}, err
	}
	if p.Input, err = parseInput(in, dir); err != nil {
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

// parseInput reads a panel's input: a command to run or a file to follow.
func parseInput(v field, dir string) (Input, error) {
	m, err := v.fields("run", "follow", "last", "through")
	if err != nil {
		return Input{}, err
	}
	run, hasRun := m.values["run"]
	follow, hasFollow := m.values["follow"]
	switch {
	case hasRun && hasFollow:
		return Input{}, v.at.errorf("set one of run and follow, not both")
	case hasRun:
		return parseRun(run, m)
	case hasFollow:
		return parseFollow(follow, m, dir)
	}
	return Input{}, v.at.errorf("set one of run and follow")
}

// parseRun reads an input that runs the command v holds, from the input
// mapping m.
func parseRun(v field, m mapping) (Input, error) {
	for _, key := range []string{"last", "through"} {
		if err := m.only(key, false, "only follow takes "+key+", not run"); err != nil {
			return Input{}, err
		}
	}
	c, err := v.command()
	if err != nil {
		return Input{}, err
	}
	return Input{Run: c}, nil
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
