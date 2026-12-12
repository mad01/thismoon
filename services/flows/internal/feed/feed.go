// Package feed follows the events service's feed, GET /api/feed, with a
// cursor of its own saved in a file, and hands each page of events to a
// handler.
//
// The events service tracks no reader and takes no acknowledgement: the
// reader owns its cursor. A Reader saves the cursor only after the handler
// has handled the whole page, so a crash or a handler error replays the
// page from the saved cursor; delivery is at least once and the handler
// must be safe to repeat. With no cursor file the reader starts at the
// head of the feed, so a new or wiped state dir skips what is already
// there instead of replaying it (docs/adr/0062).
//
// The reader never stops on an error: a failed read, handle or save is
// recorded in its State, logged once, and tried again after RetryAfter.
package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The reads a Reader makes.
const (
	// PageSize is how many events one read asks for.
	PageSize = 200
	// Hold is how long a read waits on the events service for a new event
	// when there is none. The service answers at once when one arrives.
	Hold = 30 * time.Second
	// RetryAfter is how long the reader waits after a failed read, handle
	// or save before it tries again.
	RetryAfter = 5 * time.Second
	// readMargin is how much longer than its hold a read may take before
	// the reader gives up on it: room for the answer to travel once the
	// hold ends.
	readMargin = 10 * time.Second
	// maxErrorBody caps how much of a refused read's body goes into the
	// error; the service answers {"error": "..."} in far less.
	maxErrorBody = 4 << 10
)

// head is the after value that asks the feed for no events and its newest
// id: where a reader with no saved cursor starts.
const head = "head"

// Event is one event as the feed serves it: the fields a handler matches
// on, and Raw, the whole event as the service sent it.
type Event struct {
	ID   string            `json:"id"`
	Time time.Time         `json:"time"` // when the events service stored it
	Kind string            `json:"kind"`
	Key  string            `json:"key"`
	Tags map[string]string `json:"tags"`
	Raw  json.RawMessage   `json:"-"`
}

// Page is one read of the feed.
type Page struct {
	Events []Event // oldest first
	Cursor string  // what to read after next
	Gap    bool    // the service dropped events after the cursor read from
}

// State is how a Reader stands. The zero State is a feed not read yet.
type State struct {
	After  string    // the saved cursor; empty before the first save
	ReadAt time.Time // when a page was last read and handled in full
	Gap    bool      // the feed has reported a gap since the reader started
	GapAt  time.Time // when the last gap began
	Error  string    // why the last read, handle or save failed; empty after a success
}

// Clock is the time a Reader runs on: Now stamps its State, and Alarm
// times the pause after a failure.
type Clock interface {
	Now() time.Time
	// Alarm returns a channel that is closed once the clock reaches t,
	// and a func that releases the alarm.
	Alarm(t time.Time) (<-chan struct{}, func())
}

// Config is what a Reader runs with. Every field is required.
type Config struct {
	URL        string                                  // the events service, such as http://127.0.0.1:7430
	CursorPath string                                  // where the cursor is saved
	Handle     func(ctx context.Context, p Page) error // handles one page; called only with events
	Report     func(State)                             // gets the State after each change
	Clock      Clock
	Logf       func(format string, args ...any)
}

// Reader follows the feed. CatchUp and Follow run one after the other,
// never at once.
type Reader struct {
	cfg    Config
	client *http.Client
	after  string // the cursor to read after: head until the first page
	inGap  bool   // the last page reported a gap
	state  State
}

// New returns a Reader that starts from the cursor saved at
// cfg.CursorPath, or at the head of the feed when there is none. A cursor
// file that cannot be read is an error, with no Reader: the caller keeps
// it from reading rather than guess where to start.
func New(cfg Config) (*Reader, error) {
	after, found, err := loadCursor(cfg.CursorPath)
	if err != nil {
		return nil, err
	}
	r := &Reader{
		cfg: cfg,
		// A transport of its own, so Follow can close its connections when
		// it ends without touching another client's.
		client: &http.Client{Transport: &http.Transport{}},
		after:  head,
	}
	if found {
		r.after, r.state.After = after, after
	}
	return r, nil
}

// State returns how the reader stands now. Call it from the goroutine that
// runs the reader, or before it runs.
func (r *Reader) State() State { return r.state }

// CatchUp reads the feed to its head once: page after page with no hold,
// until a page comes back short. On a failure it records and logs the
// error and returns; Follow then tries again from the saved cursor.
func (r *Reader) CatchUp(ctx context.Context) {
	for ctx.Err() == nil {
		page, err := r.step(ctx, 0)
		if err != nil {
			r.fail(ctx, err)
			return
		}
		if len(page.Events) < PageSize {
			return
		}
	}
}

