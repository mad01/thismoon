package app

import (
	"time"

	"github.com/mad01/thismoon/services/flows/internal/feed"
)

// Clock is the time an App runs on: the feed reader's Clock, so one clock
// drives both. The engines and the limiter read Now; the tick loops, and
// each engine's Tick while it has advances under way, wait for a run's
// wake time with Alarm. A test passes a clock it moves by hand, so a
// sleep, a retry or a limit window ends when the test says.
type Clock = feed.Clock

// systemClock is the wall clock.
type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func (systemClock) Alarm(t time.Time) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	timer := time.AfterFunc(time.Until(t), func() { close(ch) })
	return ch, func() { timer.Stop() }
}
