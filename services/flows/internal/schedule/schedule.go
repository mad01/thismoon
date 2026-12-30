// Package schedule is the time math of a workflow's schedule: which
// firing is the newest at or before a given time, which comes next, and
// the run key of a firing. Every function is pure: it takes the time and
// the zone as arguments and reads no clock.
//
// A schedule decides from the wall clock alone. A look after the Mac slept
// for hours gets the one newest firing, never the ones it slept through,
// so a missed firing is caught up once.
package schedule

import (
	"fmt"
	"strings"
	"time"
)

// KeyPrefix starts the run key of every firing. A run started by hand or
// from an event may have a key that starts with it too: IsKey tells a
// firing's key from such a one.
const KeyPrefix = "at-"

// keyLayout formats a firing's UTC instant to the minute: the run key of
// 06:30 UTC on 2026-12-12 is at-2026-12-12-0630z.
const keyLayout = "2006-01-02-1504"

// keyEnd ends the run key of every firing: its instant is in UTC.
const keyEnd = "z"

// Spec is one schedule: an every interval or a daily time of day. Build
// one with Every or Daily. The zero Spec has no firings: Latest and Next
// return the zero time.
type Spec struct {
	// every is the interval of an every schedule, 0 for a daily one.
	every time.Duration
	// daily marks a daily schedule, firing at hour:minute local time.
	daily  bool
	hour   int
	minute int
}

// Every returns a schedule that fires on the multiples of d since
// 1970-01-01 00:00 UTC, so 15m fires at :00, :15, :30 and :45, and the
// grid is the same after a restart. d is whole minutes, at least one.
func Every(d time.Duration) (Spec, error) {
	if d < time.Minute || d%time.Minute != 0 {
		return Spec{}, fmt.Errorf("schedule: every %v: use whole minutes, at least 1m", d)
	}
	return Spec{every: d}, nil
}

// Daily returns a schedule that fires once per local date at hour:minute,
// on a 24 hour clock, in the zone the caller passes to Latest and Next.
func Daily(hour, minute int) (Spec, error) {
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return Spec{}, fmt.Errorf("schedule: daily %02d:%02d: use a time from 00:00 to 23:59",
			hour, minute)
	}
	return Spec{daily: true, hour: hour, minute: minute}, nil
}

// IsZero reports whether s is the zero Spec, a schedule with no firings.
func (s Spec) IsZero() bool {
	return s == Spec{}
}

// String returns the schedule as a workflow's run input names it:
// "every 15m", "every 1h30m" or "daily 07:30". It is "" for the zero Spec.
func (s Spec) String() string {
	switch {
	case s.daily:
		return fmt.Sprintf("daily %02d:%02d", s.hour, s.minute)
	case s.every > 0:
		return "every " + shortDuration(s.every)
	}
	return ""
}

// Latest returns the newest firing at or before now. A daily schedule
// reads its time of day in loc; the result is in loc for both forms. loc
// must not be nil.
func (s Spec) Latest(now time.Time, loc *time.Location) time.Time {
	now = now.Round(0) // the wall clock only, never time counted while asleep
	switch {
	case s.daily:
		return s.latestDaily(now, loc)
	case s.every > 0:
		return s.latestEvery(now).In(loc)
	}
	return time.Time{}
}

// Next returns the first firing after now, so Latest(now) <= now < Next(now)
// and no firing lies between them. The result is in loc; loc must not be
// nil.
func (s Spec) Next(now time.Time, loc *time.Location) time.Time {
	now = now.Round(0) // the wall clock only, never time counted while asleep
	switch {
	case s.daily:
		return s.nextDaily(now, loc)
	case s.every > 0:
		return s.latestEvery(now).Add(s.every).In(loc)
	}
	return time.Time{}
}

// Key returns the run key of the firing at: KeyPrefix and its UTC instant
// to the minute, at-2026-12-12-0630z. The run id is <workflow>.<key>, which
// moon-kit/workflow takes, since the key is lower case and 19 characters long.
func Key(at time.Time) string {
	return KeyPrefix + at.UTC().Format(keyLayout) + keyEnd
}

// IsKey reports whether key is one Key returns: the whole of it, not only
// KeyPrefix, so at-test or at-2026-12-12-0630z-1 is no firing's key.
func IsKey(key string) bool {
	stamp, ok := strings.CutPrefix(key, KeyPrefix)
	if !ok {
		return false
	}
	if stamp, ok = strings.CutSuffix(stamp, keyEnd); !ok {
		return false
	}
	at, err := time.Parse(keyLayout, stamp)
	return err == nil && Key(at) == key
}

// latestEvery is the newest multiple of s.every since the Unix epoch at or
// before now. Unix seconds round down, and so does the floor division, so
// a time before 1970 works too.
func (s Spec) latestEvery(now time.Time) time.Time {
	sec := now.Unix()
	span := int64(s.every / time.Second)
	mod := sec % span
	if mod < 0 {
		mod += span
	}
	return time.Unix(sec-mod, 0)
}

// latestDaily walks back from tomorrow's local date to the first firing at
// or before now. Starting a day ahead covers a zone whose clock jump moves
// a firing onto the next date; the firings never go back in time as the
// date goes forward, so the first match is the newest.
func (s Spec) latestDaily(now time.Time, loc *time.Location) time.Time {
	y, m, d := now.In(loc).Date()
	for day := d + 1; ; day-- {
		if at := s.on(y, m, day, loc); !at.After(now) {
			return at
		}
	}
}

// nextDaily walks forward from yesterday's local date to the first firing
// after now, for the same reason latestDaily starts a day ahead.
func (s Spec) nextDaily(now time.Time, loc *time.Location) time.Time {
	y, m, d := now.In(loc).Date()
	for day := d - 1; ; day++ {
		if at := s.on(y, m, day, loc); at.After(now) {
			return at
		}
	}
}

// on is the firing of the local date y-m-day; time.Date rolls a day out
// of range into the next or previous month. It gives one instant per date:
// a time the spring change skips moves later by the length of the jump,
// an hour in most zones, and of a time the autumn change repeats it takes
// one.
func (s Spec) on(y int, m time.Month, day int, loc *time.Location) time.Time {
	return time.Date(y, m, day, s.hour, s.minute, 0, 0, loc)
}

// shortDuration formats d as time.ParseDuration reads it, without the zero
// parts: 15m, 1h30m, 2h.
func shortDuration(d time.Duration) string {
	out := strings.TrimSuffix(d.String(), "0s")
	if strings.HasSuffix(out, "h0m") {
		out = strings.TrimSuffix(out, "0m")
	}
	return out
}
