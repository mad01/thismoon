package feedview

import (
	"fmt"
	"slices"
	"strings"
)

// Clock is the form of the time column before each entry. The zero value is
// ClockTime.
type Clock int

const (
	// ClockTime draws the time of day: 16:06.
	ClockTime Clock = iota
	// ClockDateTime draws the month, the day padded to two cells, and the
	// time of day: Dec  9 16:06.
	ClockDateTime
)

var (
	clockNames = [...]string{ClockTime: "time", ClockDateTime: "date-time"}
	// clockLayouts holds each form in the time.Format layout. Every one
	// draws as many cells as it has bytes, so its length is its width.
	clockLayouts = [...]string{ClockTime: "15:04", ClockDateTime: "Jan _2 15:04"}
)

// ClockNames returns the names Clock takes, in order.
func ClockNames() []string { return slices.Clone(clockNames[:]) }

// known returns c, or ClockTime when c is not one of the forms.
func (c Clock) known() Clock {
	if c == ClockDateTime {
		return c
	}
	return ClockTime
}

func (c Clock) String() string { return clockNames[c.known()] }

// layout returns the form in the time.Format layout.
func (c Clock) layout() string { return clockLayouts[c.known()] }

func (c Clock) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// UnmarshalText sets c from its name, and leaves c as it was on an error.
func (c *Clock) UnmarshalText(text []byte) error {
	i := slices.Index(clockNames[:], string(text))
	if i < 0 {
		return fmt.Errorf("feedview: clock %q is not one of %s", text,
			strings.Join(ClockNames(), ", "))
	}
	*c = Clock(i)
	return nil
}
