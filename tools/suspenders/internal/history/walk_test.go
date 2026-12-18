package history

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	base := []string{
		"-C", dir,
		"-c", "user.name=Test",
		"-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false",
		// No background maintenance: a detached auto-gc can still be
		// writing .git/objects/pack when t.TempDir cleanup runs, which
		// fails the test with "directory not empty".
		"-c", "gc.auto=0",
		"-c", "gc.autoDetach=false",
		"-c", "maintenance.auto=false",
	}
	cmd := exec.Command("git", append(base, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitTry runs git ignoring a non-zero exit, for commands expected to fail
// (a conflicting merge) whose failure the test then resolves.
func gitTry(dir string, args ...string) {
	base := []string{
		"-C", dir,
		"-c", "user.name=Test",
		"-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false",
		"-c", "gc.auto=0",
		"-c", "gc.autoDetach=false",
		"-c", "maintenance.auto=false",
	}
	_ = exec.Command("git", append(base, args...)...).Run()
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// setupWalkRepo builds: c1 adds clean app.go, c2 adds a secret line to
// config.txt, c3 removes it again, c4 renames app.go.
func setupWalkRepo(t *testing.T) (dir string, hashes map[string]string) {
	t.Helper()
	dir = t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")

	writeFile(t, dir, "app.go", "package main\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c1: initial")

	writeFile(t, dir, "config.txt", "url=example.com\ntoken=SECRETTOKEN123\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c2: add config")

	writeFile(t, dir, "config.txt", "url=example.com\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c3: remove token")

	git(t, dir, "mv", "app.go", "renamed.go")
	git(t, dir, "commit", "-q", "-m", "c4: rename")

	hashes = make(map[string]string)
	for line := range strings.SplitSeq(git(t, dir, "log", "--format=%H %s"), "\n") {
		hash, subject, _ := strings.Cut(line, " ")
		hashes[strings.SplitN(subject, ":", 2)[0]] = hash
	}
	return dir, hashes
}

func TestWalkAttributesAddedLinesToIntroducingCommit(t *testing.T) {
	dir, hashes := setupWalkRepo(t)

	type added struct {
		commit, path, line string
		lineNum            int
	}
	var secretHits []added
	var messages []string
	newFiles := make(map[string][]string) // commit hash -> new paths

	v := Visitor{
		OnMessage: func(c Commit, message string) error {
			messages = append(messages, c.Subject)
			return nil
		},
		OnAddedLine: func(c Commit, path string, lineNum int, line string) error {
			if strings.Contains(line, "SECRETTOKEN123") {
				secretHits = append(secretHits, added{c.Hash, path, line, lineNum})
			}
			return nil
		},
		OnNewFile: func(c Commit, path string) error {
			newFiles[c.Hash] = append(newFiles[c.Hash], path)
			return nil
		},
	}
	if err := Walk(dir, "main", v); err != nil {
		t.Fatalf("Walk: %v", err)
	}

	if len(secretHits) != 1 {
		t.Fatalf("secret attributed %d time(s), want exactly 1: %+v", len(secretHits), secretHits)
	}
	hit := secretHits[0]
	if hit.commit != hashes["c2"] {
		t.Errorf("secret attributed to %s, want c2 (%s)", hit.commit, hashes["c2"])
	}
	if hit.path != "config.txt" || hit.lineNum != 2 {
		t.Errorf("secret located at %s:%d, want config.txt:2", hit.path, hit.lineNum)
	}

	if len(messages) != 4 {
		t.Errorf("visited %d messages, want 4: %v", len(messages), messages)
	}
	if messages[0] != "c1: initial" {
		t.Errorf("walk must be oldest-first, got first message %q", messages[0])
	}

	if got := newFiles[hashes["c1"]]; len(got) != 1 || got[0] != "app.go" {
		t.Errorf("c1 new files = %v, want [app.go]", got)
	}
	if got := newFiles[hashes["c4"]]; len(got) != 1 || got[0] != "renamed.go" {
		t.Errorf("c4 new files = %v, want [renamed.go] (rename target)", got)
	}
}

// TestWalkSeesMergeConflictResolution pins finding 1: a secret introduced
// only while resolving a merge conflict exists in neither parent, so it is
// visible only in the merge commit's first-parent diff.
func TestWalkSeesMergeConflictResolution(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "app.go", "package main\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c1")

	git(t, dir, "checkout", "-q", "-b", "feature")
	writeFile(t, dir, "shared.txt", "feature-side\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "feat")

	git(t, dir, "checkout", "-q", "main")
	writeFile(t, dir, "shared.txt", "main-side\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "main-change")

	gitTry(dir, "merge", "feature") // add/add conflict on shared.txt
	writeFile(t, dir, "shared.txt", "resolved\nMERGESECRETaZ9kQ2mX7pL4vB8nT1cW\n")
	git(t, dir, "add", "shared.txt")
	git(t, dir, "commit", "-q", "-m", "merge feature")

	var found bool
	v := Visitor{
		OnAddedLine: func(_ Commit, _ string, _ int, line string) error {
			if strings.Contains(line, "MERGESECRETaZ9kQ2mX7pL4vB8nT1cW") {
				found = true
			}
			return nil
		},
	}
	if err := Walk(dir, "main", v); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if !found {
		t.Fatal("secret introduced during conflict resolution was invisible to the walker")
	}
}

// TestWalkSeesTypechangeContent pins finding 2: a symlink converted to a
// regular file whose content holds a secret is a typechange (T); without T in
// the diff filter it produces no diff output.
func TestWalkSeesTypechangeContent(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "app.go", "package main\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c1")

	if err := os.Symlink("app.go", filepath.Join(dir, "linkfile")); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c2 symlink")

	if err := os.Remove(filepath.Join(dir, "linkfile")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "linkfile", "TYPECHANGESECRETpQ7wE2rT9yU4iO6aX3z\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c3 typechange")

	var found bool
	v := Visitor{
		OnAddedLine: func(_ Commit, _ string, _ int, line string) error {
			if strings.Contains(line, "TYPECHANGESECRETpQ7wE2rT9yU4iO6aX3z") {
				found = true
			}
			return nil
		},
	}
	if err := Walk(dir, "main", v); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if !found {
		t.Fatal("typechange (symlink->file) content was invisible to the walker")
	}
}

// TestWalkEmitsNewFileForBinaryAndEmptyFiles pins finding 3: binary and empty
// new files have no "+++" line, so OnNewFile must still fire for them (this is
// exactly what file-name rules like *.p12 need).
func TestWalkEmitsNewFileForBinaryAndEmptyFiles(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "app.go", "package main\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c1")

	if err := os.WriteFile(filepath.Join(dir, "key.p12"), []byte{0, 1, 2, 0, 3, 4}, 0o644); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "empty.pem", "")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c2 binary and empty")

	newFiles := make(map[string]bool)
	v := Visitor{
		OnNewFile: func(_ Commit, path string) error {
			newFiles[path] = true
			return nil
		},
	}
	if err := Walk(dir, "main", v); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	for _, want := range []string{"app.go", "key.p12", "empty.pem"} {
		if !newFiles[want] {
			t.Errorf("OnNewFile did not fire for %q; fired for %v", want, newFiles)
		}
	}
}

// TestWalkScansAnnotatedTagMessages pins finding 9: git log never visits tag
// objects, so annotated tag messages must be walked separately. Lightweight
// tags carry no message and are skipped.
func TestWalkScansAnnotatedTagMessages(t *testing.T) {
	dir, _ := setupWalkRepo(t)
	git(t, dir, "tag", "-a", "v1.0", "-m", "release TAGSECRETaZ9kQ2mX7pL4vB8nT1")
	git(t, dir, "tag", "lightweight")

	var tagHits int
	var sawIsTag bool
	v := Visitor{
		OnMessage: func(c Commit, message string) error {
			if strings.Contains(message, "TAGSECRETaZ9kQ2mX7pL4vB8nT1") {
				tagHits++
				sawIsTag = c.IsTag
			}
			return nil
		},
	}
	if err := Walk(dir, "main", v); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if tagHits != 1 {
		t.Fatalf("annotated tag secret seen %d time(s), want 1", tagHits)
	}
	if !sawIsTag {
		t.Error("tag message not flagged with Commit.IsTag")
	}
}

func TestCleanRefusesNonEmptyStash(t *testing.T) {
	dir, _ := setupWalkRepo(t)
	writeFile(t, dir, "config.txt", "url=example.com\nstashed=STASHSECRET123\n")
	git(t, dir, "stash", "push", "-q")

	_, err := Clean(dir, &Rewriter{Replacements: []string{"x"}})
	if err == nil || !strings.Contains(err.Error(), "stash") {
		t.Fatalf("Clean with a non-empty stash: err = %v, want stash refusal", err)
	}
}

func TestCleanRefusesOtherWorktrees(t *testing.T) {
	dir, _ := setupWalkRepo(t)
	other := filepath.Join(t.TempDir(), "linked")
	git(t, dir, "worktree", "add", "-q", other, "-b", "wtbranch")

	_, err := Clean(dir, &Rewriter{Replacements: []string{"x"}})
	if err == nil || !strings.Contains(err.Error(), "worktree") {
		t.Fatalf("Clean with a linked worktree: err = %v, want worktree refusal", err)
	}
}

func TestResolveRef(t *testing.T) {
	dir, _ := setupWalkRepo(t)

	ref, err := ResolveRef(dir, "")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}
	if ref != "main" {
		t.Errorf("ResolveRef = %q, want main", ref)
	}

	if _, err := ResolveRef(dir, "does-not-exist"); err == nil {
		t.Error("ResolveRef must reject a missing branch")
	}
}

