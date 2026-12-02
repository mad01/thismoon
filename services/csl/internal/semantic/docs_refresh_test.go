package semantic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// hermeticHome points HOME and the XDG config, state and cache dirs at a
// temp folder, so nothing a test runs can reach a real index.
func hermeticHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
}

// recordingEmbedder is a keywordEmbedder that records the document texts it
// embeds and can fail a document embed: failOn is the 1-based call that
// returns errEmbedDown, 0 for none. A text holding zeroOn, when set, gets an
// all-zero vector, which the shared embed path refuses. Queries always pass.
type recordingEmbedder struct {
	keywordEmbedder
	mu     sync.Mutex
	texts  []string
	calls  int
	failOn int
	zeroOn string
}

var errEmbedDown = errors.New("ollama went away")

func (r *recordingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	r.mu.Lock()
	r.calls++
	if r.failOn > 0 && r.calls >= r.failOn {
		r.mu.Unlock()
		return nil, errEmbedDown
	}
	r.texts = append(r.texts, texts...)
	r.mu.Unlock()
	vecs, err := r.keywordEmbedder.Embed(ctx, texts)
	for i, text := range texts {
		if r.zeroOn != "" && strings.Contains(text, r.zeroOn) {
			vecs[i] = make([]float32, r.Dim())
		}
	}
	return vecs, err
}

func (r *recordingEmbedder) embedded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.texts)
}

// refreshFixture is one built docs source, acme/handbook taken whole.
type refreshFixture struct {
	dir, root string
	sources   []config.DocsSource
	emb       *recordingEmbedder
}

func newRefreshFixture(t *testing.T) refreshFixture {
	t.Helper()
	hermeticHome(t)
	repo := docsRepo(t, "acme/handbook", map[string]string{
		"retries.md":       "# Retries\n\nRetry with backoff.\n",
		"storage.md":       "# Storage\n\nOne database per service.\n",
		"logging.md":       "# Logging\n\nLog once.\n",
		"guide/rollout.md": "# Rollout\n\nShip behind a flag.\n",
	})
	f := refreshFixture{
		dir:     t.TempDir(),
		root:    repo.Path,
		sources: []config.DocsSource{{Repo: "acme/handbook", Paths: []string{"."}}},
		emb: &recordingEmbedder{keywordEmbedder: keywordEmbedder{
			words: []string{"retry", "database", "log", "rollback", "canary"},
		}},
	}
	buildDocs(t, f.dir, "m1", f.emb.keywordEmbedder, f.sources, []finder.Repo{repo}, nil)
	return f
}

// storePath is the source's store file.
func (f refreshFixture) storePath() string {
	return docsStorePath(f.dir, "acme/handbook")
}

