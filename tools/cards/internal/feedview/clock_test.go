package feedview

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/render"
)

// newClockModel returns a model sized width by height that keeps 10
// entries, set apart in style, with the time column in clock and
// Config.WrapLast set to wrap.
func newClockModel(width, height int, style render.CardStyle, clock Clock, wrap bool) *Model {
	m := New(Config{
		Max:      10,
		Now:      func() time.Time { return arrived },
		Location: zone,
		Style:    style,
		WrapLast: wrap,
		Clock:    clock,
	})
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return m
}

func TestClockText(t *testing.T) {
	if got, want := ClockNames(), []string{"time", "date-time"}; !slices.Equal(got, want) {
		t.Errorf("ClockNames() = %q, want %q", got, want)
	}
	var zero Clock
	if zero != ClockTime {
		t.Errorf("zero Clock = %v, want time", zero)
	}
	for _, c := range []Clock{ClockTime, ClockDateTime} {
		text, err := c.MarshalText()
		if err != nil {
			t.Fatalf("%v.MarshalText() error = %v", c, err)
		}
		var back Clock
		if err := back.UnmarshalText(text); err != nil || back != c {
			t.Errorf("UnmarshalText(%q) = %v, %v, want %v", text, back, err, c)
		}
	}

	back := ClockDateTime
	err := back.UnmarshalText([]byte("date"))
	if err == nil || !strings.Contains(err.Error(), "time, date-time") {
		t.Errorf("UnmarshalText(date) error = %v, want one naming the forms", err)
	}
	if back != ClockDateTime {
		t.Errorf("UnmarshalText(date) set %v, want it left as date-time", back)
	}
}

func TestClockDateTimeDrawsMonthAndDay(t *testing.T) {
	m := newClockModel(60, 6, render.CardNone, ClockDateTime, false)
	feed(m,
		card("a", "2026-12-09T14:06:00Z", "deploy started"),
		card("b", "2026-12-10T08:28:00Z", "deploy finished"),
	)
	assertBody(t, m, "  Dec  9 16:06  deploy started", "  Dec 10 10:28  deploy finished")
}

func TestClockDateTimeLaterLinesIndent(t *testing.T) {
	m := newClockModel(60, 6, render.CardNone, ClockDateTime, false)
	feed(m, card("a", "2026-12-09T14:06:00Z", "acme/api#12 fix login", "alice · checks failing"))
	assertBody(t, m,
		"  Dec  9 16:06  acme/api#12 fix login",
		"                alice · checks failing",
	)
	assertTexts(t, m, "acme/api#12 fix login", "alice · checks failing")
}

func TestClockDateTimeWrapsInTheNarrowerText(t *testing.T) {
	// Width 40: the text area is 24 cells after the wider time column.
	m := newClockModel(40, 6, render.CardNone, ClockDateTime, true)
	feed(m, card("a", "", "one", wide))
	assertBody(t, m,
		"  Nov 21 10:15  one",
		"                alice wants to merge the",
		"                change into main",
	)
}

func TestClockDateTimeInABox(t *testing.T) {
	m := newClockModel(40, 6, render.CardBox, ClockDateTime, false)
	feed(m, card("a", "", "one", "two"))
	inside := func(s string) string { return "  │ " + s + strings.Repeat(" ", 34-len(s)) + " │" }
	assertBody(t, m,
		"  ╭"+strings.Repeat("─", 36)+"╮",
		inside("Nov 21 10:15  one"),
		inside("              two"),
		"  ╰"+strings.Repeat("─", 36)+"╯",
	)
}

func TestClockDefaultIsTime(t *testing.T) {
	lines := []string{card("a", "", "one", wide), card("b", "", "two")}
	for _, style := range []render.CardStyle{
		render.CardNone, render.CardSpace, render.CardLine, render.CardBox,
	} {
		zero := New(Config{
			Max: 10, Now: func() time.Time { return arrived }, Location: zone,
			Style: style, WrapLast: true,
		})
		zero.Update(tea.WindowSizeMsg{Width: 40, Height: 8})
		explicit := newClockModel(40, 8, style, ClockTime, true)
		feed(zero, lines...)
		feed(explicit, lines...)
		if got, want := zero.View().Content, explicit.View().Content; got != want {
			t.Errorf("%v: the zero Clock draws\n%s\nwant as ClockTime\n%s", style, got, want)
		}
	}
	m := newClockModel(40, 4, render.CardNone, ClockTime, false)
	feed(m, card("a", "", "one", "two"))
	assertBody(t, m, "  10:15  one", "         two")
}
