package cli

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestWhileServingWaitsForWork pins the order runServe's store close
// depends on: when serve returns, work's context ends, and whileServing
// returns only after work has returned.
func TestWhileServingWaitsForWork(t *testing.T) {
	const waitLimit = 5 * time.Second
	stopped := make(chan struct{})
	release := make(chan struct{})
	work := func(ctx context.Context) {
		<-ctx.Done()
		close(stopped)
		<-release
	}
	errBind := errors.New("bind refused")
	done := make(chan error, 1)
	go func() {
		done <- whileServing(context.Background(), work, func(context.Context) error {
			return errBind
		})
	}()

	select {
	case <-stopped:
	case <-time.After(waitLimit):
		t.Fatal("work's context did not end once serve returned")
	}
	select {
	case err := <-done:
		t.Fatalf("whileServing returned %v while work was still running", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, errBind) {
			t.Fatalf("whileServing error = %v, want %v", err, errBind)
		}
	case <-time.After(waitLimit):
		t.Fatal("whileServing did not return after work did")
	}
}