func TestCleanRewritesHistoryEndToEnd(t *testing.T) {
	dir, _ := setupWalkRepo(t)

	rw := &Rewriter{Replacements: []string{"SECRETTOKEN123"}}
	result, err := Clean(dir, rw)
	if err != nil {
		t.Fatalf("Clean: %v", err)
	}

	fullLog := git(t, dir, "log", "--all", "-p", "--format=%H %ae %B")
	if strings.Contains(fullLog, "SECRETTOKEN123") {
		t.Fatal("secret still reachable from refs after Clean")
	}
	if !strings.Contains(fullLog, RedactedPlaceholder) {
		t.Fatal("placeholder missing from rewritten history")
	}

	// The latest tree must be untouched apart from the replaced line, which
	// c3 already removed — so HEAD's tree content is identical.
	if got := git(t, dir, "show", "HEAD:config.txt"); got != "url=example.com" {
		t.Errorf("HEAD config.txt = %q, want unchanged content", got)
	}
	if got := git(t, dir, "show", "HEAD:renamed.go"); got != "package main" {
		t.Errorf("HEAD renamed.go = %q, want unchanged content", got)
	}

	if result.BackupPath == "" {
		t.Fatal("no backup bundle written")
	}
	git(t, dir, "bundle", "verify", result.BackupPath)

	if result.Stats.Replacements["SECRETTOKEN123"] == 0 {
		t.Errorf("stats missing replacement count: %+v", result.Stats)
	}
}

