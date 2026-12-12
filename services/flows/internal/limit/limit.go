// Package limit counts step tries per workflow and across all workflows in
// fixed time windows, and holds a try once a window is full. The counts
// live in one JSON file that is saved before a try is granted, so paid
// work never runs uncounted.
package limit

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// SaveFailHold is how long Take holds a try when the counts cannot be
// saved. The try is not granted, since it would run uncounted.
const SaveFailHold = time.Minute

// Limit caps the tries in one fixed window: Tries per Per. The zero Limit
// means no limit.
type Limit struct {
	Tries int
	Per   time.Duration
}

// set reports whether l is a limit, not the zero Limit.
func (l Limit) set() bool { return l != Limit{} }

// check returns an error for a Limit that is set but cannot be met.
func (l Limit) check() error {
	if l.set() && (l.Tries < 1 || l.Per <= 0) {
		return errors.New("tries must be 1 or more and per above zero")
	}
	return nil
}

// String reads as "40 tries per 24h", for a person.
func (l Limit) String() string {
	unit := "tries"
	if l.Tries == 1 {
		unit = "try"
	}
	return fmt.Sprintf("%d %s per %s", l.Tries, unit, span(l.Per))
}

// span formats d without the zero units time.Duration.String adds: 24h,
// not 24h0m0s.
func span(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

// Config is what a Limiter is made from.
type Config struct {
	// Path is the state file, limits.json in the service's state dir.
	Path string
	// Global caps the tries of all workflows together. Zero: no limit.
	Global Limit
	// Workflows caps the tries of each named workflow. A workflow that is
	// missing, or has the zero Limit, has no limit of its own.
	Workflows map[string]Limit
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// Limiter grants or holds step tries. It is safe for concurrent use.
//
// A window is fixed: it opens at the first counted try and ends at its
// start plus the current Per. The limits come from Config at each start
// and the counts from the file, so a saved window keeps its start when its
// limit changes: a shorter Per can end it at once, a longer one stretches
// it, and a lower Tries holds the next try while Used is at or above it.
// Counts for a workflow with no limit now, and the global count when there
// is no global limit, are dropped and leave the file at the next save.
type Limiter struct {
	path      string
	global    Limit
	workflows map[string]Limit // only workflows that have a limit
	now       func() time.Time

	mu     sync.Mutex
	counts counts // as last loaded or saved
}

// New returns a Limiter for cfg. It reads the state file once: a missing
// file is no counts yet, and a file it cannot read or decode is an error,
// since resetting the counts would lift a spending cap.
func New(cfg Config) (*Limiter, error) {
	if cfg.Path == "" {
		return nil, errors.New("limit: no state file path")
	}
	if err := cfg.Global.check(); err != nil {
		return nil, fmt.Errorf("limit: global: %w", err)
	}
	workflows := make(map[string]Limit, len(cfg.Workflows))
	for name, lim := range cfg.Workflows {
		if err := lim.check(); err != nil {
			return nil, fmt.Errorf("limit: workflow %s: %w", name, err)
		}
		if lim.set() {
			workflows[name] = lim
		}
	}
	saved, err := load(cfg.Path)
	if err != nil {
		return nil, err
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Limiter{
		path:      cfg.Path,
		global:    cfg.Global,
		workflows: workflows,
		now:       now,
		counts:    saved,
	}, nil
}

// Take counts one try of workflow, or holds it. A zero until means go
// ahead: the try is counted in the global window and the workflow's, and
// saved. Otherwise until is when to ask again and reason says why, in a
// line for a person. A try held by one limit counts in neither window.
func (l *Limiter) Take(workflow string) (until time.Time, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// UTC drops the monotonic reading, so a window compares by wall clock
	// both before and after a reload.
	now := l.now().UTC()
	cur := l.current(now)
	own, limited := l.workflows[workflow]
	switch {
	case l.global.set() && cur.Global.Used >= l.global.Tries:
		return cur.Global.end(l.global.Per), "global limit: " + l.global.String()
	case limited && cur.Workflows[workflow].Used >= own.Tries:
		return cur.Workflows[workflow].end(own.Per), "limit " + workflow + ": " + own.String()
	case !l.global.set() && !limited:
		return time.Time{}, ""
	}
	if l.global.set() {
		cur.Global = cur.Global.count(now)
	}
	if limited {
		cur.Workflows[workflow] = cur.Workflows[workflow].count(now)
	}
	if err := save(l.path, cur); err != nil {
		return now.Add(SaveFailHold), "limit counts not saved: " + err.Error()
	}
	l.counts = cur
	return time.Time{}, ""
}

// current returns a copy of the counts as they stand at now: each window
// that has ended is reset, and only windows that have a limit are kept.
func (l *Limiter) current(now time.Time) counts {
	cur := counts{
		Global:    l.counts.Global.at(now, l.global.Per),
		Workflows: make(map[string]window, len(l.workflows)),
	}
	for name, w := range l.counts.Workflows {
		if w = w.at(now, l.workflows[name].Per); w.Used > 0 {
			cur.Workflows[name] = w
		}
	}
	return cur
}

// Usage is one limit and its window, for the state page. ResetsAt is zero
// when no window is open.
type Usage struct {
	Tries    int
	Per      time.Duration
	Used     int
	ResetsAt time.Time
}

// MarshalJSON writes u as {"tries":40,"per":"24h","used":12,"resets_at":"..."},
// with resets_at left out when no window is open.
func (u Usage) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Tries    int       `json:"tries"`
		Per      string    `json:"per"`
		Used     int       `json:"used"`
		ResetsAt time.Time `json:"resets_at,omitzero"`
	}{u.Tries, span(u.Per), u.Used, u.ResetsAt})
}

// Snapshot is every limit and its window at one moment.
type Snapshot struct {
	// Global is nil when there is no global limit.
	Global *Usage `json:"global,omitempty"`
	// Workflows holds each workflow that has a limit, by name.
	Workflows map[string]Usage `json:"workflows"`
}

// Snapshot returns the limits and their windows now. It counts nothing and
// saves nothing.
func (l *Limiter) Snapshot() Snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur := l.current(l.now().UTC())
	snap := Snapshot{Workflows: make(map[string]Usage, len(l.workflows))}
	if l.global.set() {
		u := usage(l.global, cur.Global)
		snap.Global = &u
	}
	for name, lim := range l.workflows {
		snap.Workflows[name] = usage(lim, cur.Workflows[name])
	}
	return snap
}

// usage returns lim with the window w counted under it.
func usage(lim Limit, w window) Usage {
	u := Usage{Tries: lim.Tries, Per: lim.Per, Used: w.Used}
	if w.Used > 0 {
		u.ResetsAt = w.end(lim.Per)
	}
	return u
}
