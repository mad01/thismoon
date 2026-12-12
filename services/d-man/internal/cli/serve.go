package cli

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/confdir"
	"github.com/mad01/thismoon/kit/httpserve"
	"github.com/mad01/thismoon/kit/notify"
	dman "github.com/mad01/thismoon/services/d-man"
	"github.com/mad01/thismoon/services/d-man/internal/hosts"
	"github.com/mad01/thismoon/services/d-man/internal/proxy"
	"github.com/mad01/thismoon/services/d-man/internal/settings"
	"github.com/mad01/thismoon/services/d-man/internal/tlsca"
)

var (
	flagServePort    int
	flagTLSPort      int
	flagSettingsFile string
)

// shutdownTimeout is how long in-flight requests get once serve is told to
// stop.
const shutdownTimeout = 5 * time.Second

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the reverse proxy and keep /etc/hosts in sync",
	Long: `Serve is the long-running d-man daemon. On start and on every routes.toml
change it (1) rewrites the managed /etc/hosts block and (2) rebuilds the
127.0.0.1:80 reverse proxy that routes by Host header to each backend.

It also listens on 127.0.0.1:443 to serve the block page for blocked HTTPS
hosts, minting a trusted certificate from the local CA for each route host and
block-list host. A handshake for any other name is refused. Run
"sudo d-man ca install" once so those certs are trusted.

Run as a root launchd daemon via t-man (writing /etc/hosts and binding :80/:443
all need root):
  sudo t-man --daemon add --name d-man -- d-man serve --config ~/.config/d-man/routes.toml

It answers GET and PATCH /__this/settings.json on every configured host itself:
the webkit UI settings (theme, palette, font, size, fixation) that follow the
user between .this hosts, saved to ui-settings.json beside the routes file.

It also watches its own binary and, when the file changes, stops the way a
stop signal does (in-flight requests finish) and exits 0, so a ralph rebuild
is picked up by launchd's KeepAlive relaunch: no manual restart or sudo
required.`,
	RunE: runServe,
}

func init() {
	serveCmd.Flags().
		IntVar(&flagServePort, "port", 80, "port the reverse proxy listens on (loopback only)")
	serveCmd.Flags().
		IntVar(&flagTLSPort, "tls-port", 443, "port the TLS block-page listener uses (loopback only)")
	serveCmd.Flags().StringVar(&flagCADir, "ca-dir", "",
		"directory holding the CA cert/key (default: <config dir>/ca)")
	serveCmd.Flags().StringVar(&flagSettingsFile, "settings-file", "",
		"file the UI settings are saved to (default: <config dir>/"+dman.SettingsFile+")")
	rootCmd.AddCommand(serveCmd)
}

