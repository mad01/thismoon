// Package notify archives an event to the local events service. It is the
// shared form of the ~25-line internal/notify helper every component used
// to carry its own copy of, from back when each tool was a separate Go
// module and a shared package would have needed require+replace coupling.
//
// The EmitEvent functions are best effort in both directions: a failed POST
// is dropped without a log line or an error return, because their callers
// have no reason to fail on an unreachable archive. They emit nothing from
// tests, which would otherwise pollute the live timeline during `go test`.
//
// Send is for a caller that needs to know: it returns the error, and since
// the caller names the base URL it has no test guard.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// DefaultBaseURL is where the events service listens when EVENTS_BASE_URL
// is unset.
const DefaultBaseURL = "http://127.0.0.1:7430"

// Emit budgets. The synchronous path is tighter on purpose: its caller is
// blocked on it, and a hook that runs on every tool call cannot spend two
// seconds on an archive write.
const (
	asyncTimeout = 2 * time.Second
	syncTimeout  = time.Second
)

// maxErrorBody caps how much of a refused POST's body Send reads for the
// error message; the service answers {"error": "..."} in far less.
const maxErrorBody = 4 << 10

// Event is the archive payload the events service accepts on
// POST /api/events. Kind, Key and Data are optional and left out of the
// body when empty.
type Event struct {
	Source  string            `json:"source"`
	Level   string            `json:"level"`
	Title   string            `json:"title"`
	Message string            `json:"message"`
	Tags    map[string]string `json:"tags"`
	// Kind names what happened, for readers that match on it.
	Kind string `json:"kind,omitempty"`
	// Key names this one event: the service keeps one event per source and
	// key, so a repeat is dropped.
	Key  string          `json:"key,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// EmitEvent archives an event without blocking the caller: the POST runs
// in a goroutine and its outcome is discarded. Use it from servers and
// long-running commands. A process that exits right after emitting wants
// EmitEventSync instead, since the goroutine dies with the process.
func EmitEvent(source, level, title, message string, tags map[string]string) {
	if testing.Testing() {
		return
	}
	ev := Event{Source: source, Level: level, Title: title, Message: message, Tags: tags}
	go func() { _ = post(context.Background(), BaseURL(), ev, asyncTimeout) }()
}

// EmitEventSync archives an event and waits for the POST to land, up to a
// one-second budget. Use it from CLIs and hooks that exit immediately
// afterwards, where a goroutine would be killed before the request goes
// out.
func EmitEventSync(source, level, title, message string, tags map[string]string) {
	EmitEventSyncWithin(syncTimeout, source, level, title, message, tags)
}

// EmitEventSyncWithin is EmitEventSync with the caller's budget in place of
// the one-second default. Use it from a hook whose own deadline is tighter
// than that default: a hook that holds up an agent's start, or one that
// shares a short shutdown budget with every other hook on its event.
func EmitEventSyncWithin(
	timeout time.Duration,
	source, level, title, message string,
	tags map[string]string,
) {
	if testing.Testing() {
		return
	}
	ev := Event{Source: source, Level: level, Title: title, Message: message, Tags: tags}
	_ = post(context.Background(), BaseURL(), ev, timeout)
}

// BaseURL returns the events service base URL: EVENTS_BASE_URL when set,
// otherwise DefaultBaseURL.
func BaseURL() string {
	if v := os.Getenv("EVENTS_BASE_URL"); v != "" {
		return v
	}
	return DefaultBaseURL
}

// Send posts one event to the events service at base and returns the
// outcome. Any 2xx answer is success: 201 for a new event, 200 when the
// source already held an event with ev.Key. Any other answer is an error
// carrying the status and the service's message. ctx bounds the call.
func Send(ctx context.Context, base string, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("notify: encode event: %w", err)
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		base+"/api/events",
		bytes.NewReader(body),
	)
	if err != nil {
		return fmt.Errorf("notify: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("notify: post event: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return refused(resp)
	}
	return nil
}

// refused turns a non-2xx answer into an error with its status and the
// service's message: the "error" field of a JSON body, else the body text.
func refused(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var apiErr struct {
		Error string `json:"error"`
	}
	msg := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
		msg = apiErr.Error
	}
	if msg == "" {
		return fmt.Errorf("notify: events service returned %d", resp.StatusCode)
	}
	return fmt.Errorf("notify: events service returned %d: %s", resp.StatusCode, msg)
}

// post sends one event to base within timeout. Its error is for tests; the
// exported emitters discard it.
func post(ctx context.Context, base string, ev Event, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return Send(ctx, base, ev)
}
