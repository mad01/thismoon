package syncer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd"
	"github.com/mad01/thismoon/services/csl/internal/gitcmd/gitcmdtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// behindURL is the origin URL of the clones these tests pull; the clone's
// own config rewrites it to a bare repo in a temp folder.
const behindURL = "https://example.com/org/behind.git"

func TestRefusedSetting(t *testing.T) {
	tests := []struct {
		scope, key, value string
		want              bool
	}{
		{"local", "core.sshcommand", "ssh -i key", true},
		{"worktree", "core.sshcommand", "ssh -i key", true},
		{"global", "core.sshcommand", "ssh -i key", false},
		{"system", "core.sshcommand", "ssh -i key", false},
		{"command", "core.sshcommand", "ssh -i key", false},
		{"local", "Core.SshCommand", "ssh", true},
		{"local", "core.gitproxy", "proxy for example.com", true},
		{"local", "core.askpass", "/bin/askpass", true},
		{"local", "core.alternaterefscommand", "list-refs", true},
		{"local", "core.editor", "vi", false},
		{"local", "core.x.sshcommand", "ssh", false},
		{"local", "credential.helper", "!f() { echo; }; f", true},
		{"local", "credential.helper", "/usr/local/bin/helper", true},
		{"local", "credential.helper", "osxkeychain", true},
		{"local", "credential.helper", "", false},
		{"local", "credential.https://Example.com/a.b.helper", "!gh auth git-credential", true},
		{"global", "credential.https://example.com.helper", "!gh auth git-credential", false},
		{"local", "credential.https://example.com.username", "me", false},
		{"local", "remote.origin.uploadpack", "git-upload-pack", true},
		{"local", "remote.origin.receivepack", "git-receive-pack", false},
		{"local", "remote.origin.url", "git@example.com:org/repo.git", false},
		{"local", "filter.lfs.smudge", "git-lfs smudge -- %f", true},
		{"local", "filter.lfs.clean", "git-lfs clean -- %f", true},
		{"local", "filter.lfs.process", "git-lfs filter-process", true},
		{"local", "filter.lfs.required", "true", false},
		{"global", "filter.lfs.process", "git-lfs filter-process", false},
		{"local", "gpg.program", "gpg2", true},
		{"local", "gpg.ssh.program", "ssh-keygen", true},
		{"local", "gpg.format", "ssh", false},
		{"local", "submodule.lib.update", "!sh -c run", true},
		{"local", "submodule.lib.update", "rebase", false},
		// A hook defined in config is gitcmd's to shut, not a refusal.
		{"local", "hook.lint.command", "make lint", false},
		{"local", "alias.remote-x", "!sh -c run", true},
		{"local", "alias.credential-x", "!sh -c run", true},
		{"local", "alias.remote-x.command", "!sh -c run", true},
		{"local", "alias.co", "checkout", false},
		{"local", "alias.co.command", "checkout", false},
		{"local", "url.git@example.com:.insteadof", "https://example.com/", false},
	}
	for _, tt := range tests {
		e := configEntry{scope: tt.scope, key: tt.key, value: tt.value}
		got, ok := refusedSetting(
			[]configEntry{{scope: "local", key: "core.bare", value: "false"}, e},
		)
		if ok != tt.want {
			t.Errorf("%s %s=%q: refused %v, want %v", tt.scope, tt.key, tt.value, ok, tt.want)
		}
		if ok && got != e {
			t.Errorf("%s %s: refused on %+v, want the entry itself", tt.scope, tt.key, got)
		}
	}
}

