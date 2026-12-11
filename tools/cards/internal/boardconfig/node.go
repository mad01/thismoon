package boardconfig

import (
	"encoding"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// noMost is the most a duration may be when only its least is bounded.
const noMost = time.Duration(math.MaxInt64)

// The file is read as a tree of yaml.Node and walked by hand, not decoded
// into structs, so every error can name the keys at fault as a user wrote
// them. yaml.v3's KnownFields names a Go type instead.

// at is a place in the file: the keys that lead to it, as in
// panels.needs.style, and the line it is on.
type at struct {
	path string
	line int
}

// key returns the place of key under a, on line.
func (a at) key(key string, line int) at {
	if a.path == "" {
		return at{path: key, line: line}
	}
	return at{path: a.path + "." + key, line: line}
}

// wrap returns err with the line and the keys of a before it.
func (a at) wrap(err error) error {
	if a.path == "" {
		return fmt.Errorf("line %d: %w", a.line, err)
	}
	return fmt.Errorf("line %d: %s: %w", a.line, a.path, err)
}

// errorf returns an error at a, its message formatted from format and args.
func (a at) errorf(format string, args ...any) error {
	return a.wrap(fmt.Errorf(format, args...))
}

// field is a value in the file and its place.
type field struct {
	at   at
	node *yaml.Node
}

// entry is one key of a mapping and its value.
type entry struct {
	key string
	field
}

// entries returns the keys of the mapping v holds, in file order, each with
// its value. A key must be text and appear once.
func (v field) entries() ([]entry, error) {
	if v.node.Kind != yaml.MappingNode {
		return nil, v.at.errorf("want a mapping; got %s", describe(v.node))
	}
	c := v.node.Content
	out := make([]entry, 0, len(c)/2)
	seen := make(map[string]int, len(c)/2)
	for i := 0; i+1 < len(c); i += 2 {
		k := deref(c[i])
		key, ok := scalar(k)
		if !ok {
			return nil, at{path: v.at.path, line: k.Line}.errorf("want a name as key; got %s",
				describe(k))
		}
		place := v.at.key(key, k.Line)
		if first, dup := seen[key]; dup {
			return nil, place.errorf("set twice, first on line %d", first)
		}
		seen[key] = k.Line
		out = append(out, entry{key: key, field: field{at: place, node: deref(c[i+1])}})
	}
	return out, nil
}

// mapping is the values of one mapping in the file by key, null values left
// out, so a key set to nothing counts as not set.
type mapping struct {
	at     at
	values map[string]field
}

// fields returns the mapping v holds, whose keys must all be in known.
func (v field) fields(known ...string) (mapping, error) {
	if v.node.Kind != yaml.MappingNode {
		return mapping{}, v.at.errorf("want a mapping with the keys %s; got %s",
			strings.Join(known, ", "), describe(v.node))
	}
	es, err := v.entries()
	if err != nil {
		return mapping{}, err
	}
	m := mapping{at: v.at, values: make(map[string]field, len(es))}
	for _, e := range es {
		if !slices.Contains(known, e.key) {
			return mapping{}, e.at.errorf("unknown key; want one of %s", strings.Join(known, ", "))
		}
		if !isNull(e.node) {
			m.values[e.key] = e.field
		}
	}
	return m, nil
}

// require returns the value of key, or an error that names key as missing
// and says what to set.
func (m mapping) require(key, hint string) (field, error) {
	v, ok := m.values[key]
	if !ok {
		return field{}, m.at.key(key, m.at.line).errorf("missing; %s", hint)
	}
	return v, nil
}

// only returns an error when m holds key and fits is false. why says which
// keys key fits.
func (m mapping) only(key string, fits bool, why string) error {
	if v, ok := m.values[key]; ok && !fits {
		return v.at.errorf("%s", why)
	}
	return nil
}

// text returns the text v holds.
func (v field) text() (string, error) {
	s, ok := scalar(v.node)
	if !ok {
		return "", v.at.errorf("want text; got %s", describe(v.node))
	}
	return s, nil
}

// texts returns the list v holds, each item as text.
func (v field) texts() ([]string, error) {
	if v.node.Kind != yaml.SequenceNode {
		return nil, v.at.errorf("want a list; got %s", describe(v.node))
	}
	out, err := texts(v.node)
	if err != nil {
		return nil, v.at.wrap(err)
	}
	return out, nil
}

// boolean sets dst to the true or false v holds.
func (v field) boolean(dst *bool) error {
	if v.node.Kind != yaml.ScalarNode || v.node.ShortTag() != "!!bool" {
		return v.at.errorf("want true or false; got %s", describe(v.node))
	}
	if err := v.node.Decode(dst); err != nil {
		return v.at.wrap(err)
	}
	return nil
}

// count sets dst to the whole number v holds, which must be at least least.
func (v field) count(dst *int, least int) error {
	var n int
	if v.node.Kind != yaml.ScalarNode || v.node.ShortTag() != "!!int" ||
		v.node.Decode(&n) != nil || n < least {
		return v.at.errorf("want a whole number of at least %d; got %s", least, describe(v.node))
	}
	*dst = n
	return nil
}

// enum sets dst from the name v holds, which must be one of names. dst is
// one of the text types that back the cards flags, so the file takes the
// names the flags do.
func (v field) enum(dst encoding.TextUnmarshaler, names []string) error {
	s, ok := scalar(v.node)
	if !ok || dst.UnmarshalText([]byte(s)) != nil {
		return v.at.errorf("want one of %s; got %s", strings.Join(names, ", "), describe(v.node))
	}
	return nil
}

// duration returns the duration v holds, from least to most, written as
// time.ParseDuration reads it: 200ms, 5s, 5m. A bare number is an error
// that asks for a unit.
func (v field) duration(least, most time.Duration) (time.Duration, error) {
	s, ok := scalar(v.node)
	if ok && bareNumber(s) {
		return 0, v.at.errorf("add a unit to %q, such as ms, s or m", s)
	}
	d, err := time.ParseDuration(s)
	if !ok || err != nil {
		return 0, v.at.errorf("want a duration such as 200ms, 5s or 5m; got %s", describe(v.node))
	}
	if d < least || d > most {
		bound := fmt.Sprintf("from %s to %s", least, most)
		if most == noMost {
			bound = "of at least " + least.String()
		}
		return 0, v.at.errorf("want a duration %s; got %q", bound, s)
	}
	return d, nil
}

// bareNumber reports whether s is a number with no unit, such as 5 or 0.5.
func bareNumber(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil && strings.ContainsAny(s, "0123456789")
}

// command returns the command v holds.
func (v field) command() (*Command, error) {
	var c Command
	if err := c.UnmarshalYAML(v.node); err != nil {
		return nil, v.at.wrap(err)
	}
	return &c, nil
}

// texts returns the items of the list n, each as text, or an error that
// names the first item that is not.
func texts(n *yaml.Node) ([]string, error) {
	out := make([]string, len(n.Content))
	for i, item := range n.Content {
		item = deref(item)
		s, ok := scalar(item)
		if !ok {
			return nil, fmt.Errorf("item %d: want text; got %s", i+1, describe(item))
		}
		out[i] = s
	}
	return out, nil
}

// scalar returns the text of n when n is a scalar other than null. A number
// or a boolean counts as text, as written.
func scalar(n *yaml.Node) (string, bool) {
	if n.Kind != yaml.ScalarNode || isNull(n) {
		return "", false
	}
	return n.Value, true
}

// isNull reports whether n is null: ~, null, or nothing after the key.
func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

// deref returns the node an alias stands for, or n when it is no alias.
func deref(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// describe names what n holds, for an error that wanted something else.
func describe(n *yaml.Node) string {
	switch {
	case n.Kind == yaml.MappingNode:
		return "a mapping"
	case n.Kind == yaml.SequenceNode:
		return "a list"
	case isNull(n):
		return "nothing"
	}
	return fmt.Sprintf("%q", n.Value)
}
