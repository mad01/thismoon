package httpserve

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"
)

// waitLimit bounds every wait in these tests, so a hang fails the test
// instead of the run.
const waitLimit = 5 * time.Second

func TestUntilDoneWaitsForInFlightRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, ln, started, release := slowServer(t)
	done := startUntilDone(ctx, srv, ln, waitLimit)
	resp := get(t, ln)

	wait(t, started, "the request to reach the handler")
	cancel()

	select {
	case err := <-done:
		t.Fatalf("UntilDone returned %v while a request was still running", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	if err := waitErr(t, done); err != nil {
		t.Fatalf("UntilDone: %v", err)
	}
	if code := waitStatus(t, resp); code != http.StatusNoContent {
		t.Fatalf("in-flight request got status %d, want %d", code, http.StatusNoContent)
	}
}

func TestUntilDoneReportsShutdownTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, ln, started, release := slowServer(t)
	t.Cleanup(func() { close(release) })
	done := startUntilDone(ctx, srv, ln, 50*time.Millisecond)
	get(t, ln)

	wait(t, started, "the request to reach the handler")
	cancel()

	if err := waitErr(t, done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("UntilDone error = %v, want one wrapping %v", err, context.DeadlineExceeded)
	}
}

func TestUntilDoneReturnsServeError(t *testing.T) {
	errBind := errors.New("bind refused")
	serve := func() error { return errBind }

	err := UntilDone(context.Background(), &http.Server{}, waitLimit, serve)
	if !errors.Is(err, errBind) {
		t.Fatalf("UntilDone error = %v, want %v", err, errBind)
	}
}

// slowServer returns a server on a loopback port whose handler closes
// started when a request arrives, then holds it open until release closes.
func slowServer(t *testing.T) (*http.Server, net.Listener, chan struct{}, chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(started)
			<-release
			w.WriteHeader(http.StatusNoContent)
		}),
		ReadHeaderTimeout: waitLimit,
	}
	return srv, ln, started, release
}

// startUntilDone runs UntilDone on srv and ln in a goroutine and returns
// the channel its result arrives on.
func startUntilDone(
	ctx context.Context, srv *http.Server, ln net.Listener, timeout time.Duration,
) chan error {
	done := make(chan error, 1)
	go func() { done <- UntilDone(ctx, srv, timeout, func() error { return srv.Serve(ln) }) }()
	return done
}

// get sends one GET to ln in a goroutine and returns the channel its status
// code arrives on, or 0 when the request failed.
func get(t *testing.T, ln net.Listener) chan int {
	t.Helper()
	status := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String())
		if err != nil {
			status <- 0
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()
	return status
}

func wait(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(waitLimit):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitErr(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for UntilDone to return")
		return nil
	}
}

func waitStatus(t *testing.T, status chan int) int {
	t.Helper()
	select {
	case code := <-status:
		return code
	case <-time.After(waitLimit):
		t.Fatal("timed out waiting for the response")
		return 0
	}
}
