// Package server exposes the event store over HTTP: a webkit-chromed,
// client-rendered timeline page, a JSON API the MCP server and CLI call, plus
// /version and /webkit/. The serve process is the store's only writer
// (docs/adr/0037).
package server

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/httpserve"
	"github.com/mad01/thismoon/kit/timespan"
	"github.com/mad01/thismoon/webkit"

	"github.com/mad01/thismoon/services/events/internal/event"
	"github.com/mad01/thismoon/services/events/internal/store"
)

//go:embed index.html
var indexHTML []byte

type Server struct {
	store *store.Store
	info  buildinfo.Info
	now   func() time.Time // the clock a since span counts back from
	// holding, when set, runs each time a held feed read starts to wait: a
	// seam for a test that must act only once the read waits.
	holding func()
}

// New returns a Server backed by st, reporting info on /version.
func New(st *store.Store, info buildinfo.Info) *Server {
	return &Server{store: st, info: info, now: time.Now}
}

// Handler builds the routes, behind guard, wrapped in request logging.
func (s *Server) Handler() http.Handler {
	return logRequests(guard(s.routes()))
}

// guard refuses, before any route, a request that a web page could have
// sent (docs/adr/0011): one whose Host is not a loopback name with the port
// serve listens on, and a cross-origin request that changes state, a POST
// or a DELETE (httpserve.LocalOnly). A page on a rebound name could read
// the log and purge it, and a forged event starts flows runs. The CLI, the
// MCP server, kit/notify, curl and the timeline page pass.
func guard(next http.Handler) http.Handler {
	return httpserve.LocalOnly(
		next,
		func(w http.ResponseWriter, r *http.Request, why httpserve.Refusal) {
			if why == httpserve.ForeignHost {
				writeErr(
					w,
					http.StatusForbidden,
					fmt.Errorf("events: Host %q is not this service: "+
						"use localhost, 127.0.0.1 or [::1] with the port serve listens on", r.Host),
				)
				return
			}
			writeErr(w, http.StatusForbidden, errors.New("events: a request from another origin "+
				"cannot change events; use the events CLI or the API from this machine"))
		},
	)
}

// routes builds the routes with no guard and no logging.
func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /api/events", s.handleQuery)
	mux.HandleFunc("GET /api/feed", s.handleFeed)
	mux.HandleFunc("POST /api/events", s.handleEmit)
	mux.HandleFunc("DELETE /api/events", s.handlePurge)
	mux.HandleFunc("GET /api/sources", s.handleSources)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /version", s.info.Handler())
	webkit.Mount(mux)
	return mux
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The page revalidates before reuse, so a webkit bump shows on the next
	// navigation (docs/adr/0005).
	webkit.NoCacheHTML(w)
	_, _ = w.Write(indexHTML)
}

func (s *Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.Filter{
		Source: q.Get("source"),
		Level:  q.Get("level"),
		Kind:   q.Get("kind"),
		Q:      q.Get("q"),
		Before: q.Get("before"),
	}
	var err error
	f.Since, f.AfterID, err = parseWindow(q.Get("since"), q.Get("after_id"), s.now())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if f.Level != "" && !validLevel(f.Level) {
		writeErr(
			w,
			http.StatusBadRequest,
			fmt.Errorf("invalid level %q (want info|warn|error)", f.Level),
		)
		return
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid limit %q", l))
			return
		}
		f.Limit = n
	}
	evs := s.store.Query(f)
	if evs == nil {
		evs = []event.Event{}
	}
	writeJSON(w, http.StatusOK, evs)
}

// maxEmitBody is the largest POST /api/events body serve reads. The store
// writes each event as one line, and load reads a line of at most 4 MiB
// (store readJSONL): a longer line makes it skip that source's whole file.
// The line can be six times the body, since encoding/json writes each '<',
// '>' and '&' as <, so 512 KiB keeps the worst case near 3 MiB.
const maxEmitBody = 512 << 10

// handleEmit stores one event. The body must be declared JSON: a form or a
// text/plain fetch, which a web page may send to any origin unasked, is a
// 415 and never read (docs/adr/0011).
func (s *Server) handleEmit(w http.ResponseWriter, r *http.Request) {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil ||
		mediaType != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType,
			errors.New("events: an event body needs Content-Type: application/json"))
		return
	}
	var ev event.Event
	r.Body = http.MaxBytesReader(w, r.Body, maxEmitBody)
	if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf(
				"events: body is over %d bytes (512 KiB), the most one event may hold; "+
					"put large output in a file and its path in the event", maxEmitBody))
			return
		}
		writeErr(w, http.StatusBadRequest, fmt.Errorf("decode body: %w", err))
		return
	}
	stored, created, err := s.store.Append(ev)
	if errors.Is(err, store.ErrInvalid) {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err != nil {
		// A fault of the store, not of the event: the producer may retry.
		log.Printf("events: append: %v", err)
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !created {
		writeJSON(w, http.StatusOK, emitResponse{ID: stored.ID, Duplicate: true})
		return
	}
	writeJSON(w, http.StatusCreated, emitResponse{ID: stored.ID})
}

// Bounds on GET /api/feed: a page holds feedDefaultLimit events unless limit
// asks for 1 to feedMaxLimit, and a held read waits at most feedMaxWait.
const (
	feedDefaultLimit = 200
	feedMaxLimit     = 1000
	feedMaxWait      = 60 * time.Second
)

// feedRequest is a parsed GET /api/feed query.
type feedRequest struct {
	after string        // empty, store.FeedHead or an event id
	limit int           // 1 to feedMaxLimit
	wait  time.Duration // 0 to feedMaxWait; 0 answers at once
}

// feedResponse answers GET /api/feed. Events is never null.
type feedResponse struct {
	Events []event.Event `json:"events"`
	Cursor string        `json:"cursor"`
	Gap    bool          `json:"gap"`
}

// handleFeed serves GET /api/feed: one page of the events with a kind, oldest
// first, after the reader's cursor (store.Feed).
func (s *Server) handleFeed(w http.ResponseWriter, r *http.Request) {
	req, err := parseFeed(r.URL.Query())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, s.readFeed(r.Context(), req))
}

