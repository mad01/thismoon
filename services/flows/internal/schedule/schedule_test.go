package schedule_test

import (
	"regexp"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the daylight saving cases need real zone rules wherever the tests run

	"github.com/mad01/thismoon/services/flows/internal/schedule"
)

// location loads a zone from the embedded zone rules.
func location(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func mustEvery(t *testing.T, d time.Duration) schedule.Spec {
	t.Helper()
	s, err := schedule.Every(d)
	if err != nil {
		t.Fatalf("Every(%v): %v", d, err)
	}
	return s
}

func mustDaily(t *testing.T, hour, minute int) schedule.Spec {
	t.Helper()
	s, err := schedule.Daily(hour, minute)
	if err != nil {
		t.Fatalf("Daily(%d, %d): %v", hour, minute, err)
	}
	return s
}

func utc(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, time.UTC)
}

func TestEveryRefusesAnIntervalThatIsNotWholeMinutes(t *testing.T) {
	tests := []struct {
		every time.Duration
		ok    bool
	}{
		{time.Minute, true},
		{7 * time.Minute, true},
		{15 * time.Minute, true},
		{25 * time.Hour, true},
		{0, false},
		{-time.Minute, false},
		{30 * time.Second, false},
		{90 * time.Second, false},
		{time.Hour + time.Nanosecond, false},
	}
	for _, tt := range tests {
		s, err := schedule.Every(tt.every)
		if tt.ok && (err != nil || s.IsZero()) {
			t.Errorf("Every(%v) = %v, %v; want a schedule", tt.every, s, err)
		}
		if !tt.ok && (err == nil || !s.IsZero()) {
			t.Errorf("Every(%v) = %v, %v; want an error and the zero Spec", tt.every, s, err)
		}
	}
}

func TestDailyRefusesATimeOutsideTheDay(t *testing.T) {
	tests := []struct {
		hour, minute int
		ok           bool
	}{
		{0, 0, true},
		{7, 30, true},
		{23, 59, true},
		{-1, 0, false},
		{24, 0, false},
		{0, 60, false},
		{0, -1, false},
	}
	for _, tt := range tests {
		s, err := schedule.Daily(tt.hour, tt.minute)
		if tt.ok && (err != nil || s.IsZero()) {
			t.Errorf("Daily(%d, %d) = %v, %v; want a schedule", tt.hour, tt.minute, s, err)
		}
		if !tt.ok && (err == nil || !s.IsZero()) {
			t.Errorf("Daily(%d, %d) = %v, %v; want an error and the zero Spec",
				tt.hour, tt.minute, s, err)
		}
	}
}

func TestStringNamesTheSchedule(t *testing.T) {
	tests := []struct {
		spec schedule.Spec
		want string
	}{
		{mustEvery(t, time.Minute), "every 1m"},
		{mustEvery(t, 15*time.Minute), "every 15m"},
		{mustEvery(t, time.Hour), "every 1h"},
		{mustEvery(t, 90*time.Minute), "every 1h30m"},
		{mustEvery(t, 24*time.Hour), "every 24h"},
		{mustDaily(t, 7, 30), "daily 07:30"},
		{mustDaily(t, 0, 0), "daily 00:00"},
		{schedule.Spec{}, ""},
	}
	for _, tt := range tests {
		if got := tt.spec.String(); got != tt.want {
			t.Errorf("String() = %q, want %q", got, tt.want)
		}
	}
}

func TestTheZeroSpecHasNoFirings(t *testing.T) {
	var s schedule.Spec
	now := utc(2026, 12, 12, 6, 30)
	if !s.IsZero() {
		t.Error("IsZero() = false for the zero Spec")
	}
	if got := s.Latest(now, time.UTC); !got.IsZero() {
		t.Errorf("Latest = %v, want the zero time", got)
	}
	if got := s.Next(now, time.UTC); !got.IsZero() {
		t.Errorf("Next = %v, want the zero time", got)
	}
}