// storeBytes reads the store file whole.
func (f refreshFixture) storeBytes(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(f.storePath())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// storedHash is the content hash the store on disk holds for rel.
func (f refreshFixture) storedHash(t *testing.T, rel string) string {
	t.Helper()
	store, err := LoadStore(f.storePath())
	if err != nil {
		t.Fatal(err)
	}
	return store.Files()[rel]
}

// search runs a docs search with refresh r over path.
func (f refreshFixture) search(t *testing.T, query, path string, r *DocsRefresh) DocsResult {
	t.Helper()
	res, err := SearchDocs(context.Background(), DocsQuery{
		Dir: f.dir, Model: "m1", Embedder: f.emb, Sources: f.sources,
		Query: query, Path: path, Refresh: r,
	})
	if err != nil {
		t.Fatalf("SearchDocs: %v", err)
	}
	return res
}

// refreshCounts counts what a DocsRefresh was asked to do.
type refreshCounts struct {
	prepares, locks, unlocks int
	// onLock, when set, runs inside Lock, as another writer would just
	// before the refresh gets the lock.
	onLock func()
}

// refresh returns a DocsRefresh whose Prepare and Lock count their calls
// and return prepareErr and lockErr.
func (c *refreshCounts) refresh(prepareErr, lockErr error) *DocsRefresh {
	return &DocsRefresh{
		Prepare: func(context.Context) error {
			c.prepares++
			return prepareErr
		},
		Lock: func() (func(), error) {
			c.locks++
			if c.onLock != nil {
				c.onLock()
			}
			if lockErr != nil {
				return nil, lockErr
			}
			return func() { c.unlocks++ }, nil
		},
	}
}

func paths(res DocsResult) []string {
	var out []string
	for _, f := range res.Files {
		out = append(out, f.Path)
	}
	return out
}

// TestSearchDocsRefreshEmbedsEditedNote: a tracked note edited after the
// build is embedded before the search ranks, so its new text is what ranks,
// and the store on disk holds it. The model check and the embed run before
// the writers' lock is taken, so the lock covers the merge and save only.
func TestSearchDocsRefreshEmbedsEditedNote(t *testing.T) {
	f := newRefreshFixture(t)
	body := "# Storage\n\nRollback the database by hand, rollback first.\n"
	writeFile(t, f.root, "storage.md", body)

	var c refreshCounts
	var preparesAtLock, embedsAtLock int
	c.onLock = func() {
		preparesAtLock, embedsAtLock = c.prepares, len(f.emb.embedded())
	}
	res := f.search(t, "rollback", "", c.refresh(nil, nil))
	if preparesAtLock != 1 || embedsAtLock == 0 {
		t.Errorf("at lock time: prepares %d, texts embedded %d; want the check and the embed done",
			preparesAtLock, embedsAtLock)
	}
	if c.unlocks != c.locks {
		t.Errorf("locks %d, unlocks %d; want every lock released", c.locks, c.unlocks)
	}
	if got := paths(res); len(got) == 0 || got[0] != "storage.md" {
		t.Fatalf("files = %v, want storage.md first", got)
	}
	if res.Changed != 0 {
		t.Errorf("changed = %d, want 0 once the note is embedded", res.Changed)
	}
	if got, want := f.storedHash(t, "storage.md"), hashContent([]byte(body)); got != want {
		t.Errorf("stored hash = %s, want the edited text's %s", got, want)
	}
	if c.prepares != 1 || c.locks != 1 {
		t.Errorf("prepares %d, locks %d; want one of each", c.prepares, c.locks)
	}
}

// TestSearchDocsRefreshNothingChanged: with nothing changed since the build,
// a search embeds the query only, and takes no lock and runs no check.
func TestSearchDocsRefreshNothingChanged(t *testing.T) {
	f := newRefreshFixture(t)
	before := f.storeBytes(t)
	var c refreshCounts
	for range 2 {
		if res := f.search(t, "retry", "", c.refresh(nil, nil)); res.Changed != 0 || len(res.Files) == 0 {
			t.Fatalf("result = %+v, want files and nothing changed", res)
		}
	}
	if got := f.emb.embedded(); len(got) != 0 {
		t.Errorf("document embeds %q, want none", got)
	}
	if c.prepares != 0 || c.locks != 0 {
		t.Errorf("prepares %d, locks %d; want none", c.prepares, c.locks)
	}
	if string(f.storeBytes(t)) != string(before) {
		t.Error("store file changed with nothing to change")
	}
}

// noteOfSize is a markdown note of exactly n bytes.
func noteOfSize(n int) string {
	const head, line = "# New\n\n", "Rollback plan.\n"
	return (head + strings.Repeat(line, n/len(line)+1))[:n]
}

// TestSearchDocsRefreshAnswersFromStoreWhenItCannot: over the file cap or
// the size bound, with the backend not ready, the pin check failing or an
// embed failing partway, the search answers from the store as built, takes
// no lock, counts the changed files for the note, and leaves the store file
// byte for byte. With the lock held it embeds first, so it tries the lock
// once and still leaves the file as built.
func TestSearchDocsRefreshAnswersFromStoreWhenItCannot(t *testing.T) {
	pinErr := &PinError{Detail: "Ollama serves acme-embed from file sha256 2222, the pin is 1111"}
	tests := []struct {
		name  string
		edits int
		// size is each new note's size in bytes; 0 for a short note.
		size                int
		prepareErr, lockErr error
		failOn              int
		wantLocks           int
		wantEmbeds          bool
	}{
		{name: "over the cap", edits: DocsRefreshMaxFiles + 1},
		{name: "one file over the size bound", edits: 1, size: DocsRefreshMaxBytes + 1},
		{name: "files over the size bound together", edits: 2, size: DocsRefreshMaxBytes/2 + 1},
		{name: "lock held", edits: 1, lockErr: errors.New("another sync is running"), wantLocks: 1, wantEmbeds: true},
		{name: "backend not ready", edits: 1, prepareErr: errors.New("ollama unreachable")},
		{name: "pin mismatch", edits: 1, prepareErr: pinErr},
		{name: "embed fails partway", edits: 2, failOn: 2, wantEmbeds: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRefreshFixture(t)
			before := f.storeBytes(t)
			body := "# New\n\nRollback plan.\n"
			if tt.size > 0 {
				body = noteOfSize(tt.size)
			}
			for i := range tt.edits {
				writeFile(t, f.root, fmt.Sprintf("new/note-%d.md", i), body)
			}
			gitStage(t, f.root)
			f.emb.failOn = tt.failOn

			var c refreshCounts
			res := f.search(t, "retry", "", c.refresh(tt.prepareErr, tt.lockErr))
			if res.Changed != tt.edits {
				t.Errorf("changed = %d, want %d", res.Changed, tt.edits)
			}
			if len(res.Files) == 0 || res.Files[0].Path != "retries.md" {
				t.Errorf("files = %v, want the built store's answer, retries.md first", paths(res))
			}
			if string(f.storeBytes(t)) != string(before) {
				t.Error("store file changed, want it as built")
			}
			if c.locks != tt.wantLocks {
				t.Errorf("locks = %d, want %d", c.locks, tt.wantLocks)
			}
			if got := f.emb.embedded(); (len(got) > 0) != tt.wantEmbeds {
				t.Errorf("document embeds %q, want any: %v", got, tt.wantEmbeds)
			}
		})
	}
}

