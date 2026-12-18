// Package httpserve runs an http.Server until a context ends and returns
// only after the server has shut down. A shutdown started in a goroutine
// does not do that: Serve returns http.ErrServerClosed the moment Shutdown
// begins, so the caller moves on (closes its store, exits) while requests
// are still running. LocalOnly keeps web pages out of a service on
// loopback that authenticates nothing.
package httpserve

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// UntilDone calls serve, such as srv.ListenAndServe, and blocks until ctx
// ends. It then shuts srv down and returns once its in-flight requests have
// finished, or with an error wrapping context.DeadlineExceeded when they
// are still running after timeout. When serve returns first, as on a bind
// error, UntilDone returns that error without waiting for ctx.
func UntilDone(
	ctx context.Context, srv *http.Server, timeout time.Duration, serve func() error,
) error {
	errCh := make(chan error, 1)
	go func() { errCh <- serve() }()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("httpserve: shut down: %w", err)
	}
	return nil
}
