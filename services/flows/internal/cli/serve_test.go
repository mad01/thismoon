package cli

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/events/eventstest"
)

// serving runs serve on a loopback listener with configDir and a new
// state dir until the returned stop is called, and returns the base URL.
// stop returns what serve returned. serve follows the feed of an events
// service of the test's own, never the one on this machine.
func serving(t *testing.T, configDir string) (string, func() error) {
	t.Helper()
	t.Setenv("EVENTS_BASE_URL", eventstest.Start(t))
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, serveConfig{configDir: configDir, stateDir: t.TempDir(), listener: ln})
	}()
	stop := func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("serve did not return after its context ended")
			return nil
		}
	}
	return "http://" + ln.Addr().String(), stop
}

// getJSON polls url until it answers 200, and decodes the answer into out.
func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get(url)
		if err == nil {
			data, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if err := json.Unmarshal(data, out); err != nil {
					t.Fatalf("GET %s: decode %s: %v", url, data, err)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s never answered 200: %v", url, err)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestServeRunsWithAMissingConfigDir(t *testing.T) {
	url, stop := serving(t, filepath.Join(t.TempDir(), "absent"))
	var st struct {
		Workflows []any `json:"workflows"`
	}
	getJSON(t, url+"/api/state", &st)
	if st.Workflows == nil || len(st.Workflows) != 0 {
		t.Errorf("state workflows = %v, want an empty list", st.Workflows)
	}
	if err := stop(); err != nil {
		t.Errorf("serve after its context ended = %v, want nil", err)
	}
}

// TestServeEndsAHeldWaitAtShutdown: a held wait ends when serve is told to
// stop, and serve returns without waiting out the wait's timeout. Its
// sandbox is off, so serve needs no srt-run on PATH.
func TestServeEndsAHeldWaitAtShutdown(t *testing.T) {
	configDir := t.TempDir()
	writeFile(
		t,
		filepath.Join(configDir, "workflows", "demo.toml"),
		"[workflow.demo]\nsandbox = \"off\"\n[[workflow.demo.step]]\nname = \"ack\"\nwait = \"0\"\n",
	)
	url, stop := serving(t, configDir)
	var st map[string]any
	getJSON(t, url+"/api/state", &st)

	// Each request on a connection of its own. Once the wait's request is
	// written and a later connection has been answered, the server has
	// accepted the wait's connection (it accepts in order), and shutdown
	// waits for that request, whose context ends with serve's.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	written := make(chan struct{})
	trace := &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { close(written) },
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace),
		http.MethodGet, url+"/api/wait?prefix=demo.&for=ack&timeout=30m", nil)
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan int, 1)
	go func() {
		resp, err := client.Do(req)
		if err != nil {
			t.Errorf("the held wait: %v", err)
			held <- 0
			return
		}
		_ = resp.Body.Close()
		held <- resp.StatusCode
	}()
	<-written
	resp, err := client.Get(url + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if err := stop(); err != nil {
		t.Errorf("serve with a held wait = %v, want nil", err)
	}
	select {
	case code := <-held:
		if code != http.StatusServiceUnavailable {
			t.Errorf("the held wait ended with %d, want 503", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held wait did not end with serve")
	}
}

// TestSecondServeOnOneStateDirIsRefused: while one serve holds a state
// dir, a second on it fails at once and names the dir, before it sweeps
// the temp files a save of the first's leaves under way; once the first
// ends, the second starts.
func TestSecondServeOnOneStateDirIsRefused(t *testing.T) {
	t.Setenv("EVENTS_BASE_URL", eventstest.Start(t))
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	configDir, stateDir := t.TempDir(), t.TempDir()
	run := func() (string, func() error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- serve(ctx, serveConfig{configDir: configDir, stateDir: stateDir, listener: ln})
		}()
		return "http://" + ln.Addr().String(), func() error {
			cancel()
			return <-done
		}
	}
	url, stopFirst := run()
	var st map[string]any
	getJSON(t, url+"/api/state", &st)
	temp := filepath.Join(stateDir, ".cursor.json.12345") // a save of the first's under way
	writeFile(t, temp, "{")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := serve(ctx, serveConfig{configDir: configDir, stateDir: stateDir, addr: "127.0.0.1:0"})
	if err == nil ||
		!strings.Contains(err.Error(), "another flows serve holds the state dir "+stateDir) {
		t.Fatalf("a second serve = %v, want it refused, naming the dir", err)
	}
	if data, err := os.ReadFile(temp); err != nil || string(data) != "{" {
		t.Errorf(
			"the first serve's temp file after the second = %q, %v; want it as it was",
			data,
			err,
		)
	}

	if err := stopFirst(); err != nil {
		t.Fatalf("the first serve = %v", err)
	}
	url, stopSecond := run()
	getJSON(t, url+"/api/state", &st)
	if err := stopSecond(); err != nil {
		t.Errorf("the second serve, once the first ended = %v", err)
	}
}

func TestServeRefusesABrokenConfigWithEveryError(t *testing.T) {
	configDir := t.TempDir()
	writeFile(t, filepath.Join(configDir, "config.toml"), "prune_after = \"soon\"\n")
	writeFile(t, filepath.Join(configDir, "workflows", "demo.toml"), "[workflow.Demo]\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // a config that loaded would make serve stop at once
	err := serve(ctx, serveConfig{configDir: configDir, stateDir: t.TempDir(), addr: "127.0.0.1:0"})
	if err == nil {
		t.Fatal("serve with a broken config = nil, want an error")
	}
	for _, want := range []string{"config.toml", "prune_after", "demo.toml", "Demo"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("serve error does not hold %q:\n%v", want, err)
		}
	}
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