// TestSearchDocsRefreshDropsRemovedFile: a note removed from the checkout
// drops out of results and out of the store, with no model call.
func TestSearchDocsRefreshDropsRemovedFile(t *testing.T) {
	f := newRefreshFixture(t)
	if got := paths(f.search(t, "log", "", nil)); !slices.Contains(got, "logging.md") {
		t.Fatalf("files before = %v, want logging.md", got)
	}
	if err := os.Remove(filepath.Join(f.root, "logging.md")); err != nil {
		t.Fatal(err)
	}
	gitStage(t, f.root)

	var c refreshCounts
	res := f.search(t, "log", "", c.refresh(errors.New("no backend needed"), nil))
	if got := paths(res); slices.Contains(got, "logging.md") {
		t.Errorf("files = %v, want logging.md gone", got)
	}
	if res.Changed != 0 || f.storedHash(t, "logging.md") != "" {
		t.Errorf("changed %d, stored hash %q; want logging.md dropped from the store",
			res.Changed, f.storedHash(t, "logging.md"))
	}
	if c.prepares != 0 || len(f.emb.embedded()) != 0 {
		t.Errorf("prepares %d, embeds %q; want no model call for a removal",
			c.prepares, f.emb.embedded())
	}
}

// TestSearchDocsRefreshDropsRemovedFileWhenItCannotEmbed: with more changed
// files than a search embeds, the backend not ready or an embed failing, a
// note removed from the checkout still drops out of results and out of the
// store under the lock, and the note counts only the files left unembedded.
func TestSearchDocsRefreshDropsRemovedFileWhenItCannotEmbed(t *testing.T) {
	tests := []struct {
		name       string
		edits      int
		prepareErr error
		failOn     int
		wantPrep   int
	}{
		{name: "over the cap", edits: DocsRefreshMaxFiles + 1},
		{name: "backend not ready", edits: 1, prepareErr: errors.New("ollama unreachable"), wantPrep: 1},
		{name: "embed fails", edits: 1, failOn: 1, wantPrep: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRefreshFixture(t)
			for i := range tt.edits {
				writeFile(t, f.root, fmt.Sprintf("new/note-%d.md", i), "# New\n\nRollback plan.\n")
			}
			if err := os.Remove(filepath.Join(f.root, "logging.md")); err != nil {
				t.Fatal(err)
			}
			gitStage(t, f.root)
			f.emb.failOn = tt.failOn

			var c refreshCounts
			res := f.search(t, "log", "", c.refresh(tt.prepareErr, nil))
			if got := paths(res); slices.Contains(got, "logging.md") {
				t.Errorf("files = %v, want logging.md gone", got)
			}
			if res.Changed != tt.edits {
				t.Errorf("changed = %d, want %d: the new notes only", res.Changed, tt.edits)
			}
			if f.storedHash(t, "logging.md") != "" || f.storedHash(t, "new/note-0.md") != "" {
				t.Errorf("stored logging.md %q, new/note-0.md %q; want the removal saved and no new note",
					f.storedHash(t, "logging.md"), f.storedHash(t, "new/note-0.md"))
			}
			if c.prepares != tt.wantPrep || c.locks != 1 || c.unlocks != 1 {
				t.Errorf("prepares %d, locks %d, unlocks %d; want %d, 1, 1",
					c.prepares, c.locks, c.unlocks, tt.wantPrep)
			}
		})
	}
}