func TestEveryFiresOnTheGridSinceTheEpoch(t *testing.T) {
	tests := []struct {
		name   string
		every  time.Duration
		now    time.Time
		latest time.Time
		next   time.Time
	}{
		{
			name:   "on a firing, Latest is now",
			every:  15 * time.Minute,
			now:    utc(2026, 12, 12, 6, 30),
			latest: utc(2026, 12, 12, 6, 30),
			next:   utc(2026, 12, 12, 6, 45),
		},
		{
			name:   "a nanosecond before a firing",
			every:  15 * time.Minute,
			now:    utc(2026, 12, 12, 6, 30).Add(-time.Nanosecond),
			latest: utc(2026, 12, 12, 6, 15),
			next:   utc(2026, 12, 12, 6, 30),
		},
		{
			name:   "between firings, with seconds",
			every:  15 * time.Minute,
			now:    utc(2026, 12, 12, 6, 44).Add(59*time.Second + 999*time.Millisecond),
			latest: utc(2026, 12, 12, 6, 30),
			next:   utc(2026, 12, 12, 6, 45),
		},
		{
			name:   "1m",
			every:  time.Minute,
			now:    utc(2026, 12, 12, 23, 59).Add(30 * time.Second),
			latest: utc(2026, 12, 12, 23, 59),
			next:   utc(2026, 12, 13, 0, 0),
		},
		{
			// 2026-12-12 00:00 UTC is minute 29,950,560 since the epoch,
			// which is 3 past a multiple of 7.
			name:   "7m does not divide the hour",
			every:  7 * time.Minute,
			now:    utc(2026, 12, 12, 0, 5),
			latest: utc(2026, 12, 12, 0, 4),
			next:   utc(2026, 12, 12, 0, 11),
		},
		{
			name:   "24h fires at midnight UTC",
			every:  24 * time.Hour,
			now:    utc(2026, 12, 12, 6, 30),
			latest: utc(2026, 12, 12, 0, 0),
			next:   utc(2026, 12, 13, 0, 0),
		},
		{
			name:   "before 1970",
			every:  time.Hour,
			now:    utc(1969, 12, 31, 23, 30),
			latest: utc(1969, 12, 31, 23, 0),
			next:   utc(1970, 1, 1, 0, 0),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := mustEvery(t, tt.every)
			if got := s.Latest(tt.now, time.UTC); !got.Equal(tt.latest) {
				t.Errorf("Latest = %v, want %v", got, tt.latest)
			}
			if got := s.Next(tt.now, time.UTC); !got.Equal(tt.next) {
				t.Errorf("Next = %v, want %v", got, tt.next)
			}
		})
	}
}

func TestEveryIgnoresTheZone(t *testing.T) {
	stockholm := location(t, "Europe/Stockholm")
	s := mustEvery(t, time.Hour)
	// 07:30 in Stockholm in summer is 05:30 UTC: the grid is UTC hours,
	// which fall on whole local hours here too.
	now := time.Date(2026, 6, 1, 7, 30, 0, 0, stockholm)
	got := s.Latest(now, stockholm)
	if want := utc(2026, 6, 1, 5, 0); !got.Equal(want) {
		t.Errorf("Latest = %v, want %v", got, want)
	}
	if got.Location() != stockholm {
		t.Errorf("Latest is in %v, want the zone passed in", got.Location())
	}
}

func TestDailyFiresAtTheLocalTimeOfDay(t *testing.T) {
	stockholm := location(t, "Europe/Stockholm")
	local := func(y int, m time.Month, d, hh, mm int) time.Time {
		return time.Date(y, m, d, hh, mm, 0, 0, stockholm)
	}
	tests := []struct {
		name         string
		hour, minute int
		now          time.Time
		latest       time.Time
		next         time.Time
	}{
		{
			name: "on the firing, Latest is now",
			hour: 7, minute: 30,
			now:    local(2026, 12, 12, 7, 30),
			latest: local(2026, 12, 12, 7, 30),
			next:   local(2026, 12, 13, 7, 30),
		},
		{
			name: "a nanosecond before the firing",
			hour: 7, minute: 30,
			now:    local(2026, 12, 12, 7, 30).Add(-time.Nanosecond),
			latest: local(2026, 12, 11, 7, 30),
			next:   local(2026, 12, 12, 7, 30),
		},
		{
			name: "the local date is a day ahead of the UTC date",
			hour: 0, minute: 15,
			now:    utc(2026, 12, 11, 23, 30),
			latest: local(2026, 12, 12, 0, 15),
			next:   local(2026, 12, 13, 0, 15),
		},
		{
			name: "across the new year",
			hour: 23, minute: 59,
			now:    local(2026, 1, 1, 0, 0),
			latest: local(2025, 12, 31, 23, 59),
			next:   local(2026, 1, 1, 23, 59),
		},
		{
			name: "spring night: 07:30 comes 23 hours after the day before",
			hour: 7, minute: 30,
			now:    local(2026, 3, 28, 7, 30),
			latest: utc(2026, 3, 28, 6, 30),
			next:   utc(2026, 3, 29, 5, 30),
		},
		{
			name: "spring night: 02:30 does not exist and fires an hour later",
			hour: 2, minute: 30,
			now:    local(2026, 3, 29, 12, 0),
			latest: local(2026, 3, 29, 3, 30),
			next:   local(2026, 3, 30, 2, 30),
		},
		{
			name: "spring night: at 03:15 the skipped 02:30 has not fired yet",
			hour: 2, minute: 30,
			now:    local(2026, 3, 29, 3, 15),
			latest: local(2026, 3, 28, 2, 30),
			next:   local(2026, 3, 29, 3, 30),
		},
		{
			name: "autumn night: 07:30 comes 25 hours after the day before",
			hour: 7, minute: 30,
			now:    local(2026, 10, 24, 7, 30),
			latest: utc(2026, 10, 24, 5, 30),
			next:   utc(2026, 10, 25, 6, 30),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := mustDaily(t, tt.hour, tt.minute)
			if got := s.Latest(tt.now, stockholm); !got.Equal(tt.latest) {
				t.Errorf("Latest = %v, want %v", got, tt.latest)
			}
			if got := s.Next(tt.now, stockholm); !got.Equal(tt.next) {
				t.Errorf("Next = %v, want %v", got, tt.next)
			}
		})
	}
}