// readFeed reads one page. With nothing to return and a wait set, it holds
// until an append wakes it, the wait ends or ctx ends (the client left, or
// the server's base context ended at shutdown), then reads once more.
func (s *Server) readFeed(ctx context.Context, req feedRequest) feedResponse {
	var timeUp <-chan time.Time
	if req.wait > 0 && req.after != store.FeedHead {
		timer := time.NewTimer(req.wait)
		defer timer.Stop()
		timeUp = timer.C
	}
	for {
		// Taken before Feed, so an append between the two still wakes us.
		changed := s.store.Changed()
		evs, cursor, gap := s.store.Feed(req.after, req.limit)
		if len(evs) > 0 || timeUp == nil {
			if evs == nil {
				evs = []event.Event{}
			}
			return feedResponse{Events: evs, Cursor: cursor, Gap: gap}
		}
		if s.holding != nil {
			s.holding()
		}
		select {
		case <-changed:
		case <-timeUp:
			timeUp = nil
		case <-ctx.Done():
			timeUp = nil
		}
	}
}

// parseFeed reads the GET /api/feed query. Each error names the parameter
// and the values it takes.
func parseFeed(q url.Values) (feedRequest, error) {
	req := feedRequest{after: q.Get("after"), limit: feedDefaultLimit}
	if req.after != "" && req.after != store.FeedHead && !event.IsID(req.after) {
		return feedRequest{}, fmt.Errorf(
			"events: after must be empty, %q or an event id such as 01761393600000000000-ab12, got %q",
			store.FeedHead,
			req.after,
		)
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > feedMaxLimit {
			return feedRequest{}, fmt.Errorf(
				"events: limit must be a number from 1 to %d, got %q", feedMaxLimit, l)
		}
		req.limit = n
	}
	if w := q.Get("wait"); w != "" {
		d, err := time.ParseDuration(w)
		if err != nil || d < 0 || d > feedMaxWait {
			return feedRequest{}, fmt.Errorf(
				"events: wait must be a Go duration from 0s to %s, such as 30s, got %q",
				feedMaxWait,
				w,
			)
		}
		req.wait = d
	}
	return req, nil
}

// emitResponse answers POST /api/events: 201 with the new event's id, or 200
// with duplicate set and the id of the event its source and key already name.
type emitResponse struct {
	ID        string `json:"id"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

// handlePurge drops events from one source: all of them, or only those with
// ID <= before. Source is required so a stray DELETE can't wipe the store.
func (s *Server) handlePurge(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	source := q.Get("source")
	if source == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("source is required"))
		return
	}
	n, err := s.store.Purge(source, q.Get("before"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"purged": n})
}

func (s *Server) handleSources(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Sources())
}

// parseWindow reads the two lower bounds a query takes. since is a time
// window in the fleet's shared grammar (kit/timespan), counted back from now.
// afterID is the exclusive event-id cursor a tail polls with. A since that is
// itself an event id is read as afterID, so pollers written before after_id
// existed keep working. Each error names the parameter that would fit.
func parseWindow(since, afterID string, now time.Time) (time.Time, string, error) {
	if afterID != "" && !event.IsID(afterID) {
		return time.Time{}, "", fmt.Errorf(
			"events: after_id must be an event id, the id field of an event a query returned "+
				"(such as 01761393600000000000-ab12), got %q; for a time window pass since=24h instead",
			afterID)
	}
	if event.IsID(since) {
		if afterID != "" {
			return time.Time{}, "", fmt.Errorf(
				"events: since %q is an event id and after_id is set too; pass the cursor once, as after_id",
				since,
			)
		}
		return time.Time{}, since, nil
	}
	bound, err := timespan.Since(since, now)
	if err != nil {
		return time.Time{}, "", fmt.Errorf(
			"events: since %w; to resume after an event id, pass it as after_id", err)
	}
	return bound, afterID, nil
}

func validLevel(level string) bool {
	switch level {
	case event.LevelInfo, event.LevelWarn, event.LevelError:
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// logRequests logs one line per request so problems are visible in t-man logs:
// t-man logs events --stderr.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf(
			"events: %s %s (%s)",
			r.Method,
			r.URL.Path,
			time.Since(start).Round(time.Millisecond),
		)
	})
}