// TestSearchDocsRefreshLeavesUntrackedOut: a markdown file git does not
// track stays out of the search, as it stays out of a build.
func TestSearchDocsRefreshLeavesUntrackedOut(t *testing.T) {
	f := newRefreshFixture(t)
	writeFile(t, f.root, "draft.md", "# Draft\n\nRollback rollback rollback.\n")

	var c refreshCounts
	res := f.search(t, "rollback", "", c.refresh(nil, nil))
	if got := paths(res); slices.Contains(got, "draft.md") {
		t.Errorf("files = %v, want the untracked draft.md left out", got)
	}
	if res.Changed != 0 || c.locks != 0 || len(f.emb.embedded()) != 0 {
		t.Errorf("changed %d, locks %d, embeds %q; want nothing to refresh",
			res.Changed, c.locks, f.emb.embedded())
	}
}

// TestSearchDocsRefreshKeepsToPath: a search narrowed to a path embeds and
// counts the changed files under it only; the rest wait, and the status
// counts them.
func TestSearchDocsRefreshKeepsToPath(t *testing.T) {
	f := newRefreshFixture(t)
	writeFile(t, f.root, "guide/rollout.md", "# Rollout\n\nCanary first, canary always.\n")
	writeFile(t, f.root, "storage.md", "# Storage\n\nCanary the database.\n")

	res := f.search(t, "canary", "guide", &DocsRefresh{})
	if got := paths(res); !slices.Equal(got, []string{"guide/rollout.md"}) {
		t.Errorf("files = %v, want guide/rollout.md alone", got)
	}
	if res.Changed != 0 {
		t.Errorf("changed = %d, want 0: storage.md is outside the path", res.Changed)
	}
	for _, text := range f.emb.embedded() {
		if strings.Contains(text, "database") {
			t.Errorf("embedded %q, outside the search's path", text)
		}
	}
	status := DocsStatus(f.dir, DocsModel{Name: "m1", Dim: f.emb.Dim()}, f.sources)
	if status[0].Changed != 1 {
		t.Errorf("status changed = %d, want 1 (storage.md)", status[0].Changed)
	}
}

