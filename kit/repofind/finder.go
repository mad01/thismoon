// Package repofind discovers git repositories on the local filesystem and
// parses their remotes. It is the shared git/file-tree layer under the
// suspenders pre-commit guard and the belt write-time firewall, so the two
// tools discover the same repos and derive the same org/repo names from
// them (docs/adr/0010). GitCommand runs git in a tree with that tree's own
// command hooks turned off, for the suspenders scanner and guard.
package repofind

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/gobwas/glob"
)

const workerCount = 32

var (
	sshRemoteRe   = regexp.MustCompile(`^[^@]+@[^:]+:(.+?)(?:\.git)?$`)
	httpsRemoteRe = regexp.MustCompile(`^https?://[^/]+/(.+?)(?:\.git)?$`)
)

// Repo represents a discovered git repository.
type Repo struct {
	Path   string // absolute path to repo root
	Name   string // org/repo extracted from remote, else parentdir/repodir
	Remote string // full remote URL
	Host   string // git host extracted from remote, e.g. "github.com"; "" when there is none
}

// found is one inspected repo and the error reading its config, if any.
type found struct {
	repo Repo
	err  error
}

// Find walks all dirs concurrently, returning sorted git repos that do not
// match any exclude pattern. A repo whose git config cannot be read is still
// returned, named parentdir/repodir, and its read error joins the returned
// error: the repo list is then complete but a name may be missing its org.
func Find(dirs []string, excludes []string) ([]Repo, error) {
	patterns, err := compileGlobs(excludes)
	if err != nil {
		return nil, err
	}

	workCh := make(chan string, 256)
	resultCh := make(chan found, 256)

	var wg sync.WaitGroup
	for range workerCount {
		wg.Go(func() {
			for path := range workCh {
				r, err := inspect(path)
				if matchesAny(r.Name, patterns) {
					continue
				}
				resultCh <- found{repo: r, err: err}
			}
		})
	}

	var walkErr error
	go func() {
		for _, dir := range dirs {
			expanded := ExpandHome(dir)
			if err := walkDir(expanded, workCh); err != nil {
				walkErr = fmt.Errorf("walk %s: %w", dir, err)
			}
		}
		close(workCh)
	}()

	go func() {
		wg.Wait()
		close(resultCh)
	}()

	// Overlapping roots (~/code plus ~/code/src) discover the same repo
	// twice; keep the first.
	seen := make(map[string]bool)
	var repos []Repo
	var readErrs []error
	for f := range resultCh {
		if seen[f.repo.Path] {
			continue
		}
		seen[f.repo.Path] = true
		repos = append(repos, f.repo)
		if f.err != nil {
			readErrs = append(readErrs, f.err)
		}
	}

	sort.Slice(repos, func(i, j int) bool {
		return repos[i].Name < repos[j].Name
	})
	// Workers finish in any order; sort so the error reads the same each run.
	sort.Slice(readErrs, func(i, j int) bool {
		return readErrs[i].Error() < readErrs[j].Error()
	})
	return repos, errors.Join(append([]error{walkErr}, readErrs...)...)
}

// IsRepo reports whether path contains a .git directory or file.
func IsRepo(path string) bool {
	info, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil && info != nil
}

// InsideWorkTree reports whether dir is anywhere inside a git working tree,
// including subdirectories of a repository (unlike IsRepo, which only checks
// for a .git at the path itself).
func InsideWorkTree(dir string) bool {
	out, err := GitCommand(dir, "rev-parse", "--is-inside-work-tree").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// ParseRemote extracts "org/repo" from SSH or HTTPS git remote URLs.
// Returns "" when the URL cannot be parsed.
func ParseRemote(url string) string {
	url = strings.TrimSpace(url)

	if m := sshRemoteRe.FindStringSubmatch(url); len(m) == 2 {
		return m[1]
	}
	if m := httpsRemoteRe.FindStringSubmatch(url); len(m) == 2 {
		return m[1]
	}
	return ""
}

// ParseHost extracts the hostname from SSH or HTTPS git remote URLs
// (git@HOST:org/repo, https://HOST/org/repo). Returns "" when the URL
// carries no recognizable host.
func ParseHost(url string) string {
	url = strings.TrimSpace(url)
	if url == "" {
		return ""
	}

	// SSH format: user@HOST:path
	if !strings.Contains(url, "://") {
		host, _, ok := strings.Cut(url, ":")
		if !ok {
			return ""
		}
		if at := strings.LastIndex(host, "@"); at != -1 {
			host = host[at+1:]
		}
		return host
	}

	// HTTPS format: scheme://HOST/path
	_, rest, _ := strings.Cut(url, "://")
	host, _, _ := strings.Cut(rest, "/")
	return host
}

// ExpandHome expands a leading ~ to the user's home directory.
func ExpandHome(p string) string {
	if len(p) == 0 || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[1:])
}

