package guard

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// outgoingKey is the fakeGit key of the log call a push makes for rng.
func outgoingKey(rng string) string {
	return "*|log -z " + outgoingFormat + " -n " + outgoingLogLimit + " " + rng
}

// outgoingRecord is one commit of that log, by a clean author and committer.
func outgoingRecord(sha, message string) string {
	return identityRecord(sha, "t", "t@example.com", "t", "t@example.com", message)
}

// identityRecord is one commit of that log with the identity given.
func identityRecord(sha, author, authorEmail, committer, committerEmail, message string) string {
	return strings.Join(
		[]string{sha, author, authorEmail, committer, committerEmail, message},
		"\n",
	) +
		"\n\x00"
}

func TestPublishInternalNamesIdentityFake(t *testing.T) {
	pushRepo := func(log string) map[string]string {
		return map[string]string{
			"*|remote get-url origin":                               publicOrigin,
			"*|rev-parse --verify --quiet refs/remotes/origin/HEAD": "abc",
			outgoingKey("refs/remotes/origin/HEAD..feat"):           log,
		}
	}
	commitRepo := func(varOut string) map[string]string {
		return map[string]string{"*|remote get-url origin": publicOrigin, "*|var -l": varOut}
	}
	listed := "GIT_COMMITTER_IDENT=t <t@example.com> 0 +0000\n" +
		"GIT_AUTHOR_IDENT=Dev <dev@internalco.example> 0 +0000\nGIT_EDITOR=vi"
	tests := []struct {
		name    string
		command string
		git     map[string]string
		want    []string // substrings of the reason; nil means the call passes
	}{
		{
			name: "push: listed author name", command: "git push origin feat",
			git: pushRepo(identityRecord("1a2b3c4", "Internalco Bot", "bot@example.com",
				"t", "t@example.com", "fix typo")),
			want: []string{"commit 1a2b3c4 author name: internalco", "--reset-author"},
		},
		{
			name: "push: one author down the history is named once", command: "git push origin feat",
			git: pushRepo(
				identityRecord(
					"2b2b2b2",
					"t",
					"t@internalco.example",
					"t",
					"t@example.com",
					"two",
				) +
					identityRecord(
						"1a2b3c4",
						"t",
						"t@internalco.example",
						"t",
						"t@example.com",
						"one",
					),
			),
			want: []string{"commit 2b2b2b2 author email: internalco"},
		},
		{
			name: "push: clean identities pass", command: "git push origin feat",
			git: pushRepo(
				outgoingRecord("1a2b3c4", "fix typo") + outgoingRecord("2b2b2b2", "docs"),
			),
		},
		{
			name: "push: log past the budget denies", command: "git push origin feat",
			git: pushRepo(
				outgoingRecord("1a2b3c4", strings.Repeat("fix typo\n", maxPushLogBytes/8)),
			),
			want: []string{"more commit and tag text than belt can check in time"},
		},
		{
			name: "push: listed tagger of a pushed tag", command: "git push origin v1",
			git: map[string]string{
				"*|remote get-url origin": publicOrigin,
				"*|for-each-ref " + taggerFormat + " refs/tags/v1": "v1\x00Internalco Releaser\x00" +
					"<rel@example.com>",
			},
			want: []string{"tag v1 tagger name: internalco", "delete the tag"},
		},
		{
			name: "push: a lightweight tag has no tagger", command: "git push --tags origin",
			git: map[string]string{
				"*|remote get-url origin":                            publicOrigin,
				"*|for-each-ref --format=%(refname:short) refs/tags": "v1",
				"*|for-each-ref " + taggerFormat + " refs/tags":      "\n",
			},
		},
		{
			name: "commit: -c user.email", command: "git -c user.email=dev@internalco.example commit",
			git:  commitRepo(cleanIdentity),
			want: []string{"-c user.email value: internalco", "--author"},
		},
		{
			name:    "commit: GIT_AUTHOR_EMAIL set in the line",
			command: "GIT_AUTHOR_EMAIL=dev@internalco.example git commit --amend --no-edit",
			git:     commitRepo(cleanIdentity),
			want:    []string{"command text, which sets GIT_AUTHOR_EMAIL: internalco"},
		},
		{
			name: "commit: --author from a substitution", command: `git commit --author="$(cat a.txt)"`,
			git:  commitRepo(cleanIdentity),
			want: []string{"--author value, which holds a substitution"},
		},
		{
			name: "commit: git var prints nothing", command: "git commit -m 'fix typo'",
			git:  commitRepo(""),
			want: []string{"git var -l printed nothing"},
		},
		{
			name: "commit: listed author git resolves", command: "git commit",
			git:  commitRepo(listed),
			want: []string{"author email git resolves: internalco"},
		},
		{
			name:    "commit: a dry run records none",
			command: "git commit --dry-run",
			git:     commitRepo(listed),
		},
		{
			name: "commit: an internal repo is not public", command: "git commit",
			git: map[string]string{"*|remote get-url origin": internalOrigin, "*|var -l": listed},
		},
		{
			name:    "commit: clean identity passes",
			command: "git commit",
			git:     commitRepo(cleanIdentity),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newPublishGuard(EventBash, publishFixture{git: tt.git})
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: "/repo"})
			if (d != nil) != (tt.want != nil) {
				t.Fatalf("Check(%q) denial = %v, want deny %v", tt.command, d, tt.want != nil)
			}
			for _, w := range tt.want {
				if !strings.Contains(d.Reason, w) {
					t.Errorf("reason %q lacks %q", d.Reason, w)
				}
			}
			if d != nil && strings.Count(d.Reason, "author email: internalco") > 1 {
				t.Errorf("reason %q names one identity value twice", d.Reason)
			}
		})
	}
}