// TestSearchDocsRefreshSkipsStaleStore: a store built with another model
// keeps today's note and is never refreshed: no lock, check or embed.
func TestSearchDocsRefreshSkipsStaleStore(t *testing.T) {
	f := newRefreshFixture(t)
	writeFile(t, f.root, "storage.md", "# Storage\n\nRollback.\n")
	var c refreshCounts
	res, err := SearchDocs(context.Background(), DocsQuery{
		Dir: f.dir, Model: "m2", Embedder: f.emb, Sources: f.sources,
		Query: "rollback", Refresh: c.refresh(nil, nil),
	})
	if err != nil {
		t.Fatalf("SearchDocs: %v", err)
	}
	if !slices.Equal(res.Stale, []string{"acme/handbook"}) || res.Changed != 0 {
		t.Errorf("stale %v, changed %d; want the source stale and nothing counted",
			res.Stale, res.Changed)
	}
	if c.prepares != 0 || c.locks != 0 || len(f.emb.embedded()) != 0 {
		t.Errorf("prepares %d, locks %d, embeds %d; want none",
			c.prepares, c.locks, len(f.emb.embedded()))
	}
}

// TestDocsStatusCountsChanged: the status counts a changed, a new and a gone
// file for a built store, and nothing for a store built another way.
func TestDocsStatusCountsChanged(t *testing.T) {
	f := newRefreshFixture(t)
	writeFile(t, f.root, "storage.md", "# Storage\n\nTwo databases.\n")
	writeFile(t, f.root, "oncall.md", "# On call\n\nPage once.\n")
	if err := os.Remove(filepath.Join(f.root, "logging.md")); err != nil {
		t.Fatal(err)
	}
	gitStage(t, f.root)

	if got := DocsStatus(f.dir, DocsModel{Name: "m1", Dim: f.emb.Dim()}, f.sources)[0]; got.Changed != 3 {
		t.Errorf("changed = %d, want 3", got.Changed)
	}
	if got := DocsStatus(f.dir, DocsModel{Name: "m2", Dim: f.emb.Dim()}, f.sources)[0]; got.Built || got.Changed != 0 {
		t.Errorf("status under another model = %+v, want not built and nothing counted", got)
	}
}

// TestSearchDocsRefreshLockHeldAnswersFromEmbeds: with another writer
// holding the lock, the search answers from the note it embedded, counts
// it since the store file still lacks it, and leaves the file as built; the
// next search with the lock free saves it.
func TestSearchDocsRefreshLockHeldAnswersFromEmbeds(t *testing.T) {
	f := newRefreshFixture(t)
	body := "# Storage\n\nRollback the database, rollback first.\n"
	writeFile(t, f.root, "storage.md", body)
	before := f.storeBytes(t)

	var c refreshCounts
	res := f.search(t, "rollback", "", c.refresh(nil, errors.New("another sync is running")))
	if got := paths(res); len(got) == 0 || got[0] != "storage.md" {
		t.Errorf("files = %v, want the embedded storage.md first", got)
	}
	if res.Changed != 1 {
		t.Errorf("changed = %d, want 1: the store file lacks the note", res.Changed)
	}
	if string(f.storeBytes(t)) != string(before) {
		t.Error("store file changed while another writer held the lock")
	}

	res = f.search(t, "rollback", "", c.refresh(nil, nil))
	if res.Changed != 0 || f.storedHash(t, "storage.md") != hashContent([]byte(body)) {
		t.Errorf("changed %d, stored hash %q; want the note saved once the lock is free",
			res.Changed, f.storedHash(t, "storage.md"))
	}
}

// TestSearchDocsRefreshKeepsRemovalOutsidePath: a search narrowed to a path
// drops a removed note under it, and keeps one removed outside it in the
// store for the next build.
func TestSearchDocsRefreshKeepsRemovalOutsidePath(t *testing.T) {
	f := newRefreshFixture(t)
	for _, rel := range []string{"logging.md", "guide/rollout.md"} {
		if err := os.Remove(filepath.Join(f.root, rel)); err != nil {
			t.Fatal(err)
		}
	}
	gitStage(t, f.root)

	var c refreshCounts
	res := f.search(t, "rollback", "guide", c.refresh(nil, nil))
	if res.Changed != 0 {
		t.Errorf("changed = %d, want 0 inside guide", res.Changed)
	}
	if f.storedHash(t, "guide/rollout.md") != "" {
		t.Error("guide/rollout.md still stored, want it dropped: it is under the path")
	}
	if f.storedHash(t, "logging.md") == "" {
		t.Error("logging.md dropped, want it kept: it is outside the path")
	}
	if got := DocsStatus(f.dir, DocsModel{Name: "m1", Dim: f.emb.Dim()}, f.sources)[0].Changed; got != 1 {
		t.Errorf("status changed = %d, want 1 (logging.md)", got)
	}
}

