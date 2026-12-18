package blockpage

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHandlerServesPageAndGames(t *testing.T) {
	h := Handler("")

	cases := []struct {
		path        string
		wantType    string
		wantContain string
	}{
		{"/", "text/html", "is blocked"},
		{"/some/blocked/path", "text/html", "is blocked"}, // catch-all still shows the page
		{
			"/missing.js",
			"text/html",
			"is blocked",
		}, // unknown scripts fall back to the page too
		{"/arcade.js", "application/javascript", "requestAnimationFrame"},
		{"/smash.js", "application/javascript", "ARCADE.register"},
		{"/gate.js", "application/javascript", "ARCADE.register"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := get(t, h, tc.path)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.wantType) {
				t.Errorf("Content-Type = %q, want prefix %q", ct, tc.wantType)
			}
			if body := rec.Body.String(); !strings.Contains(body, tc.wantContain) {
				t.Errorf("body for %q does not contain %q", tc.path, tc.wantContain)
			}
		})
	}
}

// Every script the page references must exist in the embedded assets, so a
// renamed or forgotten file fails here instead of 200-ing HTML at the browser.
func TestPageScriptsAreEmbedded(t *testing.T) {
	h := Handler("")
	page := string(indexHTML)
	for _, name := range []string{"arcade.js", "smash.js", "gate.js"} {
		if !strings.Contains(page, `src="/`+name+`"`) {
			t.Errorf("index.html does not reference %s", name)
		}
		rec := get(t, h, "/"+name)
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(
			ct,
			"application/javascript",
		) {
			t.Errorf("%s served as %q, want application/javascript", name, ct)
		}
	}
}

func TestPluginGames(t *testing.T) {
	dir := userTempDir(t)
	writeFile := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("rally.js", `ARCADE.register("rally", function (K) {});`)
	writeFile("zed-2.js", `ARCADE.register("zed-2", function (K) {});`)
	writeFile("Bad Name.js", `nope`)   // uppercase + space: not a plugin name
	writeFile("notes.txt", `not js`)   // wrong extension
	writeFile("smash.js", `shadowed?`) // collides with an embedded game
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(filepath.Join("sub", "deep.js"), `nested`)

	h := Handler(dir)

	t.Run("plugin scripts are served", func(t *testing.T) {
		for _, name := range []string{"rally.js", "zed-2.js"} {
			rec := get(t, h, "/"+name)
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(
				ct,
				"application/javascript",
			) {
				t.Errorf("%s served as %q, want application/javascript", name, ct)
			}
			if !strings.Contains(rec.Body.String(), "ARCADE.register") {
				t.Errorf("%s body is not the plugin script", name)
			}
		}
	})

	t.Run("page lists plugin script tags after the embedded ones", func(t *testing.T) {
		body := get(t, h, "/").Body.String()
		for _, tag := range []string{`<script src="/rally.js"></script>`, `<script src="/zed-2.js"></script>`} {
			if !strings.Contains(body, tag) {
				t.Errorf("page missing %s", tag)
			}
		}
		if strings.Contains(body, "plugin-games") {
			t.Error("page still contains the plugin marker")
		}
		if strings.Index(body, "/arcade.js") > strings.Index(body, "/rally.js") {
			t.Error("kit script must load before plugin scripts")
		}
		for _, absent := range []string{"Bad Name.js", "notes.txt", "deep.js"} {
			if strings.Contains(body, absent) {
				t.Errorf("page lists non-plugin file %s", absent)
			}
		}
	})

	t.Run("embedded game shadows a plugin with the same name", func(t *testing.T) {
		body := get(t, h, "/smash.js").Body.String()
		if !strings.Contains(body, `ARCADE.register("smash"`) {
			t.Error("embedded smash.js was shadowed by the plugin file")
		}
	})

	t.Run("invalid names fall back to the page", func(t *testing.T) {
		for _, path := range []string{"/notes.txt", "/sub/deep.js", "/../rally.js", "/Bad%20Name.js"} {
			rec := get(t, h, path)
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
				t.Errorf("%s served as %q, want the block page", path, ct)
			}
		}
	})

	t.Run("missing dir means embedded only", func(t *testing.T) {
		h := Handler(filepath.Join(dir, "does-not-exist"))
		body := get(t, h, "/").Body.String()
		if strings.Contains(body, "rally.js") || strings.Contains(body, "plugin-games") {
			t.Error("page should list only embedded games")
		}
	})
}