func TestCleanRefusesDirtyWorktree(t *testing.T) {
	dir, _ := setupWalkRepo(t)
	writeFile(t, dir, "dirty.txt", "uncommitted\n")
	git(t, dir, "add", "dirty.txt")

	_, err := Clean(dir, &Rewriter{Replacements: []string{"x"}})
	if err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatalf("Clean on dirty tree: err = %v, want dirty-tree refusal", err)
	}
}

func TestDryRunRewritesNothing(t *testing.T) {
	dir, _ := setupWalkRepo(t)
	before := git(t, dir, "rev-parse", "HEAD")

	result, err := DryRun(dir, &Rewriter{Replacements: []string{"SECRETTOKEN123"}})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if result.Stats.Replacements["SECRETTOKEN123"] == 0 {
		t.Errorf("dry run found no replacements: %+v", result.Stats)
	}
	if got := git(t, dir, "rev-parse", "HEAD"); got != before {
		t.Error("dry run must not move HEAD")
	}
	if result.BackupPath != "" {
		t.Error("dry run must not write a backup bundle")
	}
}

// TestWalkIgnoresDiffConfig: diff settings in the repo's config cannot
// change the lines the walker reports or the paths it reports them under.
func TestWalkIgnoresDiffConfig(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
		path  string
	}{
		{
			name:  "textconv filter",
			key:   "diff.hide.textconv",
			value: "sed s/WALKSECRET/hidden/",
			path:  "notes.txt",
		},
		{name: "no prefix", key: "diff.noprefix", value: "true", path: "b/notes.txt"},
		{name: "destination prefix", key: "diff.dstPrefix", value: "DST/", path: "notes.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			git(t, dir, "init", "-q", "-b", "main")
			git(t, dir, "config", tt.key, tt.value)
			writeFile(t, dir, ".gitattributes", "*.txt diff=hide\n")
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, tt.path)), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, dir, tt.path, "token=WALKSECRET\n")
			git(t, dir, "add", ".")
			git(t, dir, "commit", "-q", "-m", "c1")

			var paths []string
			v := Visitor{
				OnAddedLine: func(_ Commit, path string, _ int, line string) error {
					if strings.Contains(line, "WALKSECRET") {
						paths = append(paths, path)
					}
					return nil
				},
			}
			if err := Walk(dir, "main", v); err != nil {
				t.Fatalf("Walk: %v", err)
			}
			if len(paths) != 1 || paths[0] != tt.path {
				t.Errorf("secret line reported under %q, want once under %q", paths, tt.path)
			}
		})
	}
}