// Follow reads the feed until ctx ends, holding each read for up to Hold,
// and waits RetryAfter after each failure. It closes its connections when
// it returns.
func (r *Reader) Follow(ctx context.Context) {
	defer r.client.CloseIdleConnections()
	for ctx.Err() == nil {
		if _, err := r.step(ctx, Hold); err != nil {
			r.fail(ctx, err)
			r.sleep(ctx, RetryAfter)
		}
	}
}

// step reads one page after the cursor, holding for up to hold, hands it
// to the handler and then saves the cursor the page ends at. The cursor
// moves only once the whole page is handled.
func (r *Reader) step(ctx context.Context, hold time.Duration) (Page, error) {
	page, err := r.read(ctx, hold)
	if err != nil {
		return Page{}, err
	}
	r.noteGap(page.Gap)
	if len(page.Events) > 0 {
		if err := r.cfg.Handle(ctx, page); err != nil {
			return Page{}, fmt.Errorf("feed: handle the page after %q: %w", r.after, err)
		}
	}
	if page.Cursor != r.after {
		if err := saveCursor(r.cfg.CursorPath, page.Cursor); err != nil {
			return Page{}, err
		}
		r.after = page.Cursor
	}
	r.state.After, r.state.ReadAt, r.state.Error = r.after, r.cfg.Clock.Now(), ""
	r.cfg.Report(r.state)
	return page, nil
}

// read asks the feed for the events after the cursor, holding for up to
// hold when there are none. The read's deadline is its hold plus a
// margin, so a held read is not cut short and a hung one ends.
func (r *Reader) read(ctx context.Context, hold time.Duration) (Page, error) {
	ctx, cancel := context.WithTimeout(ctx, hold+readMargin)
	defer cancel()
	q := url.Values{
		"after": {r.after},
		"limit": {strconv.Itoa(PageSize)},
		"wait":  {hold.String()},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(r.cfg.URL, "/")+"/api/feed?"+q.Encode(), nil)
	if err != nil {
		return Page{}, fmt.Errorf("feed: build request: %w", err)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return Page{}, fmt.Errorf("feed: read the events feed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Page{}, refused(resp)
	}
	return decodePage(resp.Body)
}

// decodePage decodes one feed answer, keeping each event's JSON as served.
func decodePage(body io.Reader) (Page, error) {
	var raw struct {
		Events []json.RawMessage `json:"events"`
		Cursor string            `json:"cursor"`
		Gap    bool              `json:"gap"`
	}
	if err := json.NewDecoder(body).Decode(&raw); err != nil {
		return Page{}, fmt.Errorf("feed: decode the page: %w", err)
	}
	if len(raw.Events) > 0 && raw.Cursor == "" {
		return Page{}, fmt.Errorf("feed: the page has %d events but no cursor", len(raw.Events))
	}
	page := Page{Events: make([]Event, len(raw.Events)), Cursor: raw.Cursor, Gap: raw.Gap}
	for i, data := range raw.Events {
		if err := json.Unmarshal(data, &page.Events[i]); err != nil {
			return Page{}, fmt.Errorf("feed: decode an event: %w", err)
		}
		page.Events[i].Raw = data
	}
	return page, nil
}

// refused turns a non-200 answer into an error with its status and the
// service's message: the "error" field of a JSON body, else the body text.
func refused(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var apiErr struct {
		Error string `json:"error"`
	}
	msg := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &apiErr) == nil && apiErr.Error != "" {
		msg = apiErr.Error
	}
	return fmt.Errorf("feed: the events service answered %d: %s", resp.StatusCode, msg)
}

// noteGap records a gap the feed reports. The State keeps it until the
// reader ends, since what was dropped is gone; the log gets one line each
// time a gap begins.
func (r *Reader) noteGap(gap bool) {
	if gap && !r.inGap {
		r.cfg.Logf("flows: the event feed reports a gap after %q: events flows had not read "+
			"were dropped, and their starts and wakes are lost", r.after)
		r.state.Gap, r.state.GapAt = true, r.cfg.Clock.Now()
	}
	r.inGap = gap
}

// fail records err in the State and logs it, once until the error changes
// or a step succeeds. An error that ctx ending caused is no failure.
func (r *Reader) fail(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	if msg := err.Error(); msg != r.state.Error {
		r.cfg.Logf("flows: %v; trying again every %s", err, RetryAfter)
		r.state.Error = msg
	}
	r.cfg.Report(r.state)
}

// sleep returns once d has passed on the clock or ctx ends.
func (r *Reader) sleep(ctx context.Context, d time.Duration) {
	alarm, stop := r.cfg.Clock.Alarm(r.cfg.Clock.Now().Add(d))
	defer stop()
	select {
	case <-ctx.Done():
	case <-alarm:
	}
}
