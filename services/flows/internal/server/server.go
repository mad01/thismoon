// Package server exposes flows over HTTP: the JSON API on runs, a held
// wait for a run to reach a wait step, the service's state, a read-only
// status page at / that renders itself from that API, plus /healthz and
// /version. The serve process is the only writer of the run stores
// (docs/adr/0037); every route here asks the app.
//
// Nothing authenticates a request: any process on this machine may drive
// the service. A web page in a browser may not, so every route first
// refuses a request whose Host is not this machine's loopback, and one
// that changes state from another origin (guard), and a request body must
// be JSON (docs/adr/0011).
package server

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/webkit"
)

// indexHTML is the status page: a webkit shell whose script reads
// /api/state and /api/runs and builds the page in the browser
// (docs/adr/0005).
//
//go:embed index.html
var indexHTML []byte

// Bounds on what a request may ask.
const (
	// maxBody is the most a request body may hold.
	maxBody = 1 << 20
	// MaxWait is the longest GET /api/wait holds, and how long it holds
	// when the request names no timeout.
	MaxWait = 30 * time.Minute
)

// Server serves the API of one app.
type Server struct {
	app  *app.App
	info buildinfo.Info
}

// New returns a Server over a, reporting info on /version.
func New(a *app.App, info buildinfo.Info) *Server {
	return &Server{app: a, info: info}
}

// Handler builds the routes, behind the guard, wrapped in request logging.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", handleIndex)
	mux.HandleFunc("POST /api/runs", s.handleStart)
	mux.HandleFunc("GET /api/runs", s.handleList)
	mux.HandleFunc("GET /api/runs/{id}", s.handleGet)
	mux.HandleFunc("POST /api/runs/{id}/values", s.handleSend)
	mux.HandleFunc("POST /api/runs/{id}/cancel", s.handleCancel)
	mux.HandleFunc("GET /api/wait", s.handleWait)
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /version", s.info.Handler())
	webkit.Mount(mux)
	return logRequests(guard(mux))
}

// loopbackNames are the names of this machine's loopback interface that a
// request's Host may carry, before the port.
var loopbackNames = []string{"localhost", "127.0.0.1", "[::1]"}

// guard refuses, before any route, a request that a web page could have
// sent: one whose Host is not a loopback name with the port the request
// came in on (a page on a name rebound to 127.0.0.1 sends its own name),
// and a cross-origin request that changes state, by
// http.CrossOriginProtection (Sec-Fetch-Site, else Origin against Host).
// The CLI, curl and the status page itself pass (docs/adr/0062).
func guard(next http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusForbidden, errors.New("flows: a request from another origin "+
			"cannot change runs; use the flows CLI or the API from this machine"))
	}))
	checked := cop.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r) {
			writeErr(w, http.StatusForbidden, fmt.Errorf("flows: Host %q is not this service: "+
				"use localhost, 127.0.0.1 or [::1] with the port serve listens on", r.Host))
			return
		}
		checked.ServeHTTP(w, r)
	})
}

// loopbackHost reports whether r's Host is a loopback name with the port
// of the address r came in on.
func loopbackHost(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	_, port, err := net.SplitHostPort(local.String())
	if err != nil {
		return false
	}
	return slices.ContainsFunc(loopbackNames, func(name string) bool {
		return strings.EqualFold(r.Host, name+":"+port)
	})
}

// handleIndex serves the status page. The page revalidates before reuse, so
// a rebuild or a webkit bump shows on the next load (docs/adr/0005).
func handleIndex(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	webkit.NoCacheHTML(w)
	_, _ = w.Write(indexHTML)
}

// startRequest is the body of POST /api/runs.
type startRequest struct {
	Workflow string          `json:"workflow"`
	Key      string          `json:"key"`
	Input    json.RawMessage `json:"input"`
}

// startResponse answers POST /api/runs: 201 for a new run, 200 when a run
// with the id was there already.
type startResponse struct {
	ID      string `json:"id"`
	Created bool   `json:"created"`
}

