package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/mad01/thismoon/services/csl/internal/daemon/proto"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// setupTestRepo creates a temp directory with known files and returns the path.
func setupTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	files := map[string]string{
		"main.go":        "package main\nfunc Hello() string { return \"hello\" }\n",
		"util/helper.go": "package util\nfunc Add(a, b int) int { return a + b }\n",
		"README.md":      "# Test Repo\nSome documentation\n",
	}
	for rel, content := range files {
		abs := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(abs), err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	return dir
}

// indexTestRepo indexes the test repo and returns the index directory.
func indexTestRepo(t *testing.T, repoPath string) string {
	t.Helper()
	indexDir := t.TempDir()
	repo := finder.Repo{Name: "test/repo", Path: repoPath}
	if err := search.IndexRepo(indexDir, repo, nil); err != nil {
		t.Fatalf("IndexRepo: %v", err)
	}
	return indexDir
}

// startServer indexes a test repo, starts the gRPC daemon on a temp socket,
// and returns a connected client and the socket path. The test's cleanup
// stops the daemon.
func startServer(t *testing.T, idleTimeout time.Duration) (pb.SearchDaemonClient, string) {
	t.Helper()
	socketPath := filepath.Join(t.TempDir(), "test.sock")
	return startServerAt(t, socketPath, idleTimeout), socketPath
}

// startServerAt is startServer on the socket at socketPath.
func startServerAt(
	t *testing.T,
	socketPath string,
	idleTimeout time.Duration,
) pb.SearchDaemonClient {
	t.Helper()

	repoPath := setupTestRepo(t)
	indexDir := indexTestRepo(t, repoPath)

	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(indexDir, socketPath, idleTimeout, false)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socketPath); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	conn, err := grpc.NewClient(
		"unix://"+socketPath,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial unix socket: %v", err)
	}
	t.Cleanup(func() {
		// If the server is still running, shut it down before closing the
		// connection the shutdown goes over; a server left running keeps its
		// PID file and log open until the test binary exits.
		defer func() { _ = conn.Close() }()
		select {
		case <-errCh: //nolint:errcheck // cleanup only waits for the stop
		default:
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			cl := pb.NewSearchDaemonClient(conn)
			_, _ = cl.Shutdown(ctx, &pb.ShutdownRequest{})
			select {
			case <-errCh: //nolint:errcheck // cleanup only waits for the stop
			case <-time.After(5 * time.Second):
				t.Error("daemon did not stop within 5s of the shutdown request")
			}
		}
	})

	client := pb.NewSearchDaemonClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Ping(ctx, &pb.PingRequest{}); err != nil {
		t.Fatalf("initial ping failed: %v", err)
	}

	return client
}

func TestSearch(t *testing.T) {
	client, _ := startServer(t, 5*time.Minute)

	ctx := context.Background()
	resp, err := client.Search(ctx, &pb.SearchRequest{
		Pattern: "Hello",
		Limit:   50,
		RepoNames: map[string]string{
			"test/repo": "/some/path",
		},
	})
	if err != nil {
		t.Fatalf("Search RPC: %v", err)
	}
	if len(resp.GetMatches()) == 0 {
		t.Fatal("expected at least one match for 'Hello'")
	}

	m := resp.GetMatches()[0]
	if m.GetRepo() != "test/repo" {
		t.Errorf("Repo = %q, want %q", m.GetRepo(), "test/repo")
	}
	if m.GetFile() != "main.go" {
		t.Errorf("File = %q, want %q", m.GetFile(), "main.go")
	}
}

func TestCount(t *testing.T) {
	client, _ := startServer(t, 5*time.Minute)

	ctx := context.Background()
	resp, err := client.Count(ctx, &pb.CountRequest{
		Pattern: "func",
		GroupBy: "repo",
	})
	if err != nil {
		t.Fatalf("Count RPC: %v", err)
	}
	if resp.GetTotal() < 2 {
		t.Errorf("total = %d, want >= 2 (Hello + Add)", resp.GetTotal())
	}
	if len(resp.GetResults()) == 0 {
		t.Fatal("expected at least one group result")
	}
}

