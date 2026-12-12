package client

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// holdingServer answers every request after hold, or when the client
// leaves; GET /api/wait answers {"reason":"timeout"}, any other route {}.
func holdingServer(t *testing.T, hold time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(hold):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/wait" {
			_, _ = w.Write([]byte(`{"reason":"timeout"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestWaitOutlivesTheDefaultTimeout: a wait that serve holds longer than
// the default timeout still gets its answer, while another call to the
// same slow serve is cut at the default timeout.
func TestWaitOutlivesTheDefaultTimeout(t *testing.T) {
	const hold = 200 * time.Millisecond
	srv := holdingServer(t, hold)
	c := New(srv.URL)
	c.timeout = 20 * time.Millisecond
	c.waitMargin = 5 * time.Second

	res, err := c.Wait(t.Context(), WaitRequest{Prefixes: []string{"demo."}, Timeout: hold})
	if err != nil {
		t.Fatalf("Wait held %s with a default timeout of %s: %v", hold, c.timeout, err)
	}
	if res.Reason != "timeout" {
		t.Errorf("Wait = %+v, want reason timeout", res)
	}

	_, err = c.Get(t.Context(), "demo.k1")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("Get from a serve that holds %s = %v, want it cut at %s", hold, err, c.timeout)
	}
}

// TestWaitEndsAfterItsTimeoutAndTheMargin: a serve that never answers a
// wait does not hold the client forever.
func TestWaitEndsAfterItsTimeoutAndTheMargin(t *testing.T) {
	srv := holdingServer(t, time.Hour)
	c := New(srv.URL)
	c.waitMargin = 50 * time.Millisecond

	start := time.Now()
	_, err := c.Wait(t.Context(), WaitRequest{IDs: []string{"demo.k1"}, Timeout: 0})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait on a serve that never answers = %v, want the deadline", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Wait gave up after %s, want about the %s margin", took, c.waitMargin)
	}
}

// TestWaitSendsTheSelection: ids and prefixes repeat in the query, and the
// timeout is always sent, 0s included, since serve reads a missing one as
// its longest hold.
func TestWaitSendsTheSelection(t *testing.T) {
	queries := make(chan url.Values, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		_, _ = w.Write([]byte(`{"reason":"timeout"}`))
	}))
	defer srv.Close()

	_, err := New(srv.URL).Wait(t.Context(), WaitRequest{
		IDs:      []string{"demo.k1", "demo.k2"},
		Prefixes: []string{"other."},
		For:      "ack",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := <-queries
	want := map[string][]string{
		"id":      {"demo.k1", "demo.k2"},
		"prefix":  {"other."},
		"for":     {"ack"},
		"timeout": {"0s"},
	}
	for k, v := range want {
		if !slices.Equal(got[k], v) {
			t.Errorf("query %s = %v, want %v", k, got[k], v)
		}
	}
}

// TestShutdownIsItsOwnError: a 503 from GET /api/wait is ErrShutdown; a
// 503 from any other route stays an *APIError with the status.
func TestShutdownIsItsOwnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"flows: the wait ended: the server is shutting down"}`))
	}))
	defer srv.Close()
	c := New(srv.URL)

	_, err := c.Wait(t.Context(), WaitRequest{IDs: []string{"demo.k1"}})
	if !errors.Is(err, ErrShutdown) {
		t.Errorf("Wait answered 503 = %v, want ErrShutdown", err)
	}
	_, err = c.Get(t.Context(), "demo.k1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable ||
		errors.Is(err, ErrShutdown) {
		t.Errorf("Get answered 503 = %#v, want an *APIError with 503 that is not ErrShutdown", err)
	}
}

// TestAPIErrorCarriesStatusAndMessage: an error answer keeps its status
// and serve's message; the message prints without serve's "flows: "
// prefix, and an answer with no JSON error says its status.
func TestAPIErrorCarriesStatusAndMessage(t *testing.T) {
	tests := []struct {
		name    string
		code    int
		body    string
		message string
		printed string
	}{
		{
			name:    "json error",
			code:    http.StatusNotFound,
			body:    `{"error":"flows: unknown workflow \"nope\""}`,
			message: `flows: unknown workflow "nope"`,
			printed: `unknown workflow "nope"`,
		},
		{
			name:    "no json",
			code:    http.StatusBadGateway,
			body:    "upstream down",
			message: "serve answered 502 Bad Gateway",
			printed: "serve answered 502 Bad Gateway",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.code)
					_, _ = w.Write([]byte(tc.body))
				}),
			)
			defer srv.Close()

			_, err := New(srv.URL).Start(t.Context(), "nope", "k1", nil)
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("Start = %v, want an *APIError", err)
			}
			if apiErr.Status != tc.code || apiErr.Message != tc.message ||
				err.Error() != tc.printed {
				t.Errorf("APIError = %d %q printing %q, want %d %q printing %q",
					apiErr.Status, apiErr.Message, err.Error(), tc.code, tc.message, tc.printed)
			}
		})
	}
}

// TestRefusedConnectionSaysServeIsNotRunning: with nothing on the port,
// every call says serve is not reachable and points at doctor.
func TestRefusedConnectionSaysServeIsNotRunning(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	_ = ln.Close()

	_, err = New(base).State(t.Context())
	if err == nil {
		t.Fatal("State with nothing listening succeeded")
	}
	for _, want := range []string{"not reachable at " + base, "flows serve", "flows doctor"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