// TestSearchDocsRefreshRecordsRefusal: a note whose new text the model
// refuses loses its old vectors, and the store records the refused content,
// so a later search counts it without sending it again. A build sends it
// again, and new text clears the record.
func TestSearchDocsRefreshRecordsRefusal(t *testing.T) {
	f := newRefreshFixture(t)
	f.emb.zeroOn = "ZEROME"
	bad := "# Storage\n\nZEROME rollback.\n"
	writeFile(t, f.root, "storage.md", bad)

	var c refreshCounts
	res := f.search(t, "rollback", "", c.refresh(nil, nil))
	if res.Changed != 1 || slices.Contains(paths(res), "storage.md") {
		t.Errorf("changed %d, files %v; want storage.md counted and out of the answer",
			res.Changed, paths(res))
	}
	store, err := LoadStore(f.storePath())
	if err != nil {
		t.Fatal(err)
	}
	if store.Files()["storage.md"] != "" || store.refusedFiles()["storage.md"] != hashContent([]byte(bad)) {
		t.Errorf("stored %q, refused %v; want the old entry gone and the refusal recorded",
			store.Files()["storage.md"], store.refusedFiles())
	}
	sent := len(f.emb.embedded())

	c = refreshCounts{}
	res = f.search(t, "rollback", "", c.refresh(nil, nil))
	if res.Changed != 1 || len(f.emb.embedded()) != sent || c.locks != 0 || c.prepares != 0 {
		t.Errorf("second search: changed %d, texts sent %d -> %d, locks %d, prepares %d; "+
			"want it counted and nothing sent", res.Changed, sent, len(f.emb.embedded()), c.locks, c.prepares)
	}
	if got := DocsStatus(f.dir, DocsModel{Name: "m1", Dim: f.emb.Dim()}, f.sources)[0].Changed; got != 1 {
		t.Errorf("status changed = %d, want 1: a build would send it again", got)
	}

	buildDocs(t, f.dir, "m1", f.emb, f.sources, []finder.Repo{{Name: "acme/handbook", Path: f.root}}, nil)
	if len(f.emb.embedded()) == sent {
		t.Error("the build sent nothing, want it to try the refused note again")
	}

	good := "# Storage\n\nRollback.\n"
	writeFile(t, f.root, "storage.md", good)
	res = f.search(t, "rollback", "", c.refresh(nil, nil))
	store, err = LoadStore(f.storePath())
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed != 0 || store.Files()["storage.md"] != hashContent([]byte(good)) ||
		len(store.refusedFiles()) != 0 {
		t.Errorf("after new text: changed %d, stored %q, refused %v; want it embedded and the record gone",
			res.Changed, store.Files()["storage.md"], store.refusedFiles())
	}
}