func TestDailyRepeatedTimeFiresOnce(t *testing.T) {
	stockholm := location(t, "Europe/Stockholm")
	s := mustDaily(t, 2, 30)
	// On 2026-10-25 Stockholm reads 02:30 twice: at 00:30 and at 01:30 UTC.
	first := s.Next(time.Date(2026, 10, 25, 0, 0, 0, 0, stockholm), stockholm)
	if !first.Equal(utc(2026, 10, 25, 0, 30)) && !first.Equal(utc(2026, 10, 25, 1, 30)) {
		t.Fatalf("firing on the autumn night = %v, want one of the two 02:30s", first)
	}
	want := time.Date(2026, 10, 26, 2, 30, 0, 0, stockholm)
	if got := s.Next(first, stockholm); !got.Equal(want) {
		t.Errorf("Next after %v = %v, want %v: the repeated 02:30 fires once", first, got, want)
	}
	if got := s.Latest(utc(2026, 10, 25, 3, 0), stockholm); !got.Equal(first) {
		t.Errorf("Latest after both 02:30s = %v, want %v", got, first)
	}
}

// TestDailyFiresOncePerLocalDate walks two years of firings, both daylight
// saving nights each year, and checks the schedule's contract on each.
func TestDailyFiresOncePerLocalDate(t *testing.T) {
	zones := []string{"UTC", "Europe/Stockholm", "America/New_York", "Australia/Lord_Howe"}
	times := [][2]int{{0, 0}, {1, 59}, {2, 0}, {2, 30}, {2, 59}, {3, 0}, {7, 30}, {23, 59}}
	for _, zone := range zones {
		loc := location(t, zone)
		for _, hm := range times {
			s := mustDaily(t, hm[0], hm[1])
			t.Run(zone+"/"+s.String(), func(t *testing.T) {
				walkDaily(t, s, loc)
			})
		}
	}
}

func walkDaily(t *testing.T, s schedule.Spec, loc *time.Location) {
	t.Helper()
	start := time.Date(2025, 12, 31, 23, 59, 59, 0, loc)
	prev := s.Latest(start, loc)
	wantDate := time.Date(2026, 1, 1, 12, 0, 0, 0, loc)
	for range 730 {
		at := s.Next(prev, loc)
		got, want := at.In(loc).Format(time.DateOnly), wantDate.Format(time.DateOnly)
		if got != want {
			t.Fatalf("firing after %v = %v, want one on %s", prev, at, want)
		}
		if gap := at.Sub(prev); gap < 23*time.Hour || gap > 25*time.Hour {
			t.Fatalf("firing after %v = %v, %v later; want 23 to 25 hours", prev, at, gap)
		}
		if got := s.Latest(at, loc); !got.Equal(at) {
			t.Fatalf("Latest(%v) = %v, want the firing itself", at, got)
		}
		if got := s.Latest(at.Add(-time.Nanosecond), loc); !got.Equal(prev) {
			t.Fatalf("Latest just before %v = %v, want %v", at, got, prev)
		}
		prev = at
		wantDate = wantDate.AddDate(0, 0, 1)
	}
}

