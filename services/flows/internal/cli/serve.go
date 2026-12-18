package cli

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/httpserve"
	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/server"
)

// shutdownTimeout is how long in-flight requests get to finish once serve is
// told to stop.
const shutdownTimeout = 5 * time.Second

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the workflows and the flows HTTP API",
	Long: `Serve loads the workflows the config declares, advances their runs, and
answers the JSON API on localhost: start, get, list, send a value, cancel,
a held wait for a run to reach a wait step, and the service's state.

serve follows the events service's feed (events_url in config.toml, by
default the events service on this machine) with a cursor saved in the
state directory, and only reads it: an event starts a run of each workflow
whose "on" matches its kind, and a wake sends it to a waiting run. serve
writes an event only for a workflow with emit, when a run completes. Every
hour it removes the finished runs older than prune_after.

serve is the only process that writes the run stores under the state
directory. It creates the state directory on start and holds its lock,
serve.lock, until it ends: a second serve on the same directory stops at
once and names it. A missing config directory declares no workflows; a
config with any error stops serve with every error printed.`,
	Args: cobra.NoArgs,
	RunE: runServe,
}

func init() {
	rootCmd.AddCommand(serveCmd)
}

func runServe(_ *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, serveConfig{
		configDir: flagConfigDir,
		stateDir:  flagStateDir,
		addr:      listenAddr(flagPort),
	})
}

// serveConfig is what serve runs with.
type serveConfig struct {
	configDir string
	stateDir  string
	addr      string       // where to listen, when listener is nil
	listener  net.Listener // a listener to serve on, for a test
	// wrap, when set, wraps the API handler, for a test that has to know
	// when a request reached it.
	wrap func(http.Handler) http.Handler
}

// serve runs the app and the HTTP server until ctx ends, then stops both
// and returns once the app's loops and the held requests have ended. It
// takes the state directory's lock before anything else reads or writes
// the directory, and holds it until it returns.
func serve(ctx context.Context, sc serveConfig) error {
	if err := os.MkdirAll(sc.stateDir, 0o755); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	lock, err := lockStateDir(sc.stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()
	cfg, err := config.Load(config.Dirs{Config: sc.configDir, State: sc.stateDir})
	if err != nil {
		return fmt.Errorf("load config %s:\n%w", sc.configDir, err)
	}
	a, err := app.New(cfg, sc.stateDir, nil)
	if err != nil {
		return err
	}
	ln := sc.listener
	if ln == nil {
		if ln, err = net.Listen("tcp", sc.addr); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	handler := server.New(a, buildinfo.Get()).Handler()
	if sc.wrap != nil {
		handler = sc.wrap(handler)
	}
	srv := &http.Server{
		Handler: handler,
		// Requests derive from ctx, so a held wait ends at shutdown instead
		// of holding it past shutdownTimeout. The server sets no read or
		// write timeout, which would cut a wait short.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		a.Run(ctx)
	}()
	log.Printf("flows: serving on http://%s (config %s, %d workflows, state %s)",
		ln.Addr(), sc.configDir, len(cfg.Workflows), sc.stateDir)
	err = httpserve.UntilDone(ctx, srv, shutdownTimeout, func() error { return srv.Serve(ln) })
	cancel() // ends the app's loops also when the server failed first
	<-ran
	return err
}

// lockFile is the lock serve holds on its state directory, in it.
const lockFile = "serve.lock"

// lockStateDir takes the state directory dir for this serve until the
// lock is let go, or fails at once when another process holds it. Two
// serves on one directory would each advance the same runs, and run a
// step twice, and the second would remove temp files the first is still
// writing.
func lockStateDir(dir string) (*flock.Flock, error) {
	fl := flock.New(filepath.Join(dir, lockFile))
	locked, err := fl.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock the state dir %s: %w", dir, err)
	}
	if !locked {
		return nil, fmt.Errorf("another flows serve holds the state dir %s; stop it, "+
			"or give this one another --state-dir", dir)
	}
	return fl, nil
}

// listenAddr pins the loopback interface: nothing authenticates requests, so
// the server must stay reachable only from localhost (docs/adr/0011).
func listenAddr(port int) string {
	return fmt.Sprintf("127.0.0.1:%d", port)
}