// identityGit runs git in repo for a test, isolated from the machine's
// own config, with extra environment.
type identityGit struct {
	t    *testing.T
	repo string
}

func (r identityGit) run(env []string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.repo
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// identityEnv gives a commit the author and committer named.
func identityEnv(author, authorEmail, committer, committerEmail string) []string {
	return []string{
		"GIT_AUTHOR_NAME=" + author, "GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_COMMITTER_NAME=" + committer, "GIT_COMMITTER_EMAIL=" + committerEmail,
	}
}

// isolateGitIdentity keeps the machine's git config and identity variables
// out of the git calls belt makes, so the repo's own config decides.
func isolateGitIdentity(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range append(slices.Clone(identityVars), "EMAIL") {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPublishInternalNamesRealGitIdentity(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	isolateGitIdentity(t)
	r := identityGit{t: t, repo: t.TempDir()}
	clean := identityEnv("t", "t@example.com", "t", "t@example.com")
	r.run(nil, "init", "-q", "-b", "main")
	r.run(nil, "config", "user.name", "t")
	r.run(nil, "config", "user.email", "t@example.com")
	// The remote already has a commit whose author holds the name: no push
	// may judge it again.
	r.run(identityEnv("Internalco Dev", "dev@example.com", "t", "t@example.com"),
		"commit", "-q", "--allow-empty", "-m", "init")
	r.run(nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	r.run(nil, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	r.run(nil, "remote", "add", "origin", "https://github.com/acme/public.git")
	branch := func(name string, env []string) string {
		r.run(nil, "checkout", "-q", "-b", name, "main")
		r.run(env, "commit", "-q", "--allow-empty", "-m", "fix typo")
		return r.run(nil, "rev-parse", "--short", "HEAD")
	}
	branch("clean", clean)
	// want is a substring of the reason; "" means the call passes.
	type identityCase struct{ name, command, want string }
	cases := []identityCase{
		{"commits the remote has", "git push origin main", ""},
		{"clean branch on top of them", "git push origin clean", ""},
	}
	listed := []struct {
		branch, field string
		env           []string
	}{
		{
			"author-name",
			"author name",
			identityEnv("Internalco Dev", "dev@example.com", "t", "t@example.com"),
		},
		{
			"author-mail",
			"author email",
			identityEnv("t", "dev@internalco.example", "t", "t@example.com"),
		},
		{
			"committer-mail",
			"committer email",
			identityEnv("t", "t@example.com", "t", "ci@internalco.example"),
		},
	}
	for _, c := range listed {
		sha := branch(c.branch, c.env)
		cases = append(cases, identityCase{
			c.field, "git push -u origin " + c.branch, "commit " + sha + " " + c.field + ": internalco",
		})
	}
	r.run(nil, "checkout", "-q", "main")
	r.run(identityEnv("t", "t@example.com", "Internalco Releaser", "rel@example.com"),
		"tag", "-a", "v1", "-m", "release")
	r.run(nil, "tag", "v0")
	cases = append(cases, []identityCase{
		{"listed tagger by name", "git push origin v1", "tag v1 tagger name: internalco"},
		{"listed tagger by ref", "git push origin refs/tags/v1", "tag v1 tagger name: internalco"},
		{"listed tagger in a sweep", "git push --tags origin", "tag v1 tagger name: internalco"},
		{"lightweight tag", "git push origin v0", ""},
		{"clean commit", "git commit -m 'fix typo'", ""},
		{"clean editor commit", "git commit --amend --no-edit", ""},
		{
			"listed --author", `git commit --author="Internalco Dev <dev@example.com>"`,
			"--author value: internalco",
		},
		{
			"listed --author with a message", `git commit -m 'fix typo' --author "Dev <dev@internalco.example>"`,
			"--author value: internalco",
		},
	}...)
	g := NewPublishInternalNames(
		config.Config{Names: config.InternalNames{BlockedWords: []string{"internalco"}}}, EventBash)
	g.emit = func(notify.Event) {}
	check := func(name, command, want string) {
		t.Helper()
		d := g.Check(Input{Event: EventBash, Command: command, Cwd: r.repo})
		switch {
		case want == "" && d != nil:
			t.Errorf("%s: Check(%q) must pass, got %s", name, command, d.Reason)
		case want != "" && d == nil:
			t.Errorf("%s: Check(%q) must deny", name, command)
		case want != "" && !strings.Contains(d.Reason, want):
			t.Errorf("%s: reason %q lacks %q", name, d.Reason, want)
		}
	}
	for _, c := range cases {
		check(c.name, c.command, c.want)
	}
	// The repo's own user.email holds the name: the commit denies before it
	// exists, with or without a message.
	r.run(nil, "config", "user.email", "dev@internalco.example")
	check("configured email", "git commit -m 'fix typo'", "author email git resolves: internalco")
	check("configured email, editor", "git commit", "committer email git resolves: internalco")
	// What the line itself sets is what the commit records: a -c setting and
	// the identity variables in front of the commit clear the configured
	// email, and --author clears the author but not the committer.
	check("-c clears it", "git -c user.email=t@example.com commit -m x", "")
	check(
		"variables clear it",
		"GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_EMAIL=t@example.com git commit -m x",
		"",
	)
	check("--author leaves the committer", `git commit --author="t <t@example.com>" -m x`,
		"committer email git resolves: internalco")
	check("--author way out", `git commit --author="t <t@example.com>" -m x`,
		"git -c user.name=<name> -c user.email=<address> commit")
	check(
		"--author and -c",
		`git -c user.email=t@example.com commit --author="t <t@example.com>" -m x`,
		"",
	)
}

// TestPublishInternalNamesLongPushLog pins that the commits of a push are
// read up to the commit cap whatever their bodies hold: 200 commits with
// long bodies fit the bound on the git output of a push.
func TestPublishInternalNamesLongPushLog(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	isolateGitIdentity(t)
	r := identityGit{t: t, repo: t.TempDir()}
	clean := identityEnv("t", "t@example.com", "t", "t@example.com")
	r.run(nil, "init", "-q", "-b", "main")
	r.run(clean, "commit", "-q", "--allow-empty", "-m", "init")
	r.run(nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	r.run(nil, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	r.run(nil, "remote", "add", "origin", "https://github.com/acme/public.git")
	const commits, bodyBytes = 200, 1500
	body := strings.Repeat("fix typo in the docs\n", bodyBytes/21)
	var stream strings.Builder
	for i := range commits {
		msg := fmt.Sprintf("fix typo %d\n\n%s", i, body)
		fmt.Fprintf(&stream, "commit refs/heads/long\ncommitter t <t@example.com> %d +0000\n", i)
		fmt.Fprintf(&stream, "data %d\n%s\n", len(msg), msg)
		if i == 0 {
			stream.WriteString("from refs/heads/main^0\n")
		}
	}
	cmd := gitCmd(r.repo, "fast-import", "--quiet")
	cmd.Stdin = strings.NewReader(stream.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v\n%s", err, out)
	}
	g := NewPublishInternalNames(
		config.Config{Names: config.InternalNames{BlockedWords: []string{"internalco"}}}, EventBash)
	g.emit = func(notify.Event) {}
	if d := g.Check(Input{Event: EventBash, Command: "git push origin long", Cwd: r.repo}); d != nil {
		t.Errorf("a push of %d commits of %d bytes must pass, got %s", commits, bodyBytes, d.Reason)
	}
}