// TestWalkIgnoresSubmoduleDiffSetting: with diff.submodule=diff git log
// prints a submodule's own changes for a gitlink bump, under this repo's
// paths, though no commit here adds them.
func TestWalkIgnoresSubmoduleDiffSetting(t *testing.T) {
	sub := t.TempDir()
	git(t, sub, "init", "-q", "-b", "main")
	writeFile(t, sub, "f.txt", "one\n")
	git(t, sub, "add", ".")
	git(t, sub, "commit", "-q", "-m", "s1")

	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", sub, "sub")
	git(t, dir, "commit", "-q", "-m", "c1 add sub")

	subCheckout := filepath.Join(dir, "sub")
	writeFile(t, subCheckout, "f.txt", "one\nSUBMODULESECRET\n")
	git(t, subCheckout, "commit", "-q", "-am", "s2")
	git(t, dir, "add", "sub")
	git(t, dir, "commit", "-q", "-m", "c2 bump sub")
	git(t, dir, "config", "diff.submodule", "diff")

	v := Visitor{
		OnAddedLine: func(_ Commit, path string, _ int, line string) error {
			if strings.Contains(line, "SUBMODULESECRET") {
				t.Errorf("walker reported submodule content under %q", path)
			}
			return nil
		},
	}
	if err := Walk(dir, "main", v); err != nil {
		t.Fatalf("Walk: %v", err)
	}
}

// TestWalkFetchesNoMissingBlob: in a blobless clone the blobs no checkout
// needed are missing, and plain git fetches one on demand from the remote
// the clone's own .git/config names, through the transport command that
// config names. Each git call of the walk that reads a blob fails on the
// missing one instead, and runs no such command.
func TestWalkFetchesNoMissingBlob(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	clone, missing, present, fetched := bloblessClone(t)

	reads := []struct {
		name string
		read func() error
	}{
		{"git log -p", func() error {
			return Walk(clone, "main", Visitor{
				OnAddedLine: func(Commit, string, int, string) error { return nil },
			})
		}},
		{"git cat-file --batch", func() error {
			r := &blobReader{repoPath: clone}
			defer r.kill()
			_, err := r.read(missing, false)
			return err
		}},
		{"git diff --text", func() error {
			return blobDiffLines(clone, missing, present, func(int, string) error { return nil })
		}},
	}
	for _, rd := range reads {
		t.Run(rd.name, func(t *testing.T) {
			err := rd.read()
			if fetched() {
				t.Error("git ran the clone's ssh command to fetch a missing blob")
			}
			if err == nil {
				t.Error("read = nil, want the missing blob to fail it")
			}
		})
	}
}

// bloblessClone returns a blobless clone whose main branch is c1, which
// adds notes.txt, and c2, which changes it. The checkout fetched the blob
// HEAD needs (present); c1's blob is missing. The clone's origin is an ssh
// remote whose command only leaves a marker, and fetched reports, and
// clears, whether that command ran. Plain git cat-file runs it, which shows
// the fixture is live.
func bloblessClone(t *testing.T) (clone, missing, present string, fetched func() bool) {
	t.Helper()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	git(t, tmp, "init", "-q", "-b", "main", src)
	git(t, src, "config", "uploadpack.allowFilter", "true")
	writeFile(t, src, "keep.txt", "kept\n")
	writeFile(t, src, "notes.txt", "first\n")
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "c1")
	writeFile(t, src, "notes.txt", "second\n")
	git(t, src, "commit", "-q", "-am", "c2")
	missing = git(t, src, "rev-parse", "HEAD~1:notes.txt")
	present = git(t, src, "rev-parse", "HEAD:notes.txt")

	clone = filepath.Join(tmp, "clone")
	git(t, tmp, "clone", "-q", "--filter=blob:none", "file://"+src, clone)
	marker := filepath.Join(tmp, "fetched")
	git(t, clone, "config", "remote.origin.url", "ssh://example.invalid/x.git")
	git(t, clone, "config", "core.sshCommand", "touch '"+marker+"'; false")
	fetched = func() bool {
		_, err := os.Stat(marker)
		_ = os.Remove(marker)
		return err == nil
	}

	_ = exec.Command("git", "-C", clone, "cat-file", "-p", missing).Run()
	if !fetched() {
		t.Fatal("plain git cat-file fetched nothing; the fixture is not live")
	}
	return clone, missing, present, fetched
}