// walkDir sends all candidate repo root paths into workCh.
// It skips hidden directories (names starting with .) but not the root dir.
// A root that is itself a symlink is walked through, since WalkDir lstats
// its root and would not descend; the paths sent stay spelled under root.
func walkDir(root string, workCh chan<- string) error {
	walkRoot := root
	if info, err := os.Lstat(root); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			walkRoot = resolved
		}
	}
	return filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// Swallow any error on an individual entry, such as a
			// permission error.
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if path != walkRoot && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if IsRepo(path) {
			workCh <- underRoot(root, walkRoot, path)
			// Don't recurse into nested repos.
			return filepath.SkipDir
		}
		return nil
	})
}

// underRoot spells path, found by walking walkRoot, under root instead.
func underRoot(root, walkRoot, path string) string {
	if walkRoot == root {
		return path
	}
	rel, err := filepath.Rel(walkRoot, path)
	if err != nil {
		return path
	}
	return filepath.Join(root, rel)
}

// inspect builds the Repo at path from the origin remote in its git config.
// A repo with no parsable remote is named parentdir/repodir. So is a repo
// whose config cannot be read, and the read error comes back with it.
func inspect(path string) (Repo, error) {
	remote, err := readRemote(path)
	if err != nil {
		err = fmt.Errorf("read origin remote of %s: %w", path, err)
	}
	name := ParseRemote(remote)
	if name == "" {
		parent := filepath.Base(filepath.Dir(path))
		name = parent + "/" + filepath.Base(path)
	}
	return Repo{
		Path:   path,
		Name:   name,
		Remote: remote,
		Host:   ParseHost(remote),
	}, err
}

// configPath returns the config file git reads for the checkout at
// repoPath. A .git directory holds it. A .git file, as in a linked worktree
// or a --separate-git-dir clone, names the git directory in a "gitdir:"
// line instead. A git directory with a commondir file, as a linked
// worktree's has, keeps its config in the directory that file names.
func configPath(repoPath string) (string, error) {
	gitDir, err := resolveGitDir(repoPath)
	if err != nil {
		return "", err
	}
	commonDir, err := resolveCommonDir(gitDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(commonDir, "config"), nil
}

// resolveGitDir returns the git directory of the checkout at repoPath: its
// .git directory, or the directory its .git file points at.
func resolveGitDir(repoPath string) (string, error) {
	dotGit := filepath.Join(repoPath, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return dotGit, nil
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return "", err
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	gitDir = strings.TrimSpace(gitDir)
	if !ok || gitDir == "" {
		return "", fmt.Errorf(`%s holds no "gitdir: <path>" line`, dotGit)
	}
	// git reads a relative pointer against the directory holding .git.
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoPath, gitDir)
	}
	return gitDir, requireDir(gitDir, dotGit)
}

// resolveCommonDir returns the directory holding the config gitDir shares:
// the one its commondir file names, else gitDir itself.
func resolveCommonDir(gitDir string) (string, error) {
	commonFile := filepath.Join(gitDir, "commondir")
	data, err := os.ReadFile(commonFile)
	if errors.Is(err, fs.ErrNotExist) {
		return gitDir, nil
	}
	if err != nil {
		return "", err
	}
	commonDir := strings.TrimSpace(string(data))
	if commonDir == "" {
		return "", fmt.Errorf("%s is empty", commonFile)
	}
	// git reads a relative commondir against the git directory.
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitDir, commonDir)
	}
	return commonDir, requireDir(commonDir, commonFile)
}

// requireDir reports an error unless dir, named by the file from, is a
// directory.
func requireDir(dir, from string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%s points at a git directory that cannot be read: %w", from, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s points at %s, which is not a directory", from, dir)
	}
	return nil
}

// readRemote returns the [remote "origin"] url from the config git reads
// for the checkout at repoPath. A repo with no config file or no origin has
// no remote, which is not an error: git itself needs neither.
func readRemote(repoPath string) (string, error) {
	path, err := configPath(repoPath)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()

	inOrigin := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == `[remote "origin"]` {
			inOrigin = true
			continue
		}
		if inOrigin {
			if strings.HasPrefix(line, "[") {
				break
			}
			if strings.HasPrefix(line, "url") {
				parts := strings.SplitN(line, "=", 2)
				if len(parts) == 2 {
					return strings.TrimSpace(parts[1]), nil
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return "", nil
}

func compileGlobs(patterns []string) ([]*glob.Pattern, error) {
	compiled := make([]*glob.Pattern, 0, len(patterns))
	for _, p := range patterns {
		g, err := glob.Compile(p, '/')
		if err != nil {
			return nil, fmt.Errorf("invalid exclude pattern %q: %w", p, err)
		}
		compiled = append(compiled, g)
	}
	return compiled, nil
}

func matchesAny(name string, patterns []*glob.Pattern) bool {
	for _, g := range patterns {
		if g.Match(name) {
			return true
		}
	}
	return false
}
