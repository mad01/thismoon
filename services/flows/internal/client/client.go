// Package client is the HTTP client for a running `flows serve`: start a
// run, read it, list runs, send a run a value, cancel it, wait on runs and
// read the service state. The CLI commands use it and never open the run
// stores; serve is their only writer (docs/adr/0037).
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/agentdoc"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows"
)

// How long a call may take.
const (
	// DefaultTimeout bounds every call but Wait.
	DefaultTimeout = 10 * time.Second
	// WaitMargin is how long past the hold it asked for Wait gives serve to
	// answer. serve holds a wait for up to its timeout, 30 minutes at most,
	// so no fixed client timeout fits it.
	WaitMargin = 30 * time.Second
)

// serveErrPrefix is the prefix serve puts on its error messages. The flows
// binary prints every error after its own "flows: ", so APIError drops it.
const serveErrPrefix = "flows: "

// ErrShutdown reports a wait that serve ended without an answer because it
// was shutting down (a 503 from GET /api/wait). Nothing is wrong with the
// wait: ask the same wait again once serve is back.
var ErrShutdown = errors.New("serve shut down during the wait; run the same wait again")

// ErrUnreachable reports a call that got no answer because serve did not
// take the connection, or dropped it: serve is not running, is starting
// again, or crashed during the call.
var ErrUnreachable = errors.New("flows serve not reachable")

// APIError is an answer from serve with a status of 400 or more.
type APIError struct {
	Status  int    // the HTTP status
	Message string // the error serve gave, or the status text when it gave none
}

// Error returns the message without serve's "flows: " prefix, which the
// binary prints once in front of every error.
func (e *APIError) Error() string {
	return strings.TrimPrefix(e.Message, serveErrPrefix)
}

// StartResult answers Start: the run id, and whether this call created
// the run. Created is false, and nothing changed, when the run was there.
type StartResult struct {
	ID      string `json:"id"`
	Created bool   `json:"created"`
}

// Filter picks the runs List returns. A zero field picks every run.
type Filter struct {
	Workflow string // runs of this workflow
	Status   string // runs with this status, such as waiting
	Prefix   string // runs whose id starts with this
	Limit    int    // at most this many, the oldest; 0 is no limit
}

// WaitRequest selects the runs Wait holds for: runs by id and runs whose
// id starts with a prefix.
type WaitRequest struct {
	IDs      []string
	Prefixes []string
	For      string        // the wait step a run must wait on; empty is any
	Timeout  time.Duration // how long serve holds; 0 looks once
}

// WaitResult answers Wait. Reason is waiting (Run waits on the wait),
// finished (Run, selected by id, has finished) or timeout (no Run).
type WaitResult struct {
	Reason string         `json:"reason"`
	Run    *workflow.Info `json:"run,omitempty"`
}

// State is how the service stands: the feed, the global limit and one row
// per workflow.
type State struct {
	Feed      FeedState       `json:"feed"`
	Global    *Usage          `json:"global"` // nil when there is no global limit
	Workflows []WorkflowState `json:"workflows"`
}

// FeedState is where the service stands in the events feed.
type FeedState struct {
	After  string    `json:"after"`            // the id of the last event read
	ReadAt time.Time `json:"read_at,omitzero"` // when the feed was last read
	Gap    bool      `json:"gap"`              // the feed reported lost events since serve started
	GapAt  time.Time `json:"gap_at,omitzero"`  // when the last gap began
	Error  string    `json:"error"`            // why the last read failed, if it did
}

// WorkflowState counts the runs of one workflow in flight, says how its
// schedule stands, and gives its place in the pipeline: what starts it,
// what it emits, and which workflows those kinds start or wake.
type WorkflowState struct {
	Name      string         `json:"name"`
	Workers   int            `json:"workers"`
	Pending   int            `json:"pending"`
	Running   int            `json:"running"`
	Waiting   int            `json:"waiting"`
	Held      int            `json:"held"`
	Limit     *Usage         `json:"limit"`    // nil when the workflow has no limit of its own
	Schedule  *ScheduleState `json:"schedule"` // nil when the workflow has no schedule
	StartsOn  StartsOn       `json:"starts_on"`
	WakesOn   []string       `json:"wakes_on"` // the kinds its wakes name
	Emits     Emits          `json:"emits"`
	Consumers []Consumer     `json:"consumers"`
	Sandbox   SandboxState   `json:"sandbox"`
}

