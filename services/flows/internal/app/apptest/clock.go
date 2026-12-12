// Package apptest holds test helpers for code that runs an app.App.
package apptest

import (
	"slices"
	"sync"
	"time"
)

// Clock is an app.Clock that moves only when a test calls Add. It is safe
// for concurrent use.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	alarms []*alarm
}

type alarm struct {
	at time.Time
	ch chan struct{}
}

// NewClock returns a Clock that reads now.
func NewClock(now time.Time) *Clock {
	return &Clock{now: now}
}

// Now returns the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Alarm returns a channel that is closed once Add moves the clock to t or
// past it, at once when it is there already, and a func that drops the
// alarm.
func (c *Clock) Alarm(t time.Time) (<-chan struct{}, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := &alarm{at: t, ch: make(chan struct{})}
	if !c.now.Before(t) {
		close(a.ch)
		return a.ch, func() {}
	}
	c.alarms = append(c.alarms, a)
	return a.ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.alarms = slices.DeleteFunc(c.alarms, func(x *alarm) bool { return x == a })
	}
}

// Add moves the clock on by d and rings every alarm it reaches.
func (c *Clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.alarms = slices.DeleteFunc(c.alarms, func(a *alarm) bool {
		if c.now.Before(a.at) {
			return false
		}
		close(a.ch)
		return true
	})
}

// Alarms returns the times of the alarms set and not rung or dropped, in
// order, so a test can see what a loop waits for.
func (c *Clock) Alarms() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	times := make([]time.Time, len(c.alarms))
	for i, a := range c.alarms {
		times[i] = a.at
	}
	slices.SortFunc(times, time.Time.Compare)
	return times
}
