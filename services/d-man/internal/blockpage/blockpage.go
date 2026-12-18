// Package blockpage serves the local "you're blocked" page for hosts on
// d-man's block list: a self-contained retro arcade bundled into the binary
// via go:embed, one game picked at random per visit. Extra plugin games load
// from an optional local directory (games_dir in routes.toml) — any .js file
// there, owned by the folder's owner, that calls ARCADE.register joins the
// rotation (mayServe says which files the root daemon serves). A blocked host is
// handed entirely to this handler instead of being proxied, so every path on
// it shows the game.
package blockpage

import (
	"bytes"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"github.com/mad01/thismoon/services/d-man/internal/atomicfile"
)

//go:embed assets
var assetsFS embed.FS

var indexHTML = func() []byte {
	b, err := assetsFS.ReadFile("assets/index.html")
	if err != nil {
		// Embedded at build time; a read miss is a build bug, not a runtime one.
		panic("blockpage: missing embedded asset index.html: " + err.Error())
	}
	return b
}()

// pluginMarker is where renderIndex splices <script> tags for plugin games,
// after the embedded ones so the kit is always loaded first.
const pluginMarker = "<!-- plugin-games -->"

// pluginName is the only shape a plugin script name may have: a flat,
// lowercase .js basename. Anything else falls through to the block page.
var pluginName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*\.js$`)

// Handler returns an http.Handler that serves the block page and its game
// scripts. It owns all paths on a blocked host: a .js path matching an
// embedded asset or a file in gamesDir is a game script, everything else
// renders the page. gamesDir may be empty (embedded games only); it is read
// per request, so dropping a script in hot-loads it with no restart.
func Handler(gamesDir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if name, ok := scriptName(r.URL.Path); ok {
			// Embedded first: a plugin can never shadow the kit or a bundled game.
			if b, err := assetsFS.ReadFile("assets/" + name); err == nil {
				write(w, "application/javascript; charset=utf-8", b)
				return
			}
			if b, ok := pluginScript(gamesDir, name); ok {
				write(w, "application/javascript; charset=utf-8", b)
				return
			}
		}
		write(w, "text/html; charset=utf-8", renderIndex(gamesDir))
	})
	return mux
}

// scriptName extracts a servable script basename from a request path:
// "/smash.js" -> "smash.js". Paths with directories never name a script.
func scriptName(path string) (string, bool) {
	name := strings.TrimPrefix(path, "/")
	if strings.Contains(name, "/") || !pluginName.MatchString(name) {
		return "", false
	}
	return name, true
}

// pluginScript reads one plugin game from gamesDir through a handle on the
// folder, only when mayServe allows it. The name is already validated flat by
// scriptName, so it cannot escape the directory.
func pluginScript(gamesDir, name string) ([]byte, bool) {
	if gamesDir == "" {
		return nil, false
	}
	dir, err := os.OpenRoot(gamesDir)
	if err != nil {
		return nil, false
	}
	defer func() { _ = dir.Close() }()
	b, err := atomicfile.ReadRegular(dir, name, mayServe)
	if err != nil {
		return nil, false
	}
	return b, true
}

// errNotUsers marks a game file root does not serve: a hard link, or a file
// that is not the folder owner's, or any file in a folder root owns.
var errNotUsers = errors.New("blockpage: not a file of the games folder's owner")

// mayServe is nil when the root daemon may serve a file from the games
// folder: the file has one link and is owned by the folder's owner, a user
// other than root. The daemon reads as root for any loopback client, so it
// serves the user's own files only, never one root keeps for itself. The
// folder judged is the one the handle is open on, wherever links in games_dir
// led, so a link to a folder root owns serves nothing (docs/adr/0011).
func mayServe(file, folder fs.FileInfo) error {
	st, ok := file.Sys().(*syscall.Stat_t)
	folderSt, folderOK := folder.Sys().(*syscall.Stat_t)
	if !ok || !folderOK {
		return errNotUsers
	}
	if uint64(st.Nlink) != 1 || folderSt.Uid == 0 || st.Uid != folderSt.Uid {
		return errNotUsers
	}
	return nil
}

// renderIndex replaces the plugin marker in the embedded page with <script>
// tags for the games currently in gamesDir (sorted, so load order is stable).
func renderIndex(gamesDir string) []byte {
	names := pluginGames(gamesDir)
	if len(names) == 0 {
		return bytes.Replace(indexHTML, []byte(pluginMarker), nil, 1)
	}
	var tags strings.Builder
	for _, n := range names {
		tags.WriteString(`<script src="/`)
		tags.WriteString(n)
		tags.WriteString("\"></script>\n")
	}
	return bytes.Replace(indexHTML, []byte(pluginMarker), []byte(tags.String()), 1)
}

// pluginGames lists the plugin script names in gamesDir that pluginScript
// would serve: each entry is read through a handle on the folder, its link not
// followed, and kept only when it is a regular file mayServe allows. A missing
// or unreadable directory means no plugins, never an error — the dir may
// simply not exist yet on this machine.
func pluginGames(gamesDir string) []string {
	if gamesDir == "" {
		return nil
	}
	dir, err := os.OpenRoot(gamesDir)
	if err != nil {
		return nil
	}
	defer func() { _ = dir.Close() }()
	folder, err := dir.Stat(".")
	if err != nil {
		return nil
	}
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !pluginName.MatchString(e.Name()) {
			continue
		}
		info, err := dir.Lstat(e.Name())
		if err != nil || !info.Mode().IsRegular() || mayServe(info, folder) != nil {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func write(w http.ResponseWriter, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(body)
}