// TestSearchDocsRefreshStoreChangedBeforeMerge: another writer saves the
// store between the search's plan and its merge, in place and with the
// file's modification time set back, so nothing but its content tells. A
// file whose entry the writer changed is left as the writer saved it and
// counted; the rest is merged. A file the writer stored with the very
// content the search embedded is not counted. A store the writer rebuilt
// another way is left as saved, and the search answers from its own merge
// in memory.
func TestSearchDocsRefreshStoreChangedBeforeMerge(t *testing.T) {
	edit := func(t *testing.T, f refreshFixture) (storage, logging string) {
		t.Helper()
		storage = "# Storage\n\nRollback the database.\n"
		logging = "# Logging\n\nLog the rollback.\n"
		writeFile(t, f.root, "storage.md", storage)
		writeFile(t, f.root, "logging.md", logging)
		return storage, logging
	}
	// save writes the changed store over the store file in place and sets
	// its times back, and reports whether the file kept its identity, size
	// and modification time.
	save := func(t *testing.T, f refreshFixture, change func(*Store) *Store) (sameShape bool) {
		t.Helper()
		store, err := LoadStore(f.storePath())
		if err != nil {
			t.Fatal(err)
		}
		scratch := filepath.Join(t.TempDir(), "store.gob")
		if err := change(store).Save(scratch); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(scratch)
		if err != nil {
			t.Fatal(err)
		}
		was, err := os.Stat(f.storePath())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.storePath(), data, was.Mode()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f.storePath(), was.ModTime(), was.ModTime()); err != nil {
			t.Fatal(err)
		}
		is, err := os.Stat(f.storePath())
		if err != nil {
			t.Fatal(err)
		}
		return os.SameFile(was, is) && was.Size() == is.Size() && was.ModTime().Equal(is.ModTime())
	}
	// rehash sets rel's content hash in s, keeping its chunks, so the
	// encoded store keeps its size.
	rehash := func(s *Store, rel, hash string) *Store {
		e := s.files[rel]
		e.ContentHash = hash
		s.files[rel] = e
		return s
	}

	t.Run("entry changed", func(t *testing.T) {
		f := newRefreshFixture(t)
		_, logging := edit(t, f)
		other := hashContent([]byte("another writer's text"))
		var c refreshCounts
		c.onLock = func() {
			if !save(t, f, func(s *Store) *Store { return rehash(s, "storage.md", other) }) {
				t.Error("the other writer's save changed the file's identity, size or time; want none changed")
			}
		}
		res := f.search(t, "rollback", "", c.refresh(nil, nil))
		if res.Changed != 1 {
			t.Errorf("changed = %d, want 1 (storage.md, changed underneath)", res.Changed)
		}
		if got := f.storedHash(t, "storage.md"); got != other {
			t.Errorf("storage.md stored %q, want the other writer's entry kept", got)
		}
		if got := f.storedHash(t, "logging.md"); got != hashContent([]byte(logging)) {
			t.Errorf("logging.md stored %q, want the search's merge", got)
		}
	})

	t.Run("same content stored", func(t *testing.T) {
		f := newRefreshFixture(t)
		storage, logging := edit(t, f)
		var c refreshCounts
		c.onLock = func() {
			save(t, f, func(s *Store) *Store { return rehash(s, "storage.md", hashContent([]byte(storage))) })
		}
		res := f.search(t, "rollback", "", c.refresh(nil, nil))
		if res.Changed != 0 {
			t.Errorf("changed = %d, want 0: the other writer stored the same storage.md", res.Changed)
		}
		if got := f.storedHash(t, "storage.md"); got != hashContent([]byte(storage)) {
			t.Errorf("storage.md stored %q, want the edited text's hash", got)
		}
		if got := f.storedHash(t, "logging.md"); got != hashContent([]byte(logging)) {
			t.Errorf("logging.md stored %q, want the search's merge", got)
		}
	})

	t.Run("rebuilt another way", func(t *testing.T) {
		f := newRefreshFixture(t)
		edit(t, f)
		var c refreshCounts
		c.onLock = func() {
			save(t, f, func(s *Store) *Store {
				other := newModelStore("m2", s.Dim(), "")
				other.setRepo(s.RepoName(), s.RepoPath())
				return other
			})
		}
		before := len(f.emb.embedded())
		res := f.search(t, "rollback", "", c.refresh(nil, nil))
		if got := paths(res); !slices.Contains(got, "storage.md") || !slices.Contains(got, "logging.md") {
			t.Errorf("files = %v, want the answer from the search's own embeds", got)
		}
		if res.Changed != 2 || len(f.emb.embedded()) == before {
			t.Errorf("changed %d, embeds %d; want both embedded and counted", res.Changed, len(f.emb.embedded()))
		}
		store, err := LoadStore(f.storePath())
		if err != nil {
			t.Fatal(err)
		}
		if store.Model() != "m2" || len(store.Files()) != 0 {
			t.Errorf("store model %q with %d files, want the other writer's m2 store untouched",
				store.Model(), len(store.Files()))
		}
	})
}