func TestValidate(t *testing.T) {
	client, _ := startServer(t, 5*time.Minute)

	ctx := context.Background()

	t.Run("valid query", func(t *testing.T) {
		resp, err := client.Validate(ctx, &pb.ValidateRequest{Pattern: "Hello"})
		if err != nil {
			t.Fatalf("Validate RPC: %v", err)
		}
		if !resp.GetValid() {
			t.Errorf("expected valid=true, got false (error: %q)", resp.GetError())
		}
		if resp.GetParsed() == "" {
			t.Error("expected non-empty Parsed for valid query")
		}
	})

	t.Run("invalid query", func(t *testing.T) {
		resp, err := client.Validate(ctx, &pb.ValidateRequest{Pattern: "func (Walk"})
		if err != nil {
			t.Fatalf("Validate RPC: %v", err)
		}
		if resp.GetValid() {
			t.Error("expected valid=false for unmatched paren")
		}
		if resp.GetError() == "" {
			t.Error("expected non-empty Error for invalid query")
		}
	})
}

func TestPing(t *testing.T) {
	client, _ := startServer(t, 5*time.Minute)

	ctx := context.Background()
	_, err := client.Ping(ctx, &pb.PingRequest{})
	if err != nil {
		t.Fatalf("Ping RPC: %v", err)
	}
}

func TestShutdown(t *testing.T) {
	client, socketPath := startServer(t, 5*time.Minute)

	ctx := context.Background()
	_, err := client.Shutdown(ctx, &pb.ShutdownRequest{})
	if err != nil {
		t.Fatalf("Shutdown RPC: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socketPath); os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("socket file still exists after shutdown")
}

func TestIdleTimeout(t *testing.T) {
	_, socketPath := startServer(t, 1*time.Second)

	// The idle timer is 1 second. Wait for the server to exit.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socketPath); os.IsNotExist(err) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("server did not exit after idle timeout")
}

// errBrokenAccept is the accept failure failingListener returns.
var errBrokenAccept = errors.New("accept on a broken socket")

// failingListener fails every Accept at once with a non-temporary error,
// which ends grpc's Serve the way a broken socket does.
type failingListener struct{}

// brokenAddr is failingListener's address.
var brokenAddr = &net.UnixAddr{Name: "broken.sock", Net: "unix"}

func (failingListener) Accept() (net.Conn, error) { return nil, errBrokenAccept }
func (failingListener) Close() error              { return nil }
func (failingListener) Addr() net.Addr            { return brokenAddr }

// TestServeUntilStopsWhenServeFails pins that a Serve that fails on its own
// ends the daemon with that failure, instead of leaving it holding its socket
// and PID file, serving nothing, until the idle timer fires.
func TestServeUntilStopsWhenServeFails(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- serveUntil(ctx, cancel, grpc.NewServer(), failingListener{}) }()

	select {
	case err := <-done:
		if !errors.Is(err, errBrokenAccept) {
			t.Errorf("serveUntil = %v, want the accept failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveUntil still running 5s after Serve failed")
	}
}

// TestServeUntilStopIsNotAFailure pins that a stop through the context, the
// path a shutdown request, a signal and the idle timer take, returns nil.
func TestServeUntilStopIsNotAFailure(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() { done <- serveUntil(ctx, cancel, grpc.NewServer(), lis) }()
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveUntil after a stop = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveUntil still running 5s after the stop")
	}
}

// TestSearchSymKind pins that a sym: hit's kind survives
// the gRPC round trip, so daemon-served searches match in-process ones.
func TestSearchSymKind(t *testing.T) {
	client, _ := startServer(t, 5*time.Minute)

	resp, err := client.Search(context.Background(), &pb.SearchRequest{
		Pattern:    "sym:Hello",
		OutputMode: "content",
		Limit:      50,
		RepoNames:  map[string]string{"test/repo": "/some/path"},
	})
	if err != nil {
		t.Fatalf("Search RPC: %v", err)
	}
	if len(resp.Matches) != 1 {
		t.Fatalf("got %d matches, want 1: %+v", len(resp.Matches), resp.Matches)
	}
	if m := resp.Matches[0]; m.File != "main.go" || m.Kind != "function" {
		t.Errorf("match = %s kind %q, want main.go function", m.File, m.Kind)
	}
}
