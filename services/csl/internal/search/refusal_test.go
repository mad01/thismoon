package search

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/worktree/worktreetest"
)

// oldState is state.json as a csl from before refusals reads and writes it.
type oldState struct {
	Repos map[string]RepoState `json:"repos"`
}

// TestLoadState_OldShapeStillLoads: a state.json with no refusals key, as
// an older csl writes it, loads with its entries and no refusal. A file
// with refusals still decodes in the older shape, and what that csl saves
// back keeps every entry and drops the refusals, which a newer csl then
// meets afresh.
func TestLoadState_OldShapeStillLoads(t *testing.T) {
	indexDir := t.TempDir()
	path := filepath.Join(indexDir, stateFileName)
	old := `{"repos": {"/r/a": {"fingerprint": "fp-a", "head": "h", "branch": "main", "dirty": false, ` +
		`"indexed_at": "2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	state, err := LoadState(indexDir)
	if err != nil {
		t.Fatalf("LoadState(old shape) = %v", err)
	}
	if rs, ok := state.GetRepo("/r/a"); !ok || rs.Fingerprint != "fp-a" {
		t.Errorf("entry = %+v, %v; want fp-a", rs, ok)
	}
	if r, ok := state.Refusal("/r/b"); ok {
		t.Errorf("Refusal in an old-shape state = %+v, want none", r)
	}

	state.Refuse("/r/b", Refusal{Reason: "fatal: x", Signal: "s"})
	if err := state.Save(indexDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var asOld oldState
	if err := json.Unmarshal(data, &asOld); err != nil {
		t.Fatalf("a state with refusals does not decode in the old shape: %v", err)
	}
	rewritten, err := json.Marshal(asOld)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, rewritten, 0o644); err != nil {
		t.Fatal(err)
	}
	state, err = LoadState(indexDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.GetRepo("/r/a"); !ok {
		t.Error("the old shape's save lost an entry")
	}
	if r, ok := state.Refusal("/r/b"); ok {
		t.Errorf("refusal %+v outlived the old shape's save, want it dropped", r)
	}
}

// TestRefusalOf: a git that ran and failed gives a refusal in its own words,
// its first stderr line, with the signal read before it ran. A repo with no
// commit, or an error from git not running or timed out, gives none.
func TestRefusalOf(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh")
	worktreetest.Write(t, dir, "README.md", "# fresh\n")
	worktreetest.Git(t, dir, "init", "-q", "-b", "main")
	_, gitErr := Fingerprint(dir)
	if gitErr == nil {
		t.Fatal("git fingerprints a repo with no commits; the test needs it to fail")
	}
	head := finder.Head{Commit: true, Signal: "before"}

	r, ok := RefusalOf(head, gitErr)
	if !ok || !strings.HasPrefix(r.Reason, "fatal: ambiguous argument 'HEAD'") ||
		strings.Contains(r.Reason, "\n") || r.Signal != "before" || r.At.IsZero() {
		t.Errorf("RefusalOf(git error) = %+v, %v; want git's first line, the signal and a time", r, ok)
	}
	if _, ok := RefusalOf(finder.Head{Signal: "before"}, gitErr); ok {
		t.Error("RefusalOf with no commit = true, want false")
	}
	if _, ok := RefusalOf(head, errors.New("exec: \"git\": executable file not found in $PATH")); ok {
		t.Error("RefusalOf with git not run = true, want false")
	}
	killed := exec.Command("sh", "-c", "kill -TERM $$").Run()
	if _, ok := RefusalOf(head, killed); ok {
		t.Errorf("RefusalOf with a process killed by a signal (%v) = true, want false", killed)
	}
	// git exited with its own error just as its timeout ran out.
	if _, ok := RefusalOf(head, fmt.Errorf("%w after 1m0s: %w", ErrGitTimeout, gitErr)); ok {
		t.Error("RefusalOf with git timed out = true, want false")
	}
	if got := clip(strings.Repeat("é", 200), 301); len(got) > 304 || !strings.HasSuffix(got, "é...") {
		t.Errorf("clip cut a rune or kept too much: %q", got)
	}
}

// TestRefuse_NewsChangeAndSetRepo: a first refusal is news; the same one
// again changes nothing; a new signal changes the record without news; a
// new reason is news. Recording the repo drops its refusal.
func TestRefuse_NewsChangeAndSetRepo(t *testing.T) {
	state := EmptyState()
	steps := []struct {
		name          string
		r             Refusal
		changed, news bool
	}{
		{"first", Refusal{Reason: "fatal: a", Signal: "s1"}, true, true},
		{"same again", Refusal{Reason: "fatal: a", Signal: "s1"}, false, false},
		{"HEAD moved", Refusal{Reason: "fatal: a", Signal: "s2"}, true, false},
		{"new reason", Refusal{Reason: "fatal: b", Signal: "s2"}, true, true},
	}
	for _, s := range steps {
		if changed, news := state.Refuse("/r/x", s.r); changed != s.changed || news != s.news {
			t.Errorf("%s: Refuse = changed %v, news %v; want %v, %v", s.name, changed, news, s.changed, s.news)
		}
	}
	state.SetRepo("/r/x", RepoState{Fingerprint: "fp"})
	if r, ok := state.Refusal("/r/x"); ok {
		t.Errorf("refusal %+v kept after SetRepo, want it dropped", r)
	}
}

// TestPruneOrphans_DropsTheRefusalOfAGoneRepo: a full sync's prune drops
// the refusal of a repo discovery no longer returns and keeps the others.
func TestPruneOrphans_DropsTheRefusalOfAGoneRepo(t *testing.T) {
	indexDir := t.TempDir()
	state := EmptyState()
	state.SetRepo("/r/kept", RepoState{Fingerprint: "fp"})
	state.Refuse("/r/refused", Refusal{Reason: "fatal: a"})
	state.Refuse("/r/gone", Refusal{Reason: "fatal: b"})
	if err := state.Save(indexDir); err != nil {
		t.Fatal(err)
	}
	keep := []finder.Repo{{Path: "/r/kept"}, {Path: "/r/refused"}}
	if _, err := PruneOrphans(indexDir, keep); err != nil {
		t.Fatal(err)
	}
	state, err := LoadState(indexDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Refusal("/r/gone"); ok {
		t.Error("prune kept the refusal of a repo discovery no longer returns")
	}
	if _, ok := state.Refusal("/r/refused"); !ok {
		t.Error("prune dropped the refusal of a kept repo")
	}
	if _, ok := state.GetRepo("/r/kept"); !ok {
		t.Error("prune dropped a kept entry")
	}
}