func runServe(_ *cobra.Command, _ []string) error {
	// The TLS listener mints a leaf per configured host from this CA;
	// auto-generate it if absent so serve works before "d-man ca install"
	// trusts it. It comes first so the first routes load can hand it the hosts.
	caDir, err := resolveCADir()
	if err != nil {
		return err
	}
	ca, err := tlsca.EnsureCA(caDir)
	if err != nil {
		return fmt.Errorf("prepare local CA: %w", err)
	}

	rh, err := newReloadableHandler(ca)
	if err != nil {
		return err
	}

	httpAddr := fmt.Sprintf("127.0.0.1:%d", flagServePort)
	tlsAddr := fmt.Sprintf("127.0.0.1:%d", flagTLSPort)
	httpSrv := &http.Server{Addr: httpAddr, Handler: rh}
	tlsSrv := &http.Server{
		Addr:      tlsAddr,
		Handler:   rh,
		TLSConfig: &tls.Config{GetCertificate: ca.GetCertificate},
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A binary change ends ctx the way a stop signal does, so in-flight
	// requests finish before serve returns and the process exits 0.
	ctx, restart := context.WithCancel(ctx)
	defer restart()

	go watchLoop(ctx, rh, selfPath(), restart)
	go func() {
		<-ctx.Done()
		log.Printf("d-man: shutting down")
	}()

	// Both listeners share the reloadable handler. A real bind error on either
	// (e.g. :443 without root) returns at once; a stop waits for both to
	// finish their in-flight requests.
	errCh := make(chan error, 2)
	go func() {
		log.Printf("d-man: reverse proxy on http://%s", httpAddr)
		errCh <- httpserve.UntilDone(ctx, httpSrv, shutdownTimeout, httpSrv.ListenAndServe)
	}()
	go func() {
		log.Printf("d-man: block-page TLS listener on https://%s", tlsAddr)
		errCh <- httpserve.UntilDone(ctx, tlsSrv, shutdownTimeout, func() error {
			return tlsSrv.ListenAndServeTLS("", "")
		})
	}()

	for range 2 {
		if err := <-errCh; err != nil {
			return err
		}
	}
	return nil
}

// reloadableHandler lets the watch loop swap in a fresh proxy on config change
// without restarting the HTTP listener. settings is built once and handed to
// every proxy, so a reload never drops the settings document. ca is the TLS
// listener's CA; every reload hands it the hosts it may mint leaves for.
type reloadableHandler struct {
	settings http.Handler
	ca       *tlsca.CA

	mu sync.RWMutex
	h  http.Handler
}

// newReloadableHandler opens the settings store and loads the first routes.
// The store outlives every route reload: one document, one file. A bad first
// routes load fails here, so serve crash-loops visibly rather than serving
// nothing.
func newReloadableHandler(ca *tlsca.CA) (*reloadableHandler, error) {
	settingsPath, err := resolveSettingsFile()
	if err != nil {
		return nil, err
	}
	store := settings.Open(settingsPath, log.Default())
	log.Printf("d-man: UI settings in %s", settingsPath)
	rh := &reloadableHandler{settings: settings.Handler(store, log.Default()), ca: ca}
	if err := reloadOnce(rh); err != nil {
		return nil, err
	}
	return rh, nil
}

func (rh *reloadableHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rh.mu.RLock()
	h := rh.h
	rh.mu.RUnlock()
	h.ServeHTTP(w, r)
}

func (rh *reloadableHandler) set(h http.Handler) {
	rh.mu.Lock()
	rh.h = h
	rh.mu.Unlock()
}

// reloadOnce loads the config, rebuilds the proxy, syncs /etc/hosts, and limits
// the CA to the same hosts (route hosts plus block-list hosts, the set the
// proxy answers). On any error it returns without mutating the running handler
// or the CA, so a bad edit leaves the previous good routes and hosts in place.
func reloadOnce(rh *reloadableHandler) error {
	cfg, err := loadRoutes()
	if err != nil {
		return err
	}
	gamesDir, err := confdir.Expand(cfg.GamesDir)
	if err != nil {
		return err
	}
	h, err := proxy.New(cfg.RouteMap(), cfg.Sites(), cfg.BlockedHosts(), gamesDir, rh.settings)
	if err != nil {
		return err
	}
	// Every step that can fail runs before the hosts file is written, so a
	// failed reload changes nothing.
	res, err := hosts.Sync(flagHostsFile, cfg.Hosts())
	if err != nil {
		return err
	}
	for _, warn := range res.Warnings {
		log.Printf("d-man: %s", warn)
	}
	if res.Changed {
		hostNames := cfg.Hosts()
		log.Printf(
			"d-man: %s updated (%d hosts, backup %s)",
			flagHostsFile,
			len(hostNames),
			res.Backup,
		)
		notify.Emit(notify.Event{
			Source:  "d-man",
			Level:   "info",
			Kind:    "d-man.routes.reloaded",
			Title:   "routes reloaded",
			Message: strings.Join(hostNames, ", "),
			Tags:    map[string]string{"hosts": fmt.Sprintf("%d", len(hostNames))},
		})
	}
	rh.set(h)
	rh.ca.SetHosts(cfg.Hosts())
	log.Printf("d-man: routes loaded: %s", strings.Join(cfg.Hosts(), ", "))
	return nil
}

// resolveSettingsFile returns the UI settings file: --settings-file when set,
// else SettingsFile beside the routes file, not under root's home
// (docs/adr/0011).
func resolveSettingsFile() (string, error) {
	if flagSettingsFile != "" {
		return confdir.Expand(flagSettingsFile)
	}
	return filepath.Join(filepath.Dir(flagConfig), dman.SettingsFile), nil
}

// watchLoop reloads on routes.toml changes and SIGHUP. When the binary at
// bin is replaced it calls restart, which stops serve through the same
// shutdown as a stop signal; launchd then relaunches the new build
// (docs/adr/0035).
func watchLoop(ctx context.Context, rh *reloadableHandler, bin string, restart func()) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)

	w, err := fsnotify.NewWatcher()
	if err != nil {
		log.Printf("d-man: file watching disabled (%v); SIGHUP still reloads", err)
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				reloadOrLog(rh)
			}
		}
	}
	defer func() { _ = w.Close() }()

	cfgReal := resolvePath(flagConfig)
	watchDirOf(w, cfgReal)
	watchDirOf(w, bin)

	const debounce = 300 * time.Millisecond
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	var pendCfg, pendBin bool

	for {
		select {
		case <-ctx.Done():
			return
		case <-hup:
			pendCfg = true
			timer.Reset(debounce)
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			switch {
			case bin != "" && samePath(ev.Name, bin):
				pendBin = true
				timer.Reset(debounce)
			case cfgReal != "" && samePath(ev.Name, cfgReal):
				pendCfg = true
				timer.Reset(debounce)
			}
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			log.Printf("d-man: watch error: %v", err)
		case <-timer.C:
			if pendBin {
				log.Printf("d-man: binary changed, stopping for launchd to relaunch the new build")
				restart()
				return
			}
			if pendCfg {
				pendCfg = false
				reloadOrLog(rh)
			}
		}
	}
}

func reloadOrLog(rh *reloadableHandler) {
	if err := reloadOnce(rh); err != nil {
		log.Printf("d-man: reload failed, keeping current routes/hosts: %v", err)
		notify.Emit(notify.Event{
			Source:  "d-man",
			Level:   "error",
			Kind:    "d-man.routes.reload-failed",
			Title:   "routes reload failed",
			Message: err.Error(),
		})
	}
}

// watchDirOf watches the directory containing file, so edits that arrive via
// editor temp-file + rename (where the inode changes) are still seen.
func watchDirOf(w *fsnotify.Watcher, file string) {
	if file == "" {
		return
	}
	if err := w.Add(filepath.Dir(file)); err != nil {
		log.Printf("d-man: cannot watch %s: %v", filepath.Dir(file), err)
	}
}

// resolvePath follows symlinks (routes.toml is symlinked from the dotfiles
// repo); falls back to the cleaned path if resolution fails.
func resolvePath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// selfPath is the resolved path of the running executable, or "" if unknown.
func selfPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return resolvePath(exe)
}

func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}