// SandboxState is the sandbox the steps of a workflow run in. Mode is
// "default" (the default reach only), "granted" (the default and a grant)
// or "off" (all the access of the user serve runs as). Hosts, Reads and
// Writes are what the grant adds; a Writes path is read too. Label,
// flows.<workflow>, is on the settings file and on each denial; it is
// empty when off.
type SandboxState struct {
	Mode   string   `json:"mode"`
	Label  string   `json:"label"`
	Hosts  []string `json:"hosts"`
	Reads  []string `json:"reads"`
	Writes []string `json:"writes"`
}

// StartsOn is what starts runs of a workflow besides `flows start`: the
// kinds of its on entries (a prefix ends ".*") and its schedule, if any.
type StartsOn struct {
	Kinds    []string `json:"kinds"`
	Schedule string   `json:"schedule"` // such as "daily 07:30"; empty for none
}

// Emits names the kind a completed run emits and the kind a run emits when
// a step fails for good, each empty for none.
type Emits struct {
	Completed string `json:"completed"`
	Failed    string `json:"failed"`
}

// Consumer is a workflow that an emitted kind starts ("on") or wakes
// ("wake").
type Consumer struct {
	Kind     string `json:"kind"`
	Workflow string `json:"workflow"`
	Via      string `json:"via"`
}

// ScheduleState is how a workflow's schedule stood at the scheduler's last
// look: the next firing, and the newest firing at or before the look with
// its run, or why it has none.
type ScheduleState struct {
	Spec    string    `json:"spec"`          // "every 15m" or "daily 07:30"
	Overlap string    `json:"overlap"`       // "wait" or "start"
	Next    time.Time `json:"next,omitzero"` // zero before the first look
	Last    time.Time `json:"last,omitzero"` // zero before the first look
	Run     string    `json:"run"`           // the run id of Last
	// Skipped says why Last has no run: "waiting" (an earlier scheduled
	// run is unfinished, BlockedBy names it) or "too_old" (older than
	// prune_after). Empty when the run exists or the look failed (Error).
	Skipped   string `json:"skipped"`
	BlockedBy string `json:"blocked_by"`
	Dropped   int    `json:"dropped"` // firings that waited and never started, since serve started
	// DroppedSinceStart counts the firings dropped since a firing last
	// started: above 0 only while the run Last waits for has made one drop.
	DroppedSinceStart int    `json:"dropped_since_start"`
	Error             string `json:"error"` // why the last look could not read or start Last's run
}

// Usage is one limit and its window: Used of Tries per Per. ResetsAt is
// zero when no window is open.
type Usage struct {
	Tries    int       `json:"tries"`
	Per      string    `json:"per"`
	Used     int       `json:"used"`
	ResetsAt time.Time `json:"resets_at,omitzero"`
}

// Client talks to a running `flows serve` over its localhost HTTP API.
type Client struct {
	baseURL    string
	http       *http.Client
	timeout    time.Duration // bounds every call but Wait
	waitMargin time.Duration // Wait's time past the hold it asked for
}

// New returns a Client for the serve instance at baseURL.
func New(baseURL string) *Client {
	return &Client{
		baseURL: baseURL,
		// No client-wide timeout: each call sets its own deadline, and a
		// wait holds far longer than any other call.
		http:       &http.Client{},
		timeout:    DefaultTimeout,
		waitMargin: WaitMargin,
	}
}

// Start starts a run of the workflow with key and input, which nil leaves
// as JSON null.
func (c *Client) Start(
	ctx context.Context,
	workflowName, key string,
	input json.RawMessage,
) (StartResult, error) {
	body := struct {
		Workflow string          `json:"workflow"`
		Key      string          `json:"key"`
		Input    json.RawMessage `json:"input,omitempty"`
	}{workflowName, key, input}
	var out StartResult
	return out, c.call(ctx, http.MethodPost, "/api/runs", body, &out)
}

// Get returns the run id.
func (c *Client) Get(ctx context.Context, id string) (workflow.Info, error) {
	var out workflow.Info
	return out, c.call(ctx, http.MethodGet, "/api/runs/"+url.PathEscape(id), nil, &out)
}

