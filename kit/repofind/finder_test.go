package repofind

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRemote(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{"ssh with .git", "git@github.com:org/repo.git", "org/repo"},
		{"ssh without .git", "git@github.com:org/repo", "org/repo"},
		{"https with .git", "https://github.com/org/repo.git", "org/repo"},
		{"https without .git", "https://github.com/org/repo", "org/repo"},
		{"nested org ssh", "git@github.com:a/b/c.git", "a/b/c"},
		{"empty", "", ""},
		{"unrecognised", "notaurl", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseRemote(tc.url)
			if got != tc.want {
				t.Errorf("ParseRemote(%q) = %q, want %q", tc.url, got, tc.want)
			}
		})
	}
}

func TestParseHost(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{"ssh", "git@github.com:org/repo.git", "github.com"},
		{"ssh other user", "deploy@git.example.com:org/repo", "git.example.com"},
		{"https", "https://github.com/org/repo.git", "github.com"},
		{"https no path", "https://github.com", "github.com"},
		{"empty", "", ""},
		{"unrecognised", "notaurl", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseHost(tc.url)
			if got != tc.want {
				t.Errorf("ParseHost(%q) = %q, want %q", tc.url, got, tc.want)
			}
		})
	}
}

func TestFind_populatesHost(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "org/alpha", "git@github.com:org/alpha.git")

	repos, err := Find([]string{root}, nil)
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	if len(repos) != 1 {
		t.Fatalf("expected 1 repo, got %d", len(repos))
	}
	if repos[0].Host != "github.com" {
		t.Errorf("expected host github.com, got %q", repos[0].Host)
	}
}

func TestIsRepo(t *testing.T) {
	dir := t.TempDir()
	if IsRepo(dir) {
		t.Fatal("empty dir should not be a repo")
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !IsRepo(dir) {
		t.Fatal("dir with .git should be a repo")
	}
}

func TestFind_basic(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "org/alpha", "git@github.com:org/alpha.git")
	makeRepo(t, root, "org/beta", "git@github.com:org/beta.git")
	makeRepo(t, root, "org/skip", "git@github.com:org/skip.git")

	repos, err := Find([]string{root}, []string{"org/skip"})
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("expected 2 repos, got %d: %v", len(repos), repos)
	}
	if repos[0].Name != "org/alpha" {
		t.Errorf("expected first repo to be org/alpha, got %s", repos[0].Name)
	}
	if repos[1].Name != "org/beta" {
		t.Errorf("expected second repo to be org/beta, got %s", repos[1].Name)
	}
}

func TestFind_hiddenDirSkipped(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "org/visible", "git@github.com:org/visible.git")

	hidden := filepath.Join(root, ".hidden")
	if err := os.MkdirAll(hidden, 0o755); err != nil {
		t.Fatal(err)
	}
	makeRepo(t, hidden, "org/secret", "git@github.com:org/secret.git")

	repos, err := Find([]string{root}, nil)
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	for _, r := range repos {
		if r.Name == "org/secret" {
			t.Error("hidden repo should not be discovered")
		}
	}
}

func TestFind_globExclude(t *testing.T) {
	root := t.TempDir()
	makeRepo(t, root, "foo/bar", "git@github.com:foo/bar.git")
	makeRepo(t, root, "foo/baz", "git@github.com:foo/baz.git")

	repos, err := Find([]string{root}, []string{"foo/*"})
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	if len(repos) != 0 {
		t.Errorf("expected 0 repos after glob exclude, got %d", len(repos))
	}
}

// makeRepo creates a fake git repo with a .git/config containing the given remote.
func makeRepo(t *testing.T, root, name, remoteURL string) {
	t.Helper()
	writeFile(t, filepath.Join(root, name, ".git", "config"), originConfig(remoteURL))
}

// writeFile writes content to path, creating its parent directories.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// originConfig is a git config file naming url as the origin remote.
func originConfig(url string) string {
	return "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = " + url + "\n"
}

