package httpserve

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// guarded starts a loopback server whose handler answers 204 behind
// LocalOnly and records each refusal as a 403 naming it. It returns the
// server's URL and port.
func guarded(t *testing.T) (string, string) {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(
		LocalOnly(next, func(w http.ResponseWriter, _ *http.Request, why Refusal) {
			http.Error(w, strconv.Itoa(int(why)), http.StatusForbidden)
		}),
	)
	t.Cleanup(srv.Close)
	return srv.URL, srv.URL[strings.LastIndex(srv.URL, ":")+1:]
}

// TestLocalOnly: a foreign Host is refused on every method, a cross-origin
// request that changes state is refused, and the requests of a CLI, of the
// service's own page and of a page behind d-man's proxy pass.
func TestLocalOnly(t *testing.T) {
	url, port := guarded(t)
	tests := []struct {
		name    string
		method  string
		host    string
		headers map[string]string
		want    Refusal // 0: passes
	}{
		{"a CLI on localhost", http.MethodPost, "localhost:" + port, nil, 0},
		{"a CLI on 127.0.0.1", http.MethodDelete, "127.0.0.1:" + port, nil, 0},
		{"a CLI on [::1]", http.MethodGet, "[::1]:" + port, nil, 0},
		{"a name in capitals", http.MethodGet, "LOCALHOST:" + port, nil, 0},
		{"the page's own POST", http.MethodPost, "127.0.0.1:" + port, map[string]string{
			"Origin": "http://127.0.0.1:" + port, "Sec-Fetch-Site": "same-origin",
		}, 0},
		{"a page behind d-man", http.MethodPost, "127.0.0.1:" + port, map[string]string{
			"Origin": "http://svc.this", "Sec-Fetch-Site": "same-origin",
		}, 0},
		{"a cross-site read", http.MethodGet, "127.0.0.1:" + port, map[string]string{
			"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site",
		}, 0},
		{"a rebound name", http.MethodGet, "evil.example:" + port, nil, ForeignHost},
		{"a rebound name, same origin", http.MethodPost, "evil.example:" + port, map[string]string{
			"Origin": "http://evil.example:" + port, "Sec-Fetch-Site": "same-origin",
		}, ForeignHost},
		{"a .this name sent straight", http.MethodGet, "svc.this:" + port, nil, ForeignHost},
		{"loopback on another port", http.MethodGet, "127.0.0.1:1", nil, ForeignHost},
		{"no port", http.MethodGet, "localhost", nil, ForeignHost},
		{"a cross-site POST", http.MethodPost, "127.0.0.1:" + port, map[string]string{
			"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site",
		}, CrossOrigin},
		{"a cross-site DELETE", http.MethodDelete, "127.0.0.1:" + port, map[string]string{
			"Sec-Fetch-Site": "cross-site",
		}, CrossOrigin},
		{"a foreign Origin alone", http.MethodPost, "127.0.0.1:" + port, map[string]string{
			"Origin": "https://evil.example",
		}, CrossOrigin},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, url+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			code, body := send(t, req)
			switch {
			case tc.want == 0 && code != http.StatusNoContent:
				t.Errorf("= %d %q, want 204", code, body)
			case tc.want != 0 && (code != http.StatusForbidden || body != strconv.Itoa(int(tc.want))):
				t.Errorf("= %d %q, want 403 with refusal %d", code, body, tc.want)
			}
		})
	}
}

// TestLocalOnlyFailsClosed: a request that did not come through a
// listener, so has no local address, is refused as a foreign Host.
func TestLocalOnlyFailsClosed(t *testing.T) {
	var got Refusal
	h := LocalOnly(
		http.NotFoundHandler(),
		func(w http.ResponseWriter, _ *http.Request, why Refusal) {
			got = why
			w.WriteHeader(http.StatusForbidden)
		},
	)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "127.0.0.1:80"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || got != ForeignHost {
		t.Fatalf("= %d, refusal %d; want 403 and ForeignHost", rec.Code, got)
	}
}

// send sends req and returns the status and the trimmed body.
func send(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body))
}