// List returns the runs f picks, oldest first.
func (c *Client) List(ctx context.Context, f Filter) ([]workflow.Info, error) {
	q := url.Values{}
	setIf(q, "workflow", f.Workflow)
	setIf(q, "status", f.Status)
	setIf(q, "prefix", f.Prefix)
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	out := []workflow.Info{}
	return out, c.call(ctx, http.MethodGet, withQuery("/api/runs", q), nil, &out)
}

// Send sends value to the wait step name of the run id.
func (c *Client) Send(ctx context.Context, id, name string, value json.RawMessage) error {
	body := struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value,omitempty"`
	}{name, value}
	return c.call(ctx, http.MethodPost, "/api/runs/"+url.PathEscape(id)+"/values", body, nil)
}

// Cancel cancels the run id with reason; an empty reason lets serve give
// its own.
func (c *Client) Cancel(ctx context.Context, id, reason string) error {
	body := struct {
		Reason string `json:"reason,omitempty"`
	}{reason}
	return c.call(ctx, http.MethodPost, "/api/runs/"+url.PathEscape(id)+"/cancel", body, nil)
}

// Wait holds until a selected run answers r or r.Timeout passes, and
// returns what serve found. It gives serve r.Timeout plus WaitMargin to
// answer. A wait serve ends while shutting down is ErrShutdown.
func (c *Client) Wait(ctx context.Context, r WaitRequest) (WaitResult, error) {
	q := url.Values{"id": r.IDs, "prefix": r.Prefixes}
	setIf(q, "for", r.For)
	q.Set("timeout", r.Timeout.String())
	ctx, cancel := context.WithTimeout(ctx, max(r.Timeout, 0)+c.waitMargin)
	defer cancel()
	var out WaitResult
	err := c.do(ctx, http.MethodGet, withQuery("/api/wait", q), nil, &out)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusServiceUnavailable {
		return WaitResult{}, ErrShutdown
	}
	return out, err
}

// State returns how the service stands.
func (c *Client) State(ctx context.Context) (State, error) {
	raw, err := c.StateJSON(ctx)
	if err != nil {
		return State{}, err
	}
	var out State
	if err := json.Unmarshal(raw, &out); err != nil {
		return State{}, fmt.Errorf("decode GET /api/state: %w", err)
	}
	return out, nil
}

// StateJSON returns the GET /api/state answer as serve wrote it, with
// every field, also those State does not know.
func (c *Client) StateJSON(ctx context.Context) (json.RawMessage, error) {
	var out json.RawMessage
	return out, c.call(ctx, http.MethodGet, "/api/state", nil, &out)
}

// call is do under the default timeout.
func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.do(ctx, method, path, body, out)
}

// do sends one request with body as JSON, when not nil, and decodes a
// JSON answer into out, when not nil. A status of 400 or more is an
// *APIError; a refused connection says that serve is not reachable.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode %s %s: %w", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return c.transportErr(ctx, method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= http.StatusBadRequest {
		return apiError(res)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s: %w", method, path, err)
	}
	return nil
}

// transportErr explains a request that got no answer: the call ran out of
// time, or serve is not reachable, which points the reader at doctor.
func (c *Client) transportErr(ctx context.Context, method, path string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf(
			"%s %s: no answer from flows serve at %s: %w",
			method,
			path,
			c.baseURL,
			err,
		)
	}
	// The one transport chokepoint every CLI command goes through; Hint
	// points the reader at doctor from here (docs/adr/0009).
	return agentdoc.Hint(fmt.Errorf(
		"%w at %s: is it running? start it with 'flows serve': %w",
		ErrUnreachable, c.baseURL, err,
	), flows.Facts())
}

// apiError reads the {"error": ...} body of an answer with a status of
// 400 or more.
func apiError(res *http.Response) *APIError {
	var body struct {
		Error string `json:"error"`
	}
	raw, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(raw, &body)
	msg := body.Error
	if msg == "" {
		msg = fmt.Sprintf("serve answered %d %s", res.StatusCode, http.StatusText(res.StatusCode))
	}
	return &APIError{Status: res.StatusCode, Message: msg}
}

// setIf sets key to value in q when value is not empty.
func setIf(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

// withQuery returns path with q as its query, when q holds anything.
func withQuery(path string, q url.Values) string {
	if enc := q.Encode(); enc != "" {
		return path + "?" + enc
	}
	return path
}