// TestFind_gitfileCheckouts: a checkout whose .git is a pointer file takes
// its name from the origin remote of the git directory the pointer leads
// to, like a normal clone, and not from its directory names.
func TestFind_gitfileCheckouts(t *testing.T) {
	tests := []struct {
		name   string
		layout func(t *testing.T, store, checkout string)
		remote string
	}{
		{
			name: "linked worktree",
			layout: func(t *testing.T, store, checkout string) {
				linkWorktree(t, store, checkout, func(gitDir string) string { return gitDir })
			},
			remote: "git@example.invalid:acme/widget.git",
		},
		{
			name: "linked worktree with a relative pointer",
			layout: func(t *testing.T, store, checkout string) {
				linkWorktree(t, store, checkout, func(gitDir string) string {
					rel, err := filepath.Rel(checkout, gitDir)
					if err != nil {
						t.Fatal(err)
					}
					return rel
				})
			},
			remote: "git@example.invalid:acme/widget.git",
		},
		{
			name: "separate git dir",
			layout: func(t *testing.T, store, checkout string) {
				gitDir := filepath.Join(store, "gadget.git")
				writeFile(t, filepath.Join(gitDir, "config"),
					originConfig("https://example.invalid/acme/gadget.git"))
				writeFile(t, filepath.Join(checkout, ".git"), "gitdir: "+gitDir+"\n")
			},
			remote: "https://example.invalid/acme/gadget.git",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			// The git directory sits outside the walked workspace, so only
			// the checkout itself can name the org.
			store := filepath.Join(tmp, "store")
			workspace := filepath.Join(tmp, "workspace")
			checkout := filepath.Join(workspace, "feature")
			tc.layout(t, store, checkout)

			repos, err := Find([]string{workspace}, nil)
			if err != nil {
				t.Fatalf("Find error: %v", err)
			}
			if len(repos) != 1 {
				t.Fatalf("expected 1 repo, got %d: %v", len(repos), repos)
			}
			want := Repo{
				Path:   checkout,
				Name:   ParseRemote(tc.remote),
				Remote: tc.remote,
				Host:   "example.invalid",
			}
			if repos[0] != want {
				t.Errorf("Find = %+v, want %+v", repos[0], want)
			}
		})
	}
}

// linkWorktree lays out a linked worktree the way git worktree add does:
// the main repo's .git holds the config and worktrees/<name> with a
// commondir file, and the checkout's .git file points there. pointer turns
// the worktree's git dir into the path the .git file holds.
func linkWorktree(t *testing.T, store, checkout string, pointer func(gitDir string) string) {
	t.Helper()
	mainGit := filepath.Join(store, "widget", ".git")
	writeFile(
		t,
		filepath.Join(mainGit, "config"),
		originConfig("git@example.invalid:acme/widget.git"),
	)
	gitDir := filepath.Join(mainGit, "worktrees", filepath.Base(checkout))
	writeFile(t, filepath.Join(gitDir, "commondir"), "../..\n")
	writeFile(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/feature\n")
	writeFile(t, filepath.Join(gitDir, "gitdir"), filepath.Join(checkout, ".git")+"\n")
	writeFile(t, filepath.Join(checkout, ".git"), "gitdir: "+pointer(gitDir)+"\n")
}

// TestFind_gitCheckoutsAgreeWithGit builds the gitfile layouts with git
// itself and checks Find reads the same origin remote git reports, the
// value the suspenders hook asks git for.
func TestFind_gitCheckoutsAgreeWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	store := filepath.Join(tmp, "store")
	workspace := filepath.Join(tmp, "workspace")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"HOME="+home, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	widget := filepath.Join(store, "widget")
	if err := os.MkdirAll(widget, 0o755); err != nil {
		t.Fatal(err)
	}
	git(widget, "init", "-q", "-b", "main")
	git(widget, "remote", "add", "origin", "git@example.invalid:acme/widget.git")
	git(widget, "-c", "user.name=test", "-c", "user.email=test@example.invalid",
		"commit", "-q", "--allow-empty", "-m", "initial")
	git(
		widget,
		"worktree",
		"add",
		"-q",
		"-b",
		"feature",
		filepath.Join(workspace, "widget-feature"),
	)

	gadget := filepath.Join(workspace, "gadget")
	git(
		tmp,
		"init",
		"-q",
		"-b",
		"main",
		"--separate-git-dir",
		filepath.Join(store, "gadget.git"),
		gadget,
	)
	git(gadget, "remote", "add", "origin", "https://example.invalid/acme/gadget.git")

	repos, err := Find([]string{workspace}, nil)
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("expected 2 repos, got %d: %v", len(repos), repos)
	}
	for _, r := range repos {
		if want := git(r.Path, "config", "--get", "remote.origin.url"); r.Remote != want {
			t.Errorf("%s: Remote = %q, git reports %q", r.Path, r.Remote, want)
		}
		if want := ParseRemote(r.Remote); r.Name != want || !strings.HasPrefix(want, "acme/") {
			t.Errorf("%s: Name = %q, want %q from the remote", r.Path, r.Name, want)
		}
	}
}