func TestParseConfigList(t *testing.T) {
	out := "local\x00core.bare\nfalse\x00local\x00core.noval\x00" +
		"global\x00credential.https://example.com.helper\n!f; f\nline two\x00"
	want := []configEntry{
		{"local", "core.bare", "false"},
		{"local", "core.noval", ""},
		{"global", "credential.https://example.com.helper", "!f; f\nline two"},
	}
	got := parseConfigList([]byte(out))
	if len(got) != len(want) {
		t.Fatalf("parsed %d entries %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// ownConfigCases are settings a checkout's own config may hold that make a
// pull start a program. set writes the setting into the clone at dir,
// pointed at marker, with whatever else a pull needs to reach it.
var ownConfigCases = []struct {
	key string
	set func(t *testing.T, dir, marker string)
}{
	{"core.sshCommand", func(t *testing.T, dir, marker string) {
		gitcmdtest.Git(t, dir, "config", "core.sshCommand", marker)
		gitcmdtest.Git(
			t,
			dir,
			"config",
			"remote.origin.url",
			"ssh://example.invalid/org/behind.git",
		)
	}},
	{"credential.helper", func(t *testing.T, dir, marker string) {
		// A remote that asks for a password makes git call the helper.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)
		gitcmdtest.Git(t, dir, "config", "credential.helper", "!"+marker)
		gitcmdtest.Git(t, dir, "config", "remote.origin.url", srv.URL+"/org/behind.git")
	}},
	{"filter.x.smudge", func(t *testing.T, dir, marker string) {
		filterEveryFile(t, dir)
		gitcmdtest.Git(t, dir, "config", "filter.x.smudge", marker)
	}},
	{"remote.origin.uploadpack", func(t *testing.T, dir, marker string) {
		gitcmdtest.Git(t, dir, "config", "remote.origin.uploadpack", marker)
	}},
	{"alias.remote-x", func(t *testing.T, dir, marker string) {
		// The remote's helper is git remote-x, which this alias defines.
		gitcmdtest.Git(t, dir, "config", "alias.remote-x", "!"+marker)
		gitcmdtest.Git(t, dir, "config", "remote.origin.vcs", "x")
	}},
}

// TestPullRepoRefusesProgramInOwnConfig: a sync pull of a clone whose own
// config names a program for the pull to start fails with a message that
// names the key, fetches nothing and never starts the program. The same
// pull without the check does start it, so the refusal is what stops it.
func TestPullRepoRefusesProgramInOwnConfig(t *testing.T) {
	for _, c := range ownConfigCases {
		t.Run(c.key, func(t *testing.T) {
			isolatePull(t)
			marker, runs := gitcmdtest.Marker(t)

			plain := behindWith(t, c.set, marker)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_ = gitcmd.Command(ctx, plain, "pull", "--ff-only", "--no-rebase").Run()
			before := runs()
			if before == 0 {
				t.Fatalf("a pull without the check never ran the program %s names", c.key)
			}

			dir := behindWith(t, c.set, marker)
			heads := gitcmdtest.Git(t, dir, "rev-parse", "HEAD", "origin/main")
			r := pullRepo(
				context.Background(),
				finder.Repo{Name: "org/behind", Path: dir, Remote: behindURL},
				false,
			)
			if r.Status != "fail" || !strings.Contains(r.Message, strings.ToLower(c.key)) ||
				!strings.Contains(r.Message, "global git config") {
				t.Errorf(
					"status %q message %q, want fail naming %s and the global config",
					r.Status,
					r.Message,
					c.key,
				)
			}
			if got := runs() - before; got != 0 {
				t.Errorf("the refused pull ran the program %s names %d times", c.key, got)
			}
			if after := gitcmdtest.Git(t, dir, "rev-parse", "HEAD", "origin/main"); after != heads {
				t.Errorf("the refused pull moved HEAD and origin/main from %q to %q", heads, after)
			}
		})
	}
}

// TestPullRepoRefusesBeforeItsStatus: a sync pull of a clone whose own
// config names a clean filter for a tracked file whose stat data no longer
// matches the index refuses the repo, dry run or not, and never runs the
// filter. The status a sync pull runs does run it, the control, so the
// check runs ahead of that status.
func TestPullRepoRefusesBeforeItsStatus(t *testing.T) {
	isolatePull(t)
	marker, runs := gitcmdtest.Marker(t)

	plain := behindWith(t, setCleanFilter, marker)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = gitcmd.Command(ctx, plain, "status", "--porcelain", "-uno").Run()
	if runs() == 0 {
		t.Fatal("the status a sync pull runs never ran the clean filter")
	}

	for _, dryRun := range []bool{false, true} {
		dir := behindWith(t, setCleanFilter, marker)
		before := runs()
		r := pullRepo(ctx, finder.Repo{Name: "org/behind", Path: dir, Remote: behindURL}, dryRun)
		if r.Status != "fail" || !strings.Contains(r.Message, "filter.x.clean") {
			t.Errorf(
				"dry run %v: status %q message %q, want fail naming filter.x.clean",
				dryRun,
				r.Status,
				r.Message,
			)
		}
		if got := runs() - before; got != 0 {
			t.Errorf("dry run %v: the refused pull ran the clean filter %d times", dryRun, got)
		}
	}
}

// setCleanFilter names marker as the clean filter for every file in the
// clone at dir, in its own config, and moves a.txt's stat data off the
// index, so the next status runs the filter on it.
func setCleanFilter(t *testing.T, dir, marker string) {
	t.Helper()
	filterEveryFile(t, dir)
	gitcmdtest.Git(t, dir, "config", "filter.x.clean", marker)
	gitcmdtest.Restat(t, filepath.Join(dir, "a.txt"))
}

// filterEveryFile gives every file in the clone at dir the filter x, in
// the clone's own attributes.
func filterEveryFile(t *testing.T, dir string) {
	t.Helper()
	info := filepath.Join(dir, ".git", "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info, "attributes"), []byte("* filter=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPullRepoAllowsProgramInGlobalConfig: the same keys in the user's
// global config are the user's own and do not refuse the pull.
func TestPullRepoAllowsProgramInGlobalConfig(t *testing.T) {
	global := isolatePull(t)
	marker, _ := gitcmdtest.Marker(t)
	cfg := "[core]\n\tsshCommand = " + marker + "\n" +
		"[credential]\n\thelper = !" + marker + "\n" +
		"[filter \"x\"]\n\tsmudge = " + marker + "\n" +
		"[gpg]\n\tprogram = " + marker + "\n"
	if err := os.WriteFile(global, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := behindWith(t, func(*testing.T, string, string) {}, marker)

	r := pullRepo(
		context.Background(),
		finder.Repo{Name: "org/behind", Path: dir, Remote: behindURL},
		false,
	)
	if r.Status != "updated" {
		t.Errorf("status %q message %q, want updated", r.Status, r.Message)
	}
}

// TestPullRepoPullsCleanRepo: a clone whose config names no program pulls
// as before.
func TestPullRepoPullsCleanRepo(t *testing.T) {
	isolatePull(t)
	dir := behindWith(t, func(*testing.T, string, string) {}, "")

	r := pullRepo(
		context.Background(),
		finder.Repo{Name: "org/behind", Path: dir, Remote: behindURL},
		false,
	)
	if r.Status != "updated" || r.Message != "" {
		t.Errorf("status %q message %q, want updated with no message", r.Status, r.Message)
	}
}

// TestPullOnceRefusesUnreadableConfig: a config git cannot read refuses the
// pull.
func TestPullOnceRefusesUnreadableConfig(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of mode 000")
	}
	isolatePull(t)
	dir := behindWith(t, func(*testing.T, string, string) {}, "")
	cfg := filepath.Join(dir, ".git", "config")
	if err := os.Chmod(cfg, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfg, 0o644) })

	_, err := PullOnce(context.Background(), dir)
	if !errors.Is(err, errPullRefused) || !strings.Contains(err.Error(), "cannot read") {
		t.Errorf("PullOnce: %v, want a refusal that says the config cannot be read", err)
	}
}

// TestPullOnceRefusesWhenConfigReadTimesOut: a config read that runs past
// its bound refuses the pull and fetches nothing.
func TestPullOnceRefusesWhenConfigReadTimesOut(t *testing.T) {
	isolatePull(t)
	dir := behindWith(t, func(*testing.T, string, string) {}, "")
	heads := gitcmdtest.Git(t, dir, "rev-parse", "HEAD", "origin/main")
	old := configReadTimeout
	configReadTimeout = time.Nanosecond
	t.Cleanup(func() { configReadTimeout = old })

	_, err := PullOnce(context.Background(), dir)
	if !errors.Is(err, errPullRefused) || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("PullOnce: %v, want a refusal that says the read timed out", err)
	}
	if after := gitcmdtest.Git(t, dir, "rev-parse", "HEAD", "origin/main"); after != heads {
		t.Errorf("the refused pull moved HEAD and origin/main from %q to %q", heads, after)
	}
}

// isolatePull seals git off from the user's config and environment: HOME
// in a temp folder, no system config, and a global config in an empty temp
// file whose path it returns. It unsets the variables that would name a
// program in place of the config keys under test, and stops git prompting
// for a password.
func isolatePull(t *testing.T) (globalConfig string) {
	t.Helper()
	gitcmdtest.Isolate(t)
	globalConfig = filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalConfig, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalConfig)
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	for _, k := range []string{"GIT_SSH", "GIT_SSH_COMMAND", "GIT_ASKPASS", "SSH_ASKPASS", "GIT_PROXY_COMMAND"} {
		t.Setenv(k, "") // restores the old value when the test ends
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	return globalConfig
}

// behindWith makes a clone one commit behind its origin, at behindURL, and
// runs set on it with marker.
func behindWith(t *testing.T, set func(t *testing.T, dir, marker string), marker string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "behind")
	gitcmdtest.Behind(t, dir, behindURL)
	set(t, dir, marker)
	return dir
}

// TestPullRepoRunsNoGitInSubmodules: a sync pull fetches no submodule, so
// a program a submodule's own config names, which the check of the
// superproject's config does not see, never runs. A pull that recurses
// does run it.
func TestPullRepoRunsNoGitInSubmodules(t *testing.T) {
	isolatePull(t)
	marker, runs := gitcmdtest.Marker(t)
	origin, bump := superWithSubmodule(t)
	plain := cloneWithRiskySubmodule(t, origin, marker)
	dir := cloneWithRiskySubmodule(t, origin, marker)
	bump()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = gitcmd.Command(ctx, plain, "pull", "--ff-only", "--no-rebase").Run()
	before := runs()
	if before == 0 {
		t.Fatal("a pull that recurses never ran the program the submodule's config names")
	}

	r := pullRepo(
		context.Background(),
		finder.Repo{Name: "org/super", Path: dir, Remote: origin},
		false,
	)
	if r.Status != "updated" {
		t.Errorf("status %q message %q, want updated", r.Status, r.Message)
	}
	if got := runs() - before; got != 0 {
		t.Errorf("the sync pull ran the program the submodule's config names %d times", got)
	}
}

// superWithSubmodule makes a bare repo whose main holds a submodule at
// sub, and returns its path and a func that pushes a commit moving sub to
// a commit the submodule's own origin lacks.
func superWithSubmodule(t *testing.T) (origin string, bump func()) {
	t.Helper()
	tmp := t.TempDir()
	subBare := filepath.Join(tmp, "sub.git")
	gitcmdtest.Git(
		t,
		tmp,
		"clone",
		"-q",
		"--bare",
		gitcmdtest.Repo(t, filepath.Join(tmp, "subseed")),
		subBare,
	)
	super := gitcmdtest.Repo(t, filepath.Join(tmp, "super"))
	gitcmdtest.Git(
		t,
		super,
		"-c",
		"protocol.file.allow=always",
		"submodule",
		"add",
		"-q",
		subBare,
		"sub",
	)
	gitcmdtest.Git(t, super, "commit", "-q", "-m", "add sub")
	origin = filepath.Join(tmp, "super.git")
	gitcmdtest.Git(t, tmp, "clone", "-q", "--bare", super, origin)
	return origin, func() {
		sub := filepath.Join(super, "sub")
		if err := os.WriteFile(filepath.Join(sub, "b.txt"), []byte("b\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitcmdtest.Git(t, sub, "add", "b.txt")
		gitcmdtest.Git(t, sub, "commit", "-q", "-m", "second")
		gitcmdtest.Git(t, super, "commit", "-q", "-am", "bump sub")
		gitcmdtest.Git(t, super, "push", "-q", origin, "main")
	}
}

// cloneWithRiskySubmodule clones origin with the submodule checked out,
// and points the submodule's own config at an ssh remote whose ssh command
// is marker.
func cloneWithRiskySubmodule(t *testing.T, origin, marker string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "super")
	gitcmdtest.Git(t, filepath.Dir(dir), "-c", "protocol.file.allow=always",
		"clone", "-q", "--recurse-submodules", origin, dir)
	sub := filepath.Join(dir, "sub")
	gitcmdtest.Git(t, sub, "config", "core.sshCommand", marker)
	gitcmdtest.Git(t, sub, "config", "remote.origin.url", "ssh://example.invalid/sub.git")
	return dir
}