// TestALookAfterSleepGetsTheNewestFiring holds the owner's rule: the clock
// jumps forward by hours between two looks, as it does when the Mac wakes,
// and the second look gets one firing, the newest, not the ones it missed.
func TestALookAfterSleepGetsTheNewestFiring(t *testing.T) {
	stockholm := location(t, "Europe/Stockholm")
	tests := []struct {
		name   string
		spec   schedule.Spec
		before time.Time
		after  time.Time
		newest time.Time
	}{
		{
			name:   "every 15m, asleep 5 hours",
			spec:   mustEvery(t, 15*time.Minute),
			before: utc(2026, 12, 12, 6, 31),
			after:  utc(2026, 12, 12, 11, 38),
			newest: utc(2026, 12, 12, 11, 30),
		},
		{
			name:   "every 1m, asleep 9 hours",
			spec:   mustEvery(t, time.Minute),
			before: utc(2026, 12, 12, 0, 0).Add(10 * time.Second),
			after:  utc(2026, 12, 12, 9, 0).Add(20 * time.Second),
			newest: utc(2026, 12, 12, 9, 0),
		},
		{
			name:   "daily 07:30, asleep 3 days",
			spec:   mustDaily(t, 7, 30),
			before: time.Date(2026, 12, 9, 8, 0, 0, 0, stockholm),
			after:  time.Date(2026, 12, 12, 9, 0, 0, 0, stockholm),
			newest: time.Date(2026, 12, 12, 7, 30, 0, 0, stockholm),
		},
		{
			name:   "daily 07:30, asleep across the time",
			spec:   mustDaily(t, 7, 30),
			before: time.Date(2026, 12, 12, 1, 0, 0, 0, stockholm),
			after:  time.Date(2026, 12, 12, 7, 45, 0, 0, stockholm),
			newest: time.Date(2026, 12, 12, 7, 30, 0, 0, stockholm),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			missedFirst := tt.spec.Next(tt.before, stockholm)
			if !missedFirst.Before(tt.after) {
				t.Fatalf("the case misses no firing: next after %v is %v", tt.before, missedFirst)
			}
			got := tt.spec.Latest(tt.after, stockholm)
			if !got.Equal(tt.newest) {
				t.Errorf("Latest after the jump = %v, want the newest %v", got, tt.newest)
			}
			if next := tt.spec.Next(tt.after, stockholm); !next.After(tt.after) {
				t.Errorf("Next after the jump = %v, want a time after %v", next, tt.after)
			}
		})
	}
}

func TestKeyIsTheFiringsUTCMinute(t *testing.T) {
	stockholm := location(t, "Europe/Stockholm")
	tests := []struct {
		at   time.Time
		want string
	}{
		{utc(2026, 12, 12, 6, 30), "at-2026-12-12-0630z"},
		{time.Date(2026, 12, 12, 7, 30, 0, 0, stockholm), "at-2026-12-12-0630z"},
		{time.Date(2026, 6, 1, 7, 30, 0, 0, stockholm), "at-2026-06-01-0530z"},
		{time.Date(2026, 1, 1, 0, 0, 0, 0, stockholm), "at-2025-12-31-2300z"},
		{utc(2026, 1, 2, 3, 4), "at-2026-01-02-0304z"},
	}
	for _, tt := range tests {
		if got := schedule.Key(tt.at); got != tt.want {
			t.Errorf("Key(%v) = %q, want %q", tt.at, got, tt.want)
		}
	}
}

// TestIsKeyMatchesKeysOnly: the key of every firing over two years, in
// UTC and in a zone with daylight saving, is a key; a key that only starts
// like one, as a run started by hand may have, is not.
func TestIsKeyMatchesKeysOnly(t *testing.T) {
	stockholm := location(t, "Europe/Stockholm")
	start := utc(2025, 12, 31, 23, 0)
	for at := start; at.Before(start.AddDate(2, 0, 0)); at = at.Add(97 * time.Minute) {
		for _, in := range []time.Time{at, at.In(stockholm)} {
			if key := schedule.Key(in); !schedule.IsKey(key) {
				t.Fatalf("IsKey(Key(%v)) = false for %q, want true", in, key)
			}
		}
	}
	for _, near := range []string{
		"", "at-", "at-test", "at-2026-12-12", "at-2026-12-12-0630", "at-2026-12-12-0630Z",
		"at-2026-12-12-0630zz", "at-2026-12-12-0630z-1", "xat-2026-12-12-0630z",
		"AT-2026-12-12-0630z", "at-2026-12-12-630z", "at-26-12-12-0630z",
		"at-2026-13-12-0630z", "at-2026-02-30-0630z", "at-2026-12-12-2400z",
		"at-2026-12-12-0660z", "at-2026-12-12T0630z", "at-2026-12-12-0630z.retry",
		" at-2026-12-12-0630z", "at-+2026-12-12-0630z",
	} {
		if schedule.IsKey(near) {
			t.Errorf("IsKey(%q) = true, want false", near)
		}
	}
}

// TestKeyMakesAValidRunID checks the id against the rule moon-kit/workflow
// applies: 1 to 128 of a-z, 0-9, '.', '_' and '-', starting with a letter
// or digit, for the longest workflow name config takes (24).
func TestKeyMakesAValidRunID(t *testing.T) {
	validID := regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	key := schedule.Key(utc(2026, 12, 12, 6, 30))
	if !strings.HasPrefix(key, schedule.KeyPrefix) {
		t.Errorf("Key = %q, want the prefix %q", key, schedule.KeyPrefix)
	}
	for _, name := range []string{"a", strings.Repeat("w", 24)} {
		if id := name + "." + key; !validID.MatchString(id) {
			t.Errorf("run id %q is not valid", id)
		}
	}
}
