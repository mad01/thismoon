package finder

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// maxSymrefDepth is how many symbolic refs HEAD may lead through, git's own
// limit.
const maxSymrefDepth = 5

// reftableHead is the target a HEAD file names under the reftable ref
// format, whose refs are not plain files; no branch can carry the name.
const reftableHead = "refs/heads/.invalid"

// Head is what HEAD of a working tree resolves to, read from its git files.
type Head struct {
	// Commit reports whether HEAD resolves to a commit, as HasCommit does.
	Commit bool
	// Signal is what HEAD resolved through: each value read on the way, the
	// HEAD file's first, and under reftable the table lists. It changes when
	// HEAD or the ref it names moves (a commit, a checkout, a pull), so a
	// caller that kept it can tell the repo moved since. A change git sees
	// without it, such as a repo's owner or config, leaves it as it was.
	Signal string
}

// HasCommit reports whether HEAD of the repo at dir, a working tree root as
// discovery finds it, resolves to a commit: what git rev-parse HEAD needs,
// and what a repo with no commits (a fresh git init) lacks. It reads the
// repo's git files and runs no git (ReadHead).
func HasCommit(dir string) bool {
	return ReadHead(dir).Commit
}

// ReadHead reads HEAD of the repo at dir, a working tree root, from its git
// files and runs no git. It follows a .git pointer file (a linked worktree,
// a submodule) and the commondir file to the shared refs, reads HEAD, and
// follows a symbolic ref through the loose ref files, then packed-refs. A
// detached HEAD resolves. It does not check that the commit object exists.
// Under the reftable ref format it answers from the object store: a repo
// with no objects has no commit, and one with objects counts as having one.
func ReadHead(dir string) Head {
	gitDir, ok := gitDirOf(dir)
	if !ok {
		return Head{}
	}
	commonDir := resolveCommonDir(gitDir)
	var seen []string
	head := func(commit bool) Head {
		return Head{Commit: commit, Signal: strings.Join(seen, "\n")}
	}
	value, ok := readLooseRef(gitDir, commonDir, "HEAD")
	for range maxSymrefDepth {
		if !ok {
			return head(false)
		}
		seen = append(seen, value)
		target, symbolic := strings.CutPrefix(value, "ref:")
		if !symbolic {
			return head(isObjectID(value))
		}
		target = strings.TrimSpace(target)
		if target == reftableHead {
			seen = append(seen, tableLists(gitDir, commonDir)...)
			return head(hasObjects(commonDir))
		}
		if !strings.HasPrefix(target, "refs/") || strings.Contains(target, "..") {
			return head(false)
		}
		if value, ok = readLooseRef(gitDir, commonDir, target); !ok {
			value, ok = packedRef(commonDir, target)
		}
	}
	return head(false)
}

// tableLists returns the reftable table lists of the worktree's own git dir
// and of the common dir, trimmed: git writes a new table, and so a new list,
// on every ref update.
func tableLists(gitDir, commonDir string) []string {
	dirs := []string{gitDir}
	if commonDir != gitDir {
		dirs = append(dirs, commonDir)
	}
	lists := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		data, _ := os.ReadFile(filepath.Join(dir, "reftable", "tables.list"))
		lists = append(lists, strings.TrimSpace(string(data)))
	}
	return lists
}

// gitDirOf returns the git dir of the working tree at dir: its .git
// directory, or the one its .git pointer file names.
func gitDirOf(dir string) (string, bool) {
	gitPath := filepath.Join(dir, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		return gitPath, true
	}
	gitDir := readGitdirPointer(gitPath)
	if gitDir == "" {
		return "", false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	return gitDir, true
}

// readLooseRef reads the ref file name holds, from the worktree's own git
// dir first (HEAD and the per-worktree refs live there) and then from the
// common dir, trimmed.
func readLooseRef(gitDir, commonDir, name string) (string, bool) {
	for _, dir := range []string{gitDir, commonDir} {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err == nil {
			return strings.TrimSpace(string(data)), true
		}
		if gitDir == commonDir {
			break
		}
	}
	return "", false
}

// packedRef returns the object ID packed-refs in commonDir holds for name.
// It stops at the first line past name when the file says it is sorted, as
// git writes it.
func packedRef(commonDir, name string) (string, bool) {
	f, err := os.Open(filepath.Join(commonDir, "packed-refs"))
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	sorted := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			sorted = sorted || strings.Contains(line, " sorted")
			continue
		}
		id, ref, ok := strings.Cut(line, " ")
		if !ok { // a peeled line, "^<id>"
			continue
		}
		if ref == name {
			return id, true
		}
		if sorted && ref > name {
			break
		}
	}
	return "", false
}

// isObjectID reports whether s is a full SHA-1 or SHA-256 object ID.
func isObjectID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && isLowerHex(s)
}

// isLowerHex reports whether s is lowercase hex digits only.
func isLowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// hasObjects reports whether the object store under commonDir holds any
// object: a loose object directory (two hex digits), a pack, or an
// alternates file that borrows another store's.
func hasObjects(commonDir string) bool {
	objects := filepath.Join(commonDir, "objects")
	entries, err := os.ReadDir(objects)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && len(e.Name()) == 2 && isLowerHex(e.Name()) {
			return true
		}
	}
	packs, _ := filepath.Glob(filepath.Join(objects, "pack", "*.pack"))
	if len(packs) > 0 {
		return true
	}
	_, err = os.Stat(filepath.Join(objects, "info", "alternates"))
	return err == nil
}