// TestPathsMatching: PathsMatching lists the paths the walk reads that git
// matches with the pathspecs: a renamed file by its new path, and a file a
// merged branch added and removed again, though the merge leaves no matching
// file behind. A pathspec git rejects fails with git's reason.
func TestPathsMatching(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "notes.txt", "notes\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c1")
	git(t, dir, "checkout", "-q", "-b", "side")
	writeFile(t, dir, "side.go", "package side\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "s1 add")
	git(t, dir, "rm", "-q", "side.go")
	git(t, dir, "commit", "-q", "-m", "s2 remove")
	git(t, dir, "checkout", "-q", "main")
	if err := os.Mkdir(filepath.Join(dir, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "mv", "notes.txt", "lib/b.go")
	git(t, dir, "commit", "-q", "-m", "c2 rename")
	git(t, dir, "merge", "-q", "--no-ff", "-m", "merge side", "side")

	got, err := PathsMatching(dir, "main", []string{"*.go"})
	if err != nil {
		t.Fatalf("PathsMatching: %v", err)
	}
	if len(got) != 2 || !got["side.go"] || !got["lib/b.go"] {
		t.Errorf("paths = %v, want side.go and lib/b.go", got)
	}

	_, err = PathsMatching(dir, "main", []string{":(nosuchmagic)*.go"})
	if err == nil || !strings.Contains(err.Error(), "Invalid pathspec magic") {
		t.Errorf("err = %v, want git's reason for the bad magic", err)
	}
}

// TestWalkReadsTheSameLinesWithoutAttributes: git log reads .gitattributes
// from the work tree, so a bare clone sees none and shows a file marked -diff
// or binary as text. The walk reads such a file by content either way, so it
// visits the same lines with the same numbers in the checkout and the bare
// clone, CRLF lines included.
func TestWalkReadsTheSameLinesWithoutAttributes(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "core.autocrlf", "false")
	writeFile(t, dir, ".gitattributes", "notes.txt -diff\nkeys.dat binary\n")
	writeFile(t, dir, "notes.txt", "hello\r\nthe zorbl plan\r\n")
	writeFile(t, dir, "keys.dat", "one\ntwo\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c1")
	writeFile(t, dir, "notes.txt", "hello\r\nnew zorbl line\r\nthe zorbl plan\r\nlast\r\n")
	writeFile(t, dir, "keys.dat", "one\ntoken=FAKETOKEN123\ntwo\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "c2")
	bare := filepath.Join(t.TempDir(), "bare.git")
	git(t, dir, "clone", "-q", "--bare", dir, bare)
	// git 2.42 and later can read a bare repo's attributes from a tree; the
	// empty tree keeps this clone without any.
	git(t, bare, "config", "attr.tree", "4b825dc642cb6eb9a060e54bf8d69288fbee4904")

	want := []string{
		`c1 .gitattributes:1 "notes.txt -diff"`, `c1 .gitattributes:2 "keys.dat binary"`,
		`c1 keys.dat:1 "one"`, `c1 keys.dat:2 "two"`,
		`c1 new .gitattributes`, `c1 new keys.dat`, `c1 new notes.txt`,
		`c1 notes.txt:1 "hello"`, `c1 notes.txt:2 "the zorbl plan"`,
		`c2 keys.dat:2 "token=FAKETOKEN123"`,
		`c2 notes.txt:2 "new zorbl line"`, `c2 notes.txt:4 "last"`,
	}
	for _, tc := range []struct {
		name, repo string
		binary     bool
	}{{"checkout", dir, true}, {"bare clone", bare, false}} {
		t.Run(tc.name, func(t *testing.T) {
			patch := git(t, tc.repo, "log", "-p", "--format=", "main")
			if strings.Contains(patch, "Binary files") != tc.binary {
				t.Fatalf("git shows the marked files as binary: %v, want %v",
					!tc.binary, tc.binary)
			}
			if got := walkedLines(t, tc.repo); !slices.Equal(got, want) {
				t.Errorf("walked lines:\n got %q\nwant %q", got, want)
			}
		})
	}
}

// walkedLines walks main in repo and returns each added line and new file,
// sorted: the walk reports a new file before its lines when git shows it as
// text and after them when git shows it as binary.
func walkedLines(t *testing.T, repo string) []string {
	t.Helper()
	var got []string
	v := Visitor{
		OnAddedLine: func(c Commit, path string, n int, line string) error {
			got = append(got, fmt.Sprintf("%s %s:%d %q", c.Subject, path, n, line))
			return nil
		},
		OnNewFile: func(c Commit, path string) error {
			got = append(got, c.Subject+" new "+path)
			return nil
		},
	}
	if err := Walk(repo, "main", v); err != nil {
		t.Fatalf("Walk %s: %v", repo, err)
	}
	slices.Sort(got)
	return got
}
