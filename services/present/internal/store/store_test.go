package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *FS {
	t.Helper()
	s, err := NewFS(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// setSources changes a page's sources through Edit, the one write path for
// them. storetest.SetSources is the same helper for tests outside this
// package; these tests cannot import storetest without an import cycle.
func setSources(t *testing.T, st Store, id string, change func(*Sources)) error {
	t.Helper()
	_, err := st.Edit(t.Context(), id, func(cur Snapshot) (Snapshot, error) {
		change(&cur.Sources)
		return cur, nil
	})
	return err
}

func TestCreatePersistsAndReturnsID(t *testing.T) {
	s := newTestStore(t)
	p, err := s.Create(t.Context(), Draft{Title: "My Brief", Content: "<p>body</p>"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if p.ID == "" {
		t.Fatal("Create returned empty id")
	}
	if p.Version != 1 {
		t.Fatalf("Version = %d, want 1", p.Version)
	}
	// meta.json and content.html must exist on disk.
	dir := s.pageDir(p.ID)
	for _, f := range []string{metaFile, contentFile} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("expected %s on disk: %v", f, err)
		}
	}
	// No graph -> no graph.js file.
	if _, err := os.Stat(filepath.Join(dir, graphFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("graph.js should not exist when no graph provided")
	}
}

func TestDeleteRemovesPage(t *testing.T) {
	s := newTestStore(t)
	p, err := s.Create(t.Context(), Draft{Title: "Doomed", Content: "<p>body</p>"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := s.Delete(t.Context(), p.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(s.pageDir(p.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("page dir still exists after delete: %v", err)
	}
	if _, err := s.Get(t.Context(), p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete = %v, want ErrNotFound", err)
	}
}

func TestDeleteNotFound(t *testing.T) {
	s := newTestStore(t)
	if err := s.Delete(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete = %v, want ErrNotFound", err)
	}
}

func TestGetRoundTrips(t *testing.T) {
	s := newTestStore(t)
	created, err := s.Create(
		t.Context(),
		Draft{Title: "Title", Content: "<p>hello</p>", Graph: "cy.init();"},
	)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.Get(t.Context(), created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != "Title" || got.Content != "<p>hello</p>" || got.Graph != "cy.init();" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	if !got.HasGraph {
		t.Fatal("HasGraph = false, want true")
	}
}

// TestGetMetaLeavesBodiesOut pins GetMeta's contract on the filesystem:
// the page's metadata and flags, and none of its bodies.
func TestGetMetaLeavesBodiesOut(t *testing.T) {
	s := newTestStore(t)
	created, err := s.Create(t.Context(), Draft{
		Title: "Title", Content: "<p>hello</p>", Graph: "cy.init();",
		References: []Reference{{Title: "r", URL: "https://r"}},
		Doc:        []byte(`{"sections":[]}`),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := s.GetMeta(t.Context(), created.ID)
	if err != nil {
		t.Fatalf("GetMeta: %v", err)
	}
	if got.Content != "" || got.Graph != "" || got.References != nil {
		t.Fatalf("GetMeta carries bodies: %+v", got)
	}
	if got.Title != "Title" || got.Version != 1 || !got.HasGraph || !got.HasRefs || !got.HasDoc {
		t.Fatalf("GetMeta lost metadata: %+v", got)
	}
	if _, err := s.GetMeta(t.Context(), "deadbeef00"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetMeta unknown id: err = %v, want ErrNotFound", err)
	}
}

func TestGetNotFound(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Get(t.Context(), "deadbeef00"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get unknown id: err = %v, want ErrNotFound", err)
	}
}

func TestUpdatePatchesAndBumpsVersion(t *testing.T) {
	s := newTestStore(t)
	created, _ := s.Create(t.Context(), Draft{Title: "Original", Content: "<p>v1</p>"})

	newContent := "<p>v2</p>"
	got, err := s.Update(t.Context(), created.ID, Patch{Content: &newContent})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.Content != newContent {
		t.Fatalf("Content = %q, want %q", got.Content, newContent)
	}
	if got.Title != "Original" {
		t.Fatalf("Title = %q, want unchanged Original", got.Title)
	}
	if got.Version != 2 {
		t.Fatalf("Version = %d, want 2", got.Version)
	}
	if !got.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("CreatedAt changed: %v -> %v", created.CreatedAt, got.CreatedAt)
	}
	// Persisted, not just returned.
	reloaded, _ := s.Get(t.Context(), created.ID)
	if reloaded.Version != 2 || reloaded.Content != newContent {
		t.Fatalf("update not persisted: %+v", reloaded)
	}
}

func TestUpdateClearsGraphWithEmptyString(t *testing.T) {
	s := newTestStore(t)
	created, _ := s.Create(t.Context(), Draft{Title: "T", Content: "<p>x</p>", Graph: "cy.init();"})
	empty := ""
	got, err := s.Update(t.Context(), created.ID, Patch{Graph: &empty})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.HasGraph || got.Graph != "" {
		t.Fatalf("graph not cleared: HasGraph=%v Graph=%q", got.HasGraph, got.Graph)
	}
}

func TestUpdateNotFound(t *testing.T) {
	s := newTestStore(t)
	title := "x"
	if _, err := s.Update(t.Context(), "nope000000", Patch{Title: &title}); !errors.Is(
		err,
		ErrNotFound,
	) {
		t.Fatalf("Update unknown id: err = %v, want ErrNotFound", err)
	}
}

func TestListSortedByUpdatedDesc(t *testing.T) {
	s := newTestStore(t)
	// Inject a controllable clock for deterministic ordering.
	base := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	tick := 0
	s.now = func() time.Time { tick++; return base.Add(time.Duration(tick) * time.Minute) }

	a, _ := s.Create(t.Context(), Draft{Title: "A", Content: "<p>a</p>"}) // t+1
	b, _ := s.Create(t.Context(), Draft{Title: "B", Content: "<p>b</p>"}) // t+2
	c, _ := s.Create(t.Context(), Draft{Title: "C", Content: "<p>c</p>"}) // t+3

	pages, err := s.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(pages) != 3 {
		t.Fatalf("List returned %d pages, want 3", len(pages))
	}
	wantOrder := []string{c.ID, b.ID, a.ID}
	for i, want := range wantOrder {
		if pages[i].ID != want {
			t.Fatalf("List[%d].ID = %q, want %q (order: %v)", i, pages[i].ID, want, wantOrder)
		}
	}
}

func TestCreateWithReferences(t *testing.T) {
	s := newTestStore(t)
	refs := []Reference{
		{Title: "dotfiles repo", URL: "https://github.com/mad01/dotfiles"},
		{Title: "Go docs", URL: "https://pkg.go.dev"},
	}
	p, err := s.Create(
		t.Context(),
		Draft{Title: "With Refs", Content: "<p>body</p>", References: refs},
	)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !p.HasRefs || len(p.References) != 2 {
		t.Fatalf("HasRefs=%v Refs=%d, want true/2", p.HasRefs, len(p.References))
	}
	dir := s.pageDir(p.ID)
	if _, err := os.Stat(filepath.Join(dir, refsFile)); err != nil {
		t.Fatalf("refs.json should exist: %v", err)
	}
	got, _ := s.Get(t.Context(), p.ID)
	if len(got.References) != 2 || got.References[0].Title != "dotfiles repo" {
		t.Fatalf("round-trip refs mismatch: %+v", got.References)
	}
}

func TestUpdatePatchesReferences(t *testing.T) {
	s := newTestStore(t)
	p, _ := s.Create(t.Context(), Draft{Title: "T", Content: "<p>x</p>"})
	if p.HasRefs {
		t.Fatal("HasRefs should be false initially")
	}
	refs := []Reference{{Title: "PR #1", URL: "https://github.com/mad01/dotfiles/pull/1"}}
	got, err := s.Update(t.Context(), p.ID, Patch{References: &refs})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !got.HasRefs || len(got.References) != 1 {
		t.Fatalf("refs not patched: HasRefs=%v len=%d", got.HasRefs, len(got.References))
	}
	empty := []Reference{}
	got2, _ := s.Update(t.Context(), p.ID, Patch{References: &empty})
	if got2.HasRefs || len(got2.References) != 0 {
		t.Fatalf("refs not cleared: HasRefs=%v len=%d", got2.HasRefs, len(got2.References))
	}
}

func TestListEmpty(t *testing.T) {
	s := newTestStore(t)
	pages, err := s.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(pages) != 0 {
		t.Fatalf("List on empty store = %d, want 0", len(pages))
	}
}

// A page whose meta.json does not decode fails the listing with the page
// named, as List does, instead of dropping out of it unseen.
func TestListMetaReportsUndecodableMeta(t *testing.T) {
	s := newTestStore(t)
	p, err := s.Create(t.Context(), Draft{Title: "Broken", Content: "<p>x</p>"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	metaPath := filepath.Join(s.pageDir(p.ID), metaFile)
	if err := os.WriteFile(metaPath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	pages, err := s.ListMeta(t.Context())
	if err == nil || !strings.Contains(err.Error(), p.ID) {
		t.Fatalf("ListMeta() = %d pages, err %v; want an error naming page %s",
			len(pages), err, p.ID)
	}
}

// The renditions are written through a temp file and a rename, so a reader
// in another process never sees a partial file, and no temp file outlives
// the write.
func TestWriteLeavesWholeFilesAndNoTemp(t *testing.T) {
	s, err := NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Create(
		context.Background(),
		Draft{Title: "T", Content: "<p>c</p>", Deck: "<h1>d</h1>"},
	)
	if err != nil {
		t.Fatal(err)
	}
	c2 := "<p>c2</p>"
	if _, err := s.Update(context.Background(), p.ID, Patch{Content: &c2}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(s.pageDir(p.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
	got, _ := s.Get(context.Background(), p.ID)
	if got.Content != "<p>c2</p>" || got.Deck != "<h1>d</h1>" {
		t.Errorf("page after update = %q / %q", got.Content, got.Deck)
	}
}