// TestFind_symlinkedRoot: a workspace dir that is itself a symlink is
// walked through, and the repos it holds keep paths under the dir as given.
func TestFind_symlinkedRoot(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "target")
	makeRepo(t, target, "acme/alpha", "git@example.invalid:acme/alpha.git")
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	repos, err := Find([]string{link}, nil)
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	if len(repos) != 1 {
		t.Fatalf("expected 1 repo through the symlinked root, got %d: %v", len(repos), repos)
	}
	if repos[0].Name != "acme/alpha" {
		t.Errorf("Name = %q, want acme/alpha", repos[0].Name)
	}
	if want := filepath.Join(link, "acme", "alpha"); repos[0].Path != want {
		t.Errorf("Path = %q, want %q", repos[0].Path, want)
	}
}

// TestFind_unreadableGitDirIsReported: a checkout whose git directory
// cannot be read is still returned under its directory name, and Find's
// error names it, so a caller can tell the name set may be short.
func TestFind_unreadableGitDirIsReported(t *testing.T) {
	tests := []struct {
		name   string
		dotGit string
	}{
		{
			"pointer to a missing git dir",
			"gitdir: /nonexistent/acme/widget/.git/worktrees/feature\n",
		},
		{"not a pointer", "this is not a gitdir line\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			workspace := filepath.Join(t.TempDir(), "workspace")
			makeRepo(t, workspace, "acme/fine", "git@example.invalid:acme/fine.git")
			broken := filepath.Join(workspace, "broken")
			writeFile(t, filepath.Join(broken, ".git"), tc.dotGit)

			repos, err := Find([]string{workspace}, nil)
			if err == nil || !strings.Contains(err.Error(), broken) {
				t.Fatalf("Find error = %v, want one naming %s", err, broken)
			}
			names := map[string]bool{}
			for _, r := range repos {
				names[r.Name] = true
			}
			if !names["acme/fine"] || !names["workspace/broken"] {
				t.Errorf("Find = %v, want acme/fine and the fallback workspace/broken", repos)
			}
		})
	}
}

// TestFind_noOriginIsNotAnError: a local repo with no origin remote names
// itself by its directories without an error.
func TestFind_noOriginIsNotAnError(t *testing.T) {
	root := t.TempDir()
	writeFile(
		t,
		filepath.Join(root, "local", "scratch", ".git", "config"),
		"[core]\n\tbare = false\n",
	)

	repos, err := Find([]string{root}, nil)
	if err != nil {
		t.Fatalf("Find error: %v", err)
	}
	if len(repos) != 1 || repos[0].Name != "local/scratch" || repos[0].Remote != "" {
		t.Errorf("Find = %v, want one repo local/scratch with no remote", repos)
	}
}

func TestFindDedupesOverlappingRoots(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "src")
	repoPath := filepath.Join(nested, "myrepo")
	if err := os.MkdirAll(filepath.Join(repoPath, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	repos, err := Find([]string{root, nested}, nil)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(repos) != 1 {
		t.Errorf("expected 1 repo from overlapping roots, got %d: %v", len(repos), repos)
	}
}