// The root daemon serves a game only when it is a file the folder's owner
// put there: a symlink or a hard link could name a file only root may read,
// so neither is served nor listed, while the owner's own file is.
func TestPluginGamesServeOnlyTheOwnersFiles(t *testing.T) {
	const marker = "root-only-content"
	dir := userTempDir(t)
	outside := filepath.Join(userTempDir(t), "root-only.pem")
	if err := os.WriteFile(outside, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(inside, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "rally.js"),
		[]byte(`ARCADE.register("rally", function (K) {});`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"key.js": outside, "near.js": inside} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(outside, filepath.Join(dir, "copy.js")); err != nil {
		t.Fatal(err)
	}

	h := Handler(dir)
	tests := []struct {
		name   string
		served bool
	}{
		{"rally.js", true},
		{"key.js", false},  // a symlink out of the folder
		{"near.js", false}, // a symlink to a file in the folder
		{"copy.js", false}, // a hard link
	}
	index := get(t, h, "/").Body.String()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := get(t, h, "/"+tt.name)
			isScript := strings.HasPrefix(
				rec.Header().Get("Content-Type"),
				"application/javascript",
			)
			if isScript != tt.served {
				t.Errorf("served as a script = %v, want %v", isScript, tt.served)
			}
			if strings.Contains(rec.Body.String(), marker) {
				t.Error("the answer holds the linked file's content")
			}
			listed := strings.Contains(index, `<script src="/`+tt.name+`">`)
			if listed != tt.served {
				t.Errorf("listed on the page = %v, want %v", listed, tt.served)
			}
		})
	}
}

// games_dir may be reached through a link of the user's own: the folder it
// ends at is the one judged, so the user's games still load.
func TestPluginGamesThroughALinkedFolder(t *testing.T) {
	folder := userTempDir(t)
	if err := os.WriteFile(
		filepath.Join(folder, "rally.js"),
		[]byte(`ARCADE.register("rally", function (K) {});`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(userTempDir(t), "games")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	h := Handler(link)
	if !strings.Contains(get(t, h, "/rally.js").Body.String(), "ARCADE.register") {
		t.Error("rally.js through the linked folder is not served")
	}
	if !strings.Contains(get(t, h, "/").Body.String(), `<script src="/rally.js">`) {
		t.Error("rally.js through the linked folder is not listed")
	}
}

// statInfo is a file whose owner and link count a test picks.
type statInfo struct{ st *syscall.Stat_t }

func (i statInfo) Name() string       { return "rally.js" }
func (i statInfo) Size() int64        { return 0 }
func (i statInfo) Mode() fs.FileMode  { return 0o644 }
func (i statInfo) ModTime() time.Time { return time.Time{} }
func (i statInfo) IsDir() bool        { return false }
func (i statInfo) Sys() any {
	if i.st == nil {
		return nil
	}
	return i.st
}

// Root serves a game file with one link, owned by the user who owns the
// games folder, and nothing else: not a file root owns, so a games_dir that
// names or links to a root-only folder serves nothing.
func TestMayServe(t *testing.T) {
	const user, other = 501, 502
	userFolder := &syscall.Stat_t{Uid: user}
	rootFolder := &syscall.Stat_t{Uid: 0}
	tests := []struct {
		name   string
		file   *syscall.Stat_t
		folder *syscall.Stat_t
		ok     bool
	}{
		{"the folder owner's file", &syscall.Stat_t{Uid: user, Nlink: 1}, userFolder, true},
		{
			"the owner's file with a second link",
			&syscall.Stat_t{Uid: user, Nlink: 2},
			userFolder,
			false,
		},
		{"another user's file", &syscall.Stat_t{Uid: other, Nlink: 1}, userFolder, false},
		{"root's file in the user's folder", &syscall.Stat_t{Uid: 0, Nlink: 1}, userFolder, false},
		{"root's file in root's folder", &syscall.Stat_t{Uid: 0, Nlink: 1}, rootFolder, false},
		{"a user's file in root's folder", &syscall.Stat_t{Uid: user, Nlink: 1}, rootFolder, false},
		{"no owner or link count", nil, userFolder, false},
		{"a folder with no owner", &syscall.Stat_t{Uid: user, Nlink: 1}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mayServe(statInfo{st: tt.file}, statInfo{st: tt.folder})
			if (err == nil) != tt.ok {
				t.Errorf("mayServe = %v, want allowed %v", err, tt.ok)
			}
		})
	}
}

// userTempDir is a temp folder the test's user owns. A test run as root gets
// a root-owned one, where no plugin game is served, so it skips.
func userTempDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root owns the temp folder, and a root-owned games folder serves nothing")
	}
	return t.TempDir()
}