func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	var req startRequest
	if !decode(w, r, &req) {
		return
	}
	id, created, err := s.app.Start(req.Workflow, req.Key, req.Input)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	writeJSON(w, code, startResponse{ID: id, Created: created})
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := app.Filter{
		Workflow: q.Get("workflow"),
		Status:   workflow.Status(q.Get("status")),
		Prefix:   q.Get("prefix"),
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest,
				fmt.Errorf("flows: limit must be a number, 0 or more, got %q", l))
			return
		}
		f.Limit = n
	}
	runs, err := s.app.List(f)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	in, err := s.app.Get(r.PathValue("id"))
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

// sendRequest is the body of POST /api/runs/{id}/values.
type sendRequest struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	var req sendRequest
	if !decode(w, r, &req) {
		return
	}
	if err := s.app.Send(r.PathValue("id"), req.Name, req.Value); err != nil {
		writeAppErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// cancelRequest is the body of POST /api/runs/{id}/cancel. The body may be
// empty, with its JSON content type.
type cancelRequest struct {
	Reason string `json:"reason"`
}

// defaultCancelReason is a cancelled run's error when the request gives
// no reason.
const defaultCancelReason = "cancelled through the flows API"

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	var req cancelRequest
	if !decode(w, r, &req) {
		return
	}
	reason := cmp.Or(req.Reason, defaultCancelReason)
	if err := s.app.Cancel(r.PathValue("id"), reason); err != nil {
		writeAppErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleWait serves GET /api/wait. It holds until a selected run answers,
// the timeout passes, the client leaves or the server's base context ends
// at shutdown; the last two answer 503, which a client reads as "ask
// again".
func (s *Server) handleWait(w http.ResponseWriter, r *http.Request) {
	sel, err := parseWait(r.URL.Query())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.app.Wait(r.Context(), sel)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		writeErr(w, http.StatusServiceUnavailable,
			errors.New("flows: the wait ended: the server is shutting down or the client left"))
		return
	}
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// parseWait reads the GET /api/wait query: id and prefix repeat, for names
// the wait, timeout is a Go duration from 0s to MaxWait. The app checks
// the selection itself.
func parseWait(q url.Values) (app.Selection, error) {
	sel := app.Selection{IDs: q["id"], Prefixes: q["prefix"], For: q.Get("for"), Timeout: MaxWait}
	if t := q.Get("timeout"); t != "" {
		d, err := time.ParseDuration(t)
		if err != nil || d < 0 || d > MaxWait {
			return app.Selection{}, fmt.Errorf(
				"flows: timeout must be a Go duration from 0s to %s, such as 25m, got %q",
				MaxWait,
				t,
			)
		}
		sel.Timeout = d
	}
	return sel, nil
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.app.State())
}

// decode reads the JSON body of r into v. A Content-Type other than
// application/json is a 415: a form or a text/plain fetch, which a web
// page may send to any origin unasked, is never read. An empty body leaves
// v as it is; a body over maxBody, a field v does not have, or more than
// one value is a 400. It reports false when it has written the error.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil ||
		mediaType != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType,
			errors.New("flows: a request body needs Content-Type: application/json"))
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil && dec.More() {
		err = errors.New("more than one JSON value")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("flows: decode body: %w", err))
		return false
	}
	return true
}

// writeAppErr writes err from the app with the status its kind maps to: a
// fault of the store or the engine is a 500 that says so.
func writeAppErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, app.ErrBadInput):
		writeErr(w, http.StatusBadRequest, err)
	case errors.Is(err, app.ErrUnknownWorkflow), errors.Is(err, workflow.ErrNotFound):
		writeErr(w, http.StatusNotFound, err)
	case errors.Is(err, workflow.ErrFinished):
		writeErr(w, http.StatusConflict, err)
	default:
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("flows: store fault: %w", err))
	}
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

// logRequests logs one line per request so problems are visible in the
// service log.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf(
			"flows: %s %s (%s)",
			r.Method,
			r.URL.Path,
			time.Since(start).Round(time.Millisecond),
		)
	})
}
