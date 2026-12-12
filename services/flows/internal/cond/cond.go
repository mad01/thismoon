package cond

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Cond tests one field of one JSON document: the result of an earlier
// step, the run's input, or, as the until of a repeat, the step's own
// result. Holds says when it holds; Gate.Check and CheckUntil say what a
// load refuses.
type Cond struct {
	// Step is the earlier step whose result holds the field. Empty when
	// Input is set, and in an until.
	Step string
	// Input reads the field from the run's input. Never set in an until.
	Input bool
	// Field is the path to the field: object keys joined by ".", such as
	// "data.steps.check.ok". A path has no array index.
	Field string
	// Equals is the value the field must have: a string, bool, int64 or
	// float64, the scalars TOML decodes. Nil tests that the field is there
	// and is neither null nor false.
	Equals any
}

// Gate is the condition a step runs under: its when, or its unless. A
// step has at most one.
type Gate struct {
	Cond   Cond
	Unless bool // an unless: the step is skipped when Cond holds
}

// Holds reports whether c holds for doc, a step's result or the run's
// input:
//
//   - doc must be a JSON object. Each key of Field is looked up in turn;
//     a missing key, or a value on the way that is not an object (null
//     included), means c does not hold. So does a doc that is not JSON,
//     or is empty.
//   - With no Equals, c holds when the field is neither null nor false:
//     0, "", [] and {} hold.
//   - With Equals, c holds when the field is the same JSON scalar: string
//     to string (exact, after JSON unescaping), bool to bool, number to
//     number. Nothing converts: "1" is not 1, 0 is not false, and null,
//     an object or an array equals nothing.
//   - A number written as a whole number compares exactly with an int64
//     Equals; any other form (1.0, 1e3), and any float64 Equals, compares
//     as a float64. A whole number past the int64 range equals no int64.
func (c Cond) Holds(doc json.RawMessage) bool {
	value, ok := lookup(doc, c.Field)
	if !ok {
		return false
	}
	if c.Equals == nil {
		return value != nil && value != false
	}
	return sameScalar(value, c.Equals)
}

// Runs reports whether the step g guards runs, for doc: a when runs it
// when Cond holds, an unless when Cond does not.
func (g Gate) Runs(doc json.RawMessage) bool {
	return g.Cond.Holds(doc) != g.Unless
}

// Check returns what a load must refuse in g, on a step declared after
// the steps named in earlier. Each error starts with "when" or "unless".
func (g Gate) Check(earlier []string) []error {
	key := "when"
	if g.Unless {
		key = "unless"
	}
	c := g.Cond
	var errs []error
	pathKey := "field"
	switch {
	case c.Step != "" && c.Input:
		errs = append(errs, errors.New("reads an earlier step or the input, not both"))
	case c.Step == "" && !c.Input:
		errs = append(errs, errors.New("needs step, an earlier step, or input"))
	case c.Input:
		pathKey = "input"
	case !slices.Contains(earlier, c.Step):
		errs = append(errs, fmt.Errorf("step %q is not an earlier step", c.Step))
	}
	errs = append(errs, checkPath(pathKey, c.Field)...)
	errs = append(errs, checkEquals(c.Equals)...)
	return withKey(key, errs)
}

// CheckUntil returns what a load must refuse in c as the until of a
// repeat, which reads the step's own result. Each error starts with
// "until".
func (c Cond) CheckUntil() []error {
	var errs []error
	if c.Step != "" || c.Input {
		errs = append(errs, errors.New("takes no step or input; it reads the step's own result"))
	}
	errs = append(errs, checkPath("field", c.Field)...)
	errs = append(errs, checkEquals(c.Equals)...)
	return withKey("until", errs)
}

// lookup returns the value at path in doc, with numbers kept as
// json.Number, and false when doc is not a JSON object or the path leads
// to no value.
func lookup(doc json.RawMessage, path string) (any, bool) {
	raw := doc
	for key := range strings.SplitSeq(path, ".") {
		// A JSON null decodes to a nil map, which holds no key.
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, false
		}
		next, ok := object[key]
		if !ok {
			return nil, false
		}
		raw = next
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	return value, true
}

// sameScalar reports whether value, as lookup decodes it, is the same
// JSON scalar as want.
func sameScalar(value, want any) bool {
	switch w := want.(type) {
	case string:
		s, ok := value.(string)
		return ok && s == w
	case bool:
		b, ok := value.(bool)
		return ok && b == w
	case int64:
		n, ok := value.(json.Number)
		return ok && sameInt(n, w)
	case float64:
		n, ok := value.(json.Number)
		return ok && sameFloat(n, w)
	default:
		return false // a load refuses any other type
	}
}

// sameInt reports whether the JSON number n is want: exactly when n is a
// whole number, else as a float64.
func sameInt(n json.Number, want int64) bool {
	i, err := strconv.ParseInt(n.String(), 10, 64)
	switch {
	case err == nil:
		return i == want
	case errors.Is(err, strconv.ErrRange):
		return false // a whole number past int64
	default:
		return sameFloat(n, float64(want)) // a fraction or an exponent
	}
}

// sameFloat reports whether the JSON number n is want as a float64. A
// number past the float64 range equals nothing.
func sameFloat(n json.Number, want float64) bool {
	f, err := n.Float64()
	return err == nil && f == want
}

// checkPath returns what a load refuses in path, the value of the key
// name: an empty path, an empty key, or an array index.
func checkPath(name, path string) []error {
	if path == "" {
		return []error{fmt.Errorf(`%s needs a path: object keys joined by "."`, name)}
	}
	for key := range strings.SplitSeq(path, ".") {
		switch {
		case key == "":
			return []error{fmt.Errorf("%s %q has an empty key", name, path)}
		case strings.ContainsAny(key, "[]"):
			return []error{fmt.Errorf("%s %q has an array index; a path holds object keys only",
				name, path)}
		}
	}
	return nil
}

// checkEquals returns what a load refuses in equals: anything but nil, a
// string, a bool, an int64 or a finite float64.
func checkEquals(equals any) []error {
	switch v := equals.(type) {
	case nil, string, bool, int64:
		return nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return []error{fmt.Errorf("equals must be a finite number, got %v", v)}
		}
		return nil
	case []any:
		return []error{errors.New("equals must be a string, integer, float or boolean, got an array")}
	case map[string]any:
		return []error{errors.New("equals must be a string, integer, float or boolean, got a table")}
	default:
		return []error{fmt.Errorf("equals must be a string, integer, float or boolean, got %T", v)}
	}
}

// withKey puts the name of the key a condition sits under before each of
// errs.
func withKey(key string, errs []error) []error {
	for i, err := range errs {
		errs[i] = fmt.Errorf("%s: %w", key, err)
	}
	return errs
}
