package guard

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"image/png"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

const (
	publicOrigin   = "git@github.com:acme/public.git"
	internalOrigin = "git@git.internal.example:org/repo.git"
)

// fakeGit answers git calls from a map keyed "<dir>|<args>" or, for any
// dir, "*|<args>". Unknown calls return "" like a failing git would.
func fakeGit(answers map[string]string) func(dir string, args ...string) string {
	return func(dir string, args ...string) string {
		key := strings.Join(args, " ")
		if v, ok := answers[dir+"|"+key]; ok {
			return v
		}
		return answers["*|"+key]
	}
}

// cleanIdentity is the git var -l answer of a repo whose author and
// committer hold no blocked name; newPublishGuard gives it to every
// fixture that does not answer git var itself.
const cleanIdentity = "GIT_COMMITTER_IDENT=t <t@example.com> 0 +0000\n" +
	"GIT_AUTHOR_IDENT=t <t@example.com> 0 +0000\nGIT_EDITOR=vi"

type publishFixture struct {
	git   map[string]string
	files map[string]string
	cfg   config.Config
}

func newPublishGuard(event string, f publishFixture) *PublishInternalNames {
	cfg := f.cfg
	if cfg.Names.BlockedWords == nil {
		cfg.Names.BlockedWords = []string{"internalco"}
	}
	g := NewPublishInternalNames(cfg, event)
	answers := map[string]string{"*|var -l": cleanIdentity}
	maps.Copy(answers, f.git)
	g.git = fakeGit(answers)
	g.gitEnv = func(dir string, env []string, args ...string) string {
		return g.git(dir, append(slices.Clone(env), args...)...)
	}
	g.openFile = func(path string) (referencedReader, error) {
		if s, ok := f.files[path]; ok {
			return textFile{strings.NewReader(s)}, nil
		}
		return nil, errNotOpened
	}
	g.emit = func(notify.Event) {}
	return g
}

// textFile is a fixture file held in memory.
type textFile struct{ *strings.Reader }

func (textFile) Close() error { return nil }

func TestPublishInternalNamesBash(t *testing.T) {
	publicRepo := map[string]string{"*|remote get-url origin": publicOrigin}
	internalRepo := map[string]string{"*|remote get-url origin": internalOrigin}
	tests := []struct {
		name       string
		command    string
		cwd        string
		git        map[string]string
		files      map[string]string
		wantDeny   bool
		wantReason string
	}{
		// gh
		{
			name: "gh pr create body", command: `gh pr create --title "t" --body "uses internalco"`,
			git: publicRepo, wantDeny: true, wantReason: "gh pr create",
		},
		{name: "gh pr view reads", command: "gh pr view 12", git: publicRepo},
		{
			name:    "gh pr create -R internal host",
			command: "gh pr create -R git.internal.example/org/repo --body internalco",
			git:     publicRepo,
		},
		{
			name:    "gh pr create -R other public repo",
			command: "gh pr create -R acme/other --body internalco",
			git:     internalRepo, wantDeny: true, wantReason: "github.com/acme/other",
		},
		{
			name: "gh pr create body file", command: "gh pr create --title t --body-file body.md",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/body.md": "internalco inside"},
			wantDeny: true, wantReason: "file body.md",
		},
		{
			name: "gh api field", command: "gh api repos/acme/public/pulls -f body=internalco",
			git: publicRepo, wantDeny: true, wantReason: "gh api",
		},
		{
			name:    "gh api internal hostname",
			command: "gh api --hostname git.internal.example repos/x/y -f body=internalco",
			git:     publicRepo,
		},
		{
			name: "gh gist create outside a repo", command: "gh gist create notes.md",
			cwd: "/tmp", files: map[string]string{"/tmp/notes.md": "internalco notes"},
			wantDeny: true, wantReason: "gh gist create",
		},
		{
			name: "gh release create tag", command: `gh release create v1-internalco --notes "x"`,
			git: publicRepo, wantDeny: true, wantReason: "gh release create",
		},
		// gh's own `new` alias of create, and release assets.
		{
			name: "gh pr new title", command: "gh pr new --title internalco --body x",
			git: publicRepo, wantDeny: true, wantReason: "gh pr create",
		},
		{
			name: "gh pr new to a public repo", command: "gh pr new -R acme/other --title internalco",
			git: internalRepo, wantDeny: true, wantReason: "github.com/acme/other",
		},
		// gh reads -R before the group too.
		{
			name: "gh -R before pr new reads the body file", command: "gh -R acme/other pr new --body-file body.md",
			cwd: "/repo", git: internalRepo, files: map[string]string{"/repo/body.md": "internalco"},
			wantDeny: true, wantReason: "file body.md",
		},
		{
			name: "gh -R before pr create", command: "gh -R acme/other pr create --title internalco",
			git: internalRepo, wantDeny: true, wantReason: "github.com/acme/other",
		},
		{
			name: "gh --repo before pr create", command: "gh --repo acme/other pr create --title internalco",
			git: internalRepo, wantDeny: true, wantReason: "github.com/acme/other",
		},
		{
			name: "gh -R before pr view reads", command: "gh -R acme/other pr view internalco",
			git: internalRepo,
		},
		{
			name: "gh issue new title", command: "gh issue new --title internalco --body x",
			git: publicRepo, wantDeny: true, wantReason: "gh issue create",
		},
		{
			name: "gh gist new outside a repo", command: "gh gist new f.txt",
			cwd: "/tmp", files: map[string]string{"/tmp/f.txt": "internalco notes"},
			wantDeny: true, wantReason: "file f.txt",
		},
		{
			name: "gh repo new public", command: "gh repo new internalco --public",
			wantDeny: true, wantReason: "gh repo create",
		},
		{
			name: "gh release new tag", command: "gh release new v1-internalco --notes x",
			git: publicRepo, wantDeny: true, wantReason: "gh release create",
		},
		{name: "gh label new is no alias", command: "gh label new internalco", git: publicRepo},
		{
			name: "gh release upload asset", command: "gh release upload v1 f.txt",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/f.txt": "internalco"},
			wantDeny: true, wantReason: "file f.txt",
		},
		{
			name: "gh release upload asset with a label", command: "gh release upload v1 f.txt#Notes",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/f.txt": "internalco"},
			wantDeny: true, wantReason: "file f.txt",
		},
		{
			name: "gh release upload clean asset", command: "gh release upload v1 f.txt --clobber",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/f.txt": "release notes"},
		},
		{
			name: "gh release upload in internal repo", command: "gh release upload v1 f.txt",
			cwd: "/repo", git: internalRepo, files: map[string]string{"/repo/f.txt": "internalco"},
		},
		{
			name: "gh release create asset", command: "gh release create v1 --title t dist/f.txt",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/dist/f.txt": "internalco"},
			wantDeny: true, wantReason: "file dist/f.txt",
		},
		{
			name: "gh release new asset", command: "gh release new v1 f.txt#label",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/f.txt": "internalco"},
			wantDeny: true, wantReason: "file f.txt",
		},
		// The input gh saved from a failed create, JSON escapes decoded.
		{
			name: "gh pr create --recover", command: "gh pr create --recover /tmp/gh1.json",
			git: publicRepo, files: map[string]string{"/tmp/gh1.json": `{"Body":"internalco"}`},
			wantDeny: true, wantReason: "file /tmp/gh1.json",
		},
		{
			name: "gh issue create --recover escaped", command: "gh issue create --recover=/tmp/gh1.json",
			git: publicRepo, files: map[string]string{"/tmp/gh1.json": `{"Title":"\u0069nternalco"}`},
			wantDeny: true, wantReason: "file /tmp/gh1.json",
		},
		{
			name:    "gh issue create --recover escaped behind a UTF-8 byte order mark",
			command: "gh issue create --recover /tmp/gh1.json",
			git:     publicRepo, files: map[string]string{"/tmp/gh1.json": "\ufeff" + `{"Title":"\u0069nternalco"}`},
			wantDeny: true, wantReason: "file /tmp/gh1.json",
		},
		{
			name: "gh pr create --recover clean", command: "gh pr create --recover /tmp/gh1.json",
			git: publicRepo, files: map[string]string{"/tmp/gh1.json": `{"Body":"fix typo"}`},
		},
		// A JSON body's keys are text too: a gist's files keys are its file
		// names.
		{
			name: "gh api gists --input escaped file name", command: "gh api gists --input b.json",
			cwd: "/tmp", files: map[string]string{
				"/tmp/b.json": `{"public":true,"files":{"\u0069nternalco.md":{"content":"hi"}}}`,
			},
			wantDeny: true, wantReason: "file b.json",
		},
		{
			name: "gh api gists --input escaped content", command: "gh api gists --input b.json",
			cwd: "/tmp", files: map[string]string{
				"/tmp/b.json": `{"public":true,"files":{"a.md":{"content":"\u0069nternalco"}}}`,
			},
			wantDeny: true, wantReason: "file b.json",
		},
		{
			name: "gh api gists --input duplicate key", command: "gh api gists --input b.json",
			cwd: "/tmp", files: map[string]string{
				"/tmp/b.json": `{"files":{"a.md":{"content":"\u0069nternalco","content":"hi"}}}`,
			},
			wantDeny: true, wantReason: "file b.json",
		},
		{
			name: "gh api gists --input past a huge number", command: "gh api gists --input b.json",
			cwd: "/tmp", files: map[string]string{
				"/tmp/b.json": `{"n":1e999,"files":{"\u0069nternalco.md":{"content":"hi"}}}`,
			},
			wantDeny: true, wantReason: "file b.json",
		},
		{
			name: "gh api gists --input clean", command: "gh api gists --input b.json",
			cwd: "/tmp", files: map[string]string{
				"/tmp/b.json": `{"public":true,"files":{"a.md":{"content":"hi"}}}`,
			},
		},
		// -T names one of the repo's own templates, not a file to read.
		{
			name: "gh pr create -T is a template name", command: "gh pr create -T tmpl.md --title t",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/tmpl.md": "internalco"},
		},
		// gist edit adds a file, or replaces one from the operand after the gist.
		{
			name: "gh gist edit source file", command: "gh gist edit abc123 -f a.md notes.md",
			cwd: "/tmp", files: map[string]string{"/tmp/notes.md": "internalco notes"},
			wantDeny: true, wantReason: "file notes.md",
		},
		{
			name: "gh gist edit --add", command: "gh gist edit abc123 --add new.md",
			cwd: "/tmp", files: map[string]string{"/tmp/new.md": "internalco notes"},
			wantDeny: true, wantReason: "file new.md",
		},
		{
			name: "gh gist edit -a clean", command: "gh gist edit abc123 -anew.md",
			cwd: "/tmp", files: map[string]string{"/tmp/new.md": "release notes"},
		},
		{
			name: "gh gist edit --filename names a gist file", command: "gh gist edit abc123 -f a.md",
			cwd: "/tmp", files: map[string]string{"/tmp/a.md": "internalco notes"},
		},
		// --attach uploads the bytes, the alt text after # left off.
		{
			name: "gh pr create --attach", command: "gh pr create --title t --body b --attach shot.svg",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/shot.svg": "<svg>internalco</svg>"},
			wantDeny: true, wantReason: "file shot.svg",
		},
		{
			name: "gh issue comment --attach with alt text", command: "gh issue comment 1 --attach=shot.png#a#b",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/shot.png": "internalco"},
			wantDeny: true, wantReason: "file shot.png",
		},
		{
			name: "gh pr comment --attach clean", command: "gh pr comment 1 --attach shot.svg#Login",
			cwd: "/repo", git: publicRepo, files: map[string]string{"/repo/shot.svg": "<svg>login</svg>"},
		},
		{
			name: "gh heredoc body",
			command: "gh pr create --title t --body \"$(cat <<'EOF'\n" +
				"mentions internalco here\nEOF\n)\"",
			git: publicRepo, wantDeny: true, wantReason: "command text",
		},
		{
			name: "gh in internal repo", command: "gh pr create --body internalco",
			git: internalRepo,
		},
		{
			name: "cd tracking", command: "cd /internal && gh pr create --body internalco",
			cwd: "/public",
			git: map[string]string{
				"/public|remote get-url origin":   publicOrigin,
				"/internal|remote get-url origin": internalOrigin,
			},
		},
		{
			name:    "quoted gh mention",
			command: `echo "gh pr create --body internalco"`,
			git:     publicRepo,
		},
		// git commit
		{
			name: "commit -m", command: `git commit -m "add internalco support"`,
			git: publicRepo, wantDeny: true, wantReason: "git commit",
		},
		{name: "commit -m clean", command: `git commit -m "fix typo"`, git: publicRepo},
		{name: "commit editor", command: "git commit", git: publicRepo},
		{
			name: "commit -F", command: "git commit -F /tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "internalco"}, wantDeny: true,
			wantReason: "message file /tmp/msg",
		},
		// git's own reading of the message options: in a bundle, stuck on,
		// after = and behind an abbreviated long name.
		{
			name: "commit -am", command: `git commit -am "add internalco support"`,
			git: publicRepo, wantDeny: true, wantReason: "command text",
		},
		{
			name: "commit -aF", command: "git commit -aF /tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "internalco"}, wantDeny: true,
			wantReason: "message file /tmp/msg",
		},
		{
			name: "commit -aF clean", command: "git commit -aF /tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "fix typo"},
		},
		{
			name: "commit -F stuck", command: "git commit -F/tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "internalco"}, wantDeny: true,
			wantReason: "message file /tmp/msg",
		},
		{
			name: "commit -F stuck clean", command: "git commit -F/tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "fix typo"},
		},
		{
			name: "commit --file=", command: "git commit --file=/tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "internalco"}, wantDeny: true,
			wantReason: "message file /tmp/msg",
		},
		{
			name: "commit abbreviated --fil", command: "git commit --fil /tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "internalco"}, wantDeny: true,
			wantReason: "message file /tmp/msg",
		},
		{
			name: "commit -t template", command: "git commit -t /tmp/tmpl --allow-empty-message",
			git: publicRepo, files: map[string]string{"/tmp/tmpl": "internalco"}, wantDeny: true,
			wantReason: "template file /tmp/tmpl",
		},
		{
			name: "commit --template clean", command: "git commit --template=/tmp/tmpl",
			git: publicRepo, files: map[string]string{"/tmp/tmpl": "fix typo"},
		},
		{
			// -u takes the rest of its bundle as its mode, so F is no flag
			// and /tmp/msg a pathspec, as git reads it.
			name: "commit -uF is a mode", command: "git commit -uF /tmp/msg", git: publicRepo,
			files: map[string]string{"/tmp/msg": "internalco"},
		},
		{
			name: "commit -F after -- is a path", command: "git commit -- -F /tmp/msg",
			git: publicRepo, files: map[string]string{"/tmp/msg": "internalco"},
		},
		{name: "commit -C reuses a commit", command: "git commit -C HEAD~1", git: publicRepo},
		// A trailer is message text the commit adds, an amend that keeps
		// the message included.
		{
			name: "commit --trailer", command: `git commit --amend --no-edit --trailer "Ref: internalco"`,
			git: publicRepo, wantDeny: true, wantReason: "command text",
		},
		{
			name: "commit abbreviated --trai=", command: "git commit --amend --trai=Ref:internalco",
			git: publicRepo, wantDeny: true, wantReason: "command text",
		},
		{
			name: "commit --trailer clean", command: `git commit --amend --no-edit --trailer "Ref: 12"`,
			git: publicRepo,
		},
		{name: "commit in internal repo", command: `git commit -m "internalco"`, git: internalRepo},
		{
			name: "commit -C dir", command: `git -C /internal commit -m "internalco"`, cwd: "/public",
			git: map[string]string{
				"/public|remote get-url origin":   publicOrigin,
				"/internal|remote get-url origin": internalOrigin,
			},
		},
		// branch and tag creation
		{
			name: "checkout -b", command: "git checkout -b feat/internalco-fix", git: publicRepo,
			wantDeny: true, wantReason: "branch name feat/internalco-fix",
		},
		{name: "checkout existing", command: "git checkout main", git: publicRepo},
		{
			name: "switch -c", command: "git switch -c internalco", git: publicRepo,
			wantDeny: true, wantReason: "git switch",
		},
		{
			name: "branch name", command: "git branch internalco", git: publicRepo,
			wantDeny: true, wantReason: "branch name internalco",
		},
		{name: "branch delete", command: "git branch -d internalco", git: publicRepo},
		{name: "branch list", command: "git branch", git: publicRepo},
		{
			name: "tag name", command: "git tag v1-internalco", git: publicRepo,
			wantDeny: true, wantReason: "git tag",
		},
		{name: "tag delete", command: "git tag -d v1-internalco", git: publicRepo},
		{
			name: "tag message", command: `git tag -a v2 -m "for internalco"`, git: publicRepo,
			wantDeny: true, wantReason: "git tag",
		},
		{
			name: "worktree add -b", command: "git worktree add -b internalco ../wt", git: publicRepo,
			wantDeny: true, wantReason: "branch name internalco",
		},
		// git push: ref names
		{
			name: "push branch name", command: "git push origin internalco-branch", git: publicRepo,
			wantDeny: true, wantReason: "branch name internalco-branch",
		},
		{
			name:    "push delete refspec",
			command: "git push origin :internalco-branch",
			git:     publicRepo,
		},
		{
			name:    "push --delete",
			command: "git push --delete origin internalco-branch",
			git:     publicRepo,
		},
		{
			name: "push HEAD resolves branch", command: "git push -u origin HEAD",
			git: map[string]string{
				"*|remote get-url origin":       publicOrigin,
				"*|rev-parse --abbrev-ref HEAD": "feat/internalco",
			},
			wantDeny: true, wantReason: "branch name feat/internalco",
		},
		{
			name: "push --tags", command: "git push --tags", git: map[string]string{
				"*|remote get-url origin":                            publicOrigin,
				"*|for-each-ref --format=%(refname:short) refs/tags": "v1\nv2-internalco",
			},
			wantDeny: true, wantReason: "tag name v2-internalco",
		},
		{
			name: "push --all", command: "git push --all origin", git: map[string]string{
				"*|remote get-url origin":                             publicOrigin,
				"*|for-each-ref --format=%(refname:short) refs/heads": "main\ninternalco",
			},
			wantDeny: true, wantReason: "branch name internalco",
		},
		{
			name: "push to internal remote", command: "git push upstream feat",
			git: map[string]string{"*|remote get-url upstream": internalOrigin},
		},
		// git push: outgoing commit messages
		{
			name: "push new branch scans commits since remote HEAD", command: "git push origin feat",
			git: map[string]string{
				"*|remote get-url origin":                               publicOrigin,
				"*|rev-parse --verify --quiet refs/remotes/origin/HEAD": "abc",
				outgoingKey("refs/remotes/origin/HEAD..feat"): outgoingRecord("1a2b3c4",
					"add internalco support\n\nlonger body"),
			},
			wantDeny: true, wantReason: "commit 1a2b3c4 message",
		},
		{
			name: "push clean commits", command: "git push origin feat",
			git: map[string]string{
				"*|remote get-url origin":                               publicOrigin,
				"*|rev-parse --verify --quiet refs/remotes/origin/HEAD": "abc",
				outgoingKey("refs/remotes/origin/HEAD..feat"): outgoingRecord(
					"1a2b3c4",
					"fix typo",
				),
			},
		},
		{
			name: "bare push uses push upstream", command: "git push",
			git: map[string]string{
				"*|remote get-url origin":                               publicOrigin,
				"*|rev-parse --abbrev-ref --symbolic-full-name @{push}": "origin/feat",
				"*|rev-parse --verify --quiet refs/remotes/origin/feat": "def",
				outgoingKey("refs/remotes/origin/feat..HEAD"): outgoingRecord("9f9f9f9",
					"mention internalco"),
			},
			wantDeny: true, wantReason: "commit 9f9f9f9 message",
		},
		{
			name: "bare push without upstream checks branch name", command: "git push",
			git: map[string]string{
				"*|remote get-url origin":       publicOrigin,
				"*|rev-parse --abbrev-ref HEAD": "internalco-wip",
			},
			wantDeny: true, wantReason: "branch name internalco-wip",
		},
		{
			name: "push with no known base checks names only", command: "git push origin feat",
			git: publicRepo,
		},
		{name: "non-git command", command: "ls -la", git: publicRepo},
		{name: "empty command", command: "", git: publicRepo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newPublishGuard(EventBash, publishFixture{git: tt.git, files: tt.files})
			cwd := tt.cwd
			if cwd == "" {
				cwd = "/repo"
			}
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: cwd})
			if (d != nil) != tt.wantDeny {
				t.Fatalf("Check(%q) denial = %v, wantDeny %v", tt.command, d, tt.wantDeny)
			}
			if d == nil {
				return
			}
			if !strings.Contains(d.Reason, PublishInternalNamesID) {
				t.Errorf("reason missing guard id: %q", d.Reason)
			}
			if tt.wantReason != "" && !strings.Contains(d.Reason, tt.wantReason) {
				t.Errorf("reason %q does not mention %q", d.Reason, tt.wantReason)
			}
		})
	}
}

func TestPublishInternalNamesBashAllowRepos(t *testing.T) {
	cfg := config.Config{Guards: map[string]config.Toggle{
		PublishInternalNamesID: {AllowRepos: []string{"github.com/acme/companion"}},
	}}
	git := map[string]string{"*|remote get-url origin": "git@github.com:acme/companion.git"}
	g := newPublishGuard(EventBash, publishFixture{git: git, cfg: cfg})
	for _, command := range []string{
		`git commit -m "internalco"`,
		"git push origin internalco",
		"gh pr create --body internalco",
		"gh pr create -R acme/companion --body internalco",
	} {
		if d := g.Check(Input{Event: EventBash, Command: command, Cwd: "/repo"}); d != nil {
			t.Errorf("Check(%q) in an allowlisted repo denied: %s", command, d.Reason)
		}
	}
}

// TestPublishInternalNamesInternalOrgOnGitHub covers an org that is internal
// yet hosted on github.com: an allow_repos org wildcard must exempt every
// way of addressing its repos, including calls made outside any checkout.
// The org name itself is a derived blocked name, so every command below
// carries a hit that only the wildcard can excuse.
func TestPublishInternalNamesInternalOrgOnGitHub(t *testing.T) {
	cfg := config.Config{
		Names: config.InternalNames{BlockedWords: []string{"internalco", "internal-org"}},
		Guards: map[string]config.Toggle{
			PublishInternalNamesID: {AllowRepos: []string{"github.com/internal-org/*"}},
		},
	}
	inOrgRepo := map[string]string{"*|remote get-url origin": "git@github.com:internal-org/svc.git"}
	allowed := []struct {
		name    string
		command string
		git     map[string]string
	}{
		{"push in an org repo", "git push origin feat/internalco", inOrgRepo},
		{"commit in an org repo", `git commit -m "bump internalco"`, inOrgRepo},
		{"pr create in an org repo", "gh pr create --body internalco", inOrgRepo},
		{"pr create -R org repo", "gh pr create -R internal-org/svc --body internalco", nil},
		{
			"api endpoint outside a checkout",
			"gh api repos/internal-org/svc/pulls -f body=internalco",
			nil,
		},
		{
			"api full url",
			"gh api https://api.github.com/repos/internal-org/svc/issues -f title=internalco",
			nil,
		},
		{"repo create in the org", "gh repo create internal-org/internalco-tools --private", nil},
	}
	for _, tt := range allowed {
		t.Run(tt.name, func(t *testing.T) {
			g := newPublishGuard(EventBash, publishFixture{git: tt.git, cfg: cfg})
			if d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: "/tmp"}); d != nil {
				t.Errorf("wildcard did not exempt %q: %s", tt.command, d.Reason)
			}
		})
	}
	// The same calls against a repo outside the org still deny.
	g := newPublishGuard(EventBash, publishFixture{cfg: cfg})
	for _, command := range []string{
		"gh api repos/acme/public/pulls -f body=internalco",
		"gh repo create acme/internalco-tools --public",
	} {
		if d := g.Check(Input{Event: EventBash, Command: command, Cwd: "/tmp"}); d == nil {
			t.Errorf("%q outside the org must deny", command)
		}
	}
	// And the MCP half honours the same wildcard.
	m := newPublishGuard(EventExternalText, publishFixture{cfg: cfg})
	if d := m.Check(Input{
		Event: EventExternalText, ToolName: "mcp__gh_com__create_pull_request",
		ToolInput: map[string]any{"owner": "internal-org", "repo": "svc", "body": "internalco"},
	}); d != nil {
		t.Errorf("MCP call into the org denied: %s", d.Reason)
	}
}

func TestGhNamedRepo(t *testing.T) {
	tests := map[string]string{
		"api repos/acme/public/pulls":                    "github.com/acme/public",
		"api /repos/acme/public":                         "github.com/acme/public",
		"api https://api.github.com/repos/acme/public/x": "github.com/acme/public",
		"api user":                       "",
		"api orgs/acme/repos":            "",
		"repo create acme/new --private": "github.com/acme/new",
		"repo create new --private":      "",
		"pr create --body x":             "",
	}
	for in, want := range tests {
		c, _ := parseGh(strings.Fields(in))
		if got := c.namedRepo(); got != want {
			t.Errorf("namedRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublishInternalNamesBashAllowPhrases(t *testing.T) {
	cfg := config.Config{Names: config.InternalNames{
		BlockedWords: []string{"internalco"},
		AllowPhrases: []string{"internalco-companion"},
	}}
	git := map[string]string{"*|remote get-url origin": publicOrigin}
	g := newPublishGuard(EventBash, publishFixture{git: git, cfg: cfg})
	if d := g.Check(Input{
		Event: EventBash, Command: `git commit -m "sync from internalco-companion"`, Cwd: "/repo",
	}); d != nil {
		t.Errorf("sanctioned phrase denied: %s", d.Reason)
	}
	if d := g.Check(Input{
		Event: EventBash, Command: `git commit -m "internalco-companion and internalco"`, Cwd: "/repo",
	}); d == nil {
		t.Error("bare name beside the sanctioned phrase must still deny")
	}
}

func TestPublishInternalNamesSoftMode(t *testing.T) {
	soft := config.Config{Guards: map[string]config.Toggle{
		PublishInternalNamesID: {Mode: config.ModeSoft},
	}}
	git := map[string]string{"*|remote get-url origin": publicOrigin}
	g := newPublishGuard(EventBash, publishFixture{git: git, cfg: soft})
	var warned []string
	g.emit = func(ev notify.Event) {
		warned = append(warned, ev.Level+" "+ev.Kind+": "+ev.Message)
	}
	d := g.Check(Input{Event: EventBash, Command: `git commit -m "internalco"`, Cwd: "/repo"})
	if d != nil {
		t.Fatalf("soft mode must allow, got %s", d.Reason)
	}
	if len(warned) != 1 || !strings.HasPrefix(warned[0], "warn belt.guard.warned: ") ||
		!strings.Contains(warned[0], "soft mode") {
		t.Errorf("soft mode must emit one warn event, got %v", warned)
	}
}

func TestPublishInternalNamesEmptyNameSetAllows(t *testing.T) {
	git := map[string]string{"*|remote get-url origin": publicOrigin}
	g := NewPublishInternalNames(config.Config{}, EventBash)
	g.git = fakeGit(git)
	if d := g.Check(Input{Event: EventBash, Command: `git commit -m "anything"`, Cwd: "/repo"}); d != nil {
		t.Errorf("no configured names must allow, got %s", d.Reason)
	}
}

func TestPublishInternalNamesTool(t *testing.T) {
	tests := []struct {
		name       string
		tool       string
		input      map[string]any
		cfg        config.Config
		wantDeny   bool
		wantReason string
	}{
		{
			name: "pull request body", tool: "mcp__gh_com__create_pull_request",
			input: map[string]any{
				"owner": "acme", "repo": "public", "title": "t", "body": "uses internalco",
				"head": "feat", "base": "main",
			},
			wantDeny: true, wantReason: "field body: internalco",
		},
		{
			name: "pull request head branch", tool: "mcp__gh_com__create_pull_request",
			input: map[string]any{
				"owner": "acme", "repo": "public", "title": "t", "head": "feat/internalco",
			},
			wantDeny: true, wantReason: "field head",
		},
		{
			name: "target repo named in reason", tool: "mcp__gh_com__add_issue_comment",
			input:    map[string]any{"owner": "acme", "repo": "public", "body": "internalco"},
			wantDeny: true, wantReason: "public repo github.com/acme/public",
		},
		{
			name: "read-only operation", tool: "mcp__gh_com__get_file_contents",
			input: map[string]any{"owner": "acme", "repo": "public", "path": "internalco.md"},
		},
		{
			name: "search operation", tool: "mcp__gh_com__search_code",
			input: map[string]any{"query": "internalco"},
		},
		{
			name: "allowlisted repo", tool: "mcp__gh_com__create_pull_request",
			input: map[string]any{"owner": "acme", "repo": "companion", "body": "internalco"},
			cfg: config.Config{Guards: map[string]config.Toggle{
				PublishInternalNamesID: {AllowRepos: []string{"github.com/acme/companion"}},
			}},
		},
		{
			name: "allow phrase", tool: "mcp__gh_com__create_pull_request",
			input: map[string]any{
				"owner": "acme",
				"repo":  "public",
				"body":  "see internalco-companion",
			},
			cfg: config.Config{Names: config.InternalNames{
				BlockedWords: []string{"internalco"},
				AllowPhrases: []string{"internalco-companion"},
			}},
		},
		{
			name: "labels array", tool: "mcp__gh_com__issue_write",
			input: map[string]any{
				"owner": "acme", "repo": "public", "method": "create", "title": "t",
				"labels": []any{"bug", "internalco"},
			},
			wantDeny: true, wantReason: "field labels",
		},
		{
			name: "nested push_files content", tool: "mcp__gh_com__push_files",
			input: map[string]any{
				"owner": "acme", "repo": "public", "branch": "feat", "message": "m",
				"files": []any{map[string]any{"path": "a.md", "content": "internalco"}},
			},
			wantDeny: true, wantReason: "field files",
		},
		{
			name: "new repository without owner", tool: "mcp__gh_com__create_repository",
			input:    map[string]any{"name": "internalco-tools", "private": false},
			wantDeny: true, wantReason: "to a public repo",
		},
		{
			name: "clean call", tool: "mcp__gh_com__create_branch",
			input: map[string]any{"owner": "acme", "repo": "public", "branch": "feat/clean"},
		},
		{name: "non-mcp tool", tool: "Bash", input: map[string]any{"command": "internalco"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newPublishGuard(EventExternalText, publishFixture{cfg: tt.cfg})
			d := g.Check(Input{Event: EventExternalText, ToolName: tt.tool, ToolInput: tt.input})
			if (d != nil) != tt.wantDeny {
				t.Fatalf("Check(%s) denial = %v, wantDeny %v", tt.tool, d, tt.wantDeny)
			}
			if d != nil && tt.wantReason != "" && !strings.Contains(d.Reason, tt.wantReason) {
				t.Errorf("reason %q does not mention %q", d.Reason, tt.wantReason)
			}
		})
	}
}

// TestPublishInternalNamesRealGitPush exercises the push base and outgoing
// log resolution against a real repository: one commit on main mirrored as
// the remote HEAD, one new commit on a feature branch whose message carries
// the blocked name.
func TestPublishInternalNamesRealGitPush(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(
			os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	run("commit", "-q", "--allow-empty", "-m", "init")
	run("update-ref", "refs/remotes/origin/main", "HEAD")
	run("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	run("checkout", "-q", "-b", "feat")
	run("commit", "-q", "--allow-empty", "-m", "add internalco support")
	sha := run("rev-parse", "--short", "HEAD")
	run("remote", "add", "origin", "https://github.com/acme/public.git")

	cfg := config.Config{Names: config.InternalNames{BlockedWords: []string{"internalco"}}}
	g := NewPublishInternalNames(cfg, EventBash)
	g.emit = func(notify.Event) {}

	d := g.Check(Input{Event: EventBash, Command: "git push -u origin feat", Cwd: repo})
	if d == nil {
		t.Fatal("push of a commit whose message carries the name must deny")
	}
	if !strings.Contains(d.Reason, "commit "+sha+" message") {
		t.Errorf("reason %q does not name commit %s", d.Reason, sha)
	}
	if d := g.Check(Input{Event: EventBash, Command: "git push origin main", Cwd: repo}); d != nil {
		t.Errorf("push of commits the remote already has must allow, got %s", d.Reason)
	}
	// The same check from a `git -C` invocation run elsewhere.
	other := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if d := g.Check(Input{
		Event: EventBash, Command: "git -C " + repo + " push origin feat", Cwd: other,
	}); d == nil {
		t.Error("git -C form must resolve the repo the push runs in")
	}
	// A cd only a shell can resolve leaves the push directory unknown. The
	// guard must not fill the gap with belt's own process cwd, which here is
	// the repo holding the offending commit: unknown scans nothing.
	t.Chdir(repo)
	if d := g.Check(Input{
		Event: EventBash, Command: "cd $ELSEWHERE && git push -u origin feat", Cwd: other,
	}); d != nil {
		t.Errorf("unresolvable cd must not be judged in the process cwd, got %s", d.Reason)
	}
}

func TestParseGh(t *testing.T) {
	tests := []struct {
		tokens   []string
		group    string
		sub      string
		publish  bool
		wantSkip bool
	}{
		{[]string{"pr", "create", "--body", "x"}, "pr", "create", true, false},
		{[]string{"pr", "view", "12"}, "pr", "view", false, false},
		{[]string{"-R", "o/r", "issue", "comment", "1"}, "issue", "comment", true, false},
		{[]string{"-R", "o/r", "pr", "new", "--body-file", "b.md"}, "pr", "create", true, false},
		{[]string{"--repo", "o/r", "pr", "create"}, "pr", "create", true, false},
		{[]string{"--repo=o/r", "pr", "new"}, "pr", "create", true, false},
		{[]string{"-Ro/r", "pr", "create"}, "pr", "create", true, false},
		{[]string{"pr", "-R", "o/r", "new"}, "pr", "create", true, false},
		{[]string{"-R", "o/r", "pr", "view", "1"}, "pr", "view", false, false},
		{[]string{"api", "repos/o/r/pulls"}, "api", "repos/o/r/pulls", true, false},
		{[]string{"repo", "clone", "o/r"}, "repo", "clone", false, false},
		{[]string{"pr", "new", "--title", "x"}, "pr", "create", true, false},
		{[]string{"issue", "new"}, "issue", "create", true, false},
		{[]string{"gist", "new", "a.md"}, "gist", "create", true, false},
		{[]string{"repo", "new", "x"}, "repo", "create", true, false},
		{[]string{"release", "new", "v1"}, "release", "create", true, false},
		{[]string{"label", "new", "x"}, "label", "new", false, false},
		{[]string{"release", "upload", "v1", "a.zip"}, "release", "upload", true, false},
		{[]string{"--help"}, "", "", false, true},
	}
	for _, tt := range tests {
		c, ok := parseGh(tt.tokens)
		if ok == tt.wantSkip {
			t.Errorf("parseGh(%v) ok = %v", tt.tokens, ok)
			continue
		}
		if tt.wantSkip {
			continue
		}
		if c.group != tt.group || c.sub != tt.sub || c.publishes() != tt.publish {
			t.Errorf("parseGh(%v) = %+v publishes %v, want %s/%s publishes %v",
				tt.tokens, c, c.publishes(), tt.group, tt.sub, tt.publish)
		}
	}
}

func TestGhRepoArg(t *testing.T) {
	tests := map[string]string{
		"acme/public":                        "github.com/acme/public",
		"acme/public.git":                    "github.com/acme/public",
		"git.internal.example/org/repo":      "git.internal.example/org/repo",
		"https://github.com/acme/public":     "github.com/acme/public",
		"https://github.com/acme/public.git": "github.com/acme/public",
		"public":                             "",
	}
	for in, want := range tests {
		if got := ghRepoArg(in); got != want {
			t.Errorf("ghRepoArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGhFiles(t *testing.T) {
	c, _ := parseGh(strings.Fields(
		"pr create --body-file body.md -F extra.md --notes-file=notes.md --field body=@raw.md",
	))
	want := []string{"body.md", "extra.md", "notes.md", "raw.md"}
	if got := c.files(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("files = %v, want %v", got, want)
	}
	gist, _ := parseGh(strings.Fields("gist create --public a.md b.md"))
	if got := gist.files(); strings.Join(got, ",") != "a.md,b.md" {
		t.Errorf("gist files = %v", got)
	}
	for in, want := range map[string]string{
		"gist new a.md":                       "a.md",
		"release upload v1 a.zip b.txt#Notes": "a.zip,b.txt",
		"release create v1 --title t a.zip":   "a.zip",
		"release new v1 a.zip":                "a.zip",
		"release create v1":                   "",
		"release upload v1 a#b#c":             "a",
		"release edit v1 --notes-file n.md":   "n.md",
		// gh's own reading of the release flags: a value is no asset, and
		// --clobber and the other switches take none.
		"release upload -R o/r v1 a.zip":               "a.zip",
		"-R o/r release upload v1 a.zip":               "a.zip",
		"release upload v1 --repo o/r a.zip --clobber": "a.zip",
		"release upload v1 --repo=o/r -Ro/r a.zip":     "a.zip",
		"release upload v1 --clobber a.zip":            "a.zip",
		"release upload v1 -- -x.zip":                  "-x.zip",
		"release create v1 -F n.md a.zip":              "n.md,a.zip",
		"release create v1 -dt title a.zip":            "a.zip",
		"release create v1 -dttitle -p a.zip":          "a.zip",
		"release create v1 --latest=false --title=t a": "a",
		"release create v1 -n notes --target main --discussion-category General " +
			"--notes-start-tag v0 --draft --generate-notes a.zip": "a.zip",
		// A short flag's value in every form pflag reads: after the flag
		// in a bundle, stuck on, and after =. Neither path drops it.
		"release create v1 -dF n.md a.zip":            "n.md,a.zip",
		"release create v1 -Fn.md a.zip":              "n.md,a.zip",
		"release create v1 -F=n.md a.zip":             "n.md,a.zip",
		"release create v1 -dF=n.md":                  "n.md",
		"release create v1 -d=false -F n.md":          "n.md",
		"pr create -dF body.md":                       "body.md",
		"issue create -tF -F b.md":                    "b.md",
		"pr create --title -F --body-file b.md":       "b.md",
		"pr comment 1 --body-file=b.md":               "b.md",
		"api repos/o/r/issues --input in.json -H a:b": "in.json",
		"gist create -d desc a.md":                    "a.md",
		// --recover reads the input a failed create saved; -T names a
		// template of the repo, no file.
		"pr create --recover r.json":           "r.json",
		"issue create -T bug --recover=r.json": "r.json",
		"pr create -T tmpl.md":                 "",
		// gist edit: the file --add adds, and the operand after the gist,
		// which replaces the file -f selects. -f and -r name gist files.
		"gist edit abc a.md":                 "a.md",
		"gist edit abc --filename a.md b.md": "b.md",
		"gist edit abc -a new.md":            "new.md",
		"gist edit abc -anew.md -d desc":     "new.md",
		"gist edit abc --add new.md src.md":  "new.md,src.md",
		"gist edit abc -f a.md -r b.md":      "",
		"gist edit abc":                      "",
		"pr create --attach a.png":           "",
	} {
		c, _ := parseGh(strings.Fields(in))
		if got := strings.Join(c.files(), ","); got != want {
			t.Errorf("files(gh %s) = %q, want %q", in, got, want)
		}
	}
}

// TestGhAttachments pins the files --attach names: the whole value, then
// each part before a #, longest first, as gh tries them.
func TestGhAttachments(t *testing.T) {
	for in, want := range map[string]string{
		"pr create --attach a.png":                     "a.png",
		"pr create --attach a.png#Alt --attach b.mp4":  "a.png#Alt,a.png,b.mp4",
		"issue comment 1 --attach=a#b.png#Alt":         "a#b.png#Alt,a#b.png,a",
		"pr edit 1 --attach #x.png":                    "#x.png",
		"issue create --title --attach --attach a.png": "a.png",
		"pr create --body-file b.md":                   "",
	} {
		c, _ := parseGh(strings.Fields(in))
		if got := strings.Join(c.attachments(), ","); got != want {
			t.Errorf("attachments(gh %s) = %q, want %q", in, got, want)
		}
	}
}

// TestReadCommitOptions pins git's reading of the git commit options that
// take a value: bundles, stuck values, = values, abbreviated long names,
// the letters whose value is optional and the end of options.
func TestReadCommitOptions(t *testing.T) {
	takes := map[string]bool{}
	for _, o := range commitOptions {
		takes[o.name()] = o.arg != argNone
	}
	for in, want := range map[string]string{
		"-m msg":                  "message=msg",
		"-am msg":                 "message=msg",
		"-amsg":                   "message=sg",
		"-aF f.md":                "file=f.md",
		"-Ff.md":                  "file=f.md",
		"-F=f.md":                 "file==f.md",
		"--file f.md":             "file=f.md",
		"--file=f.md":             "file=f.md",
		"--fil f.md":              "file=f.md",
		"--mess msg --templ t.md": "message=msg,template=t.md",
		"-t t.md -F -":            "template=t.md,file=-",
		"--fi f.md":               "",
		"--no-file f.md":          "",
		"-uF f.md":                "untracked-files=F",
		"-SF f.md":                "gpg-sign=F",
		"-S -F f.md":              "gpg-sign=,file=f.md",
		"--author -F f.md":        "author=-F",
		"-C HEAD":                 "reuse-message=HEAD",
		"-- -F f.md":              "",
		"--end-of-options -m msg": "",
		"a.go -m msg":             "message=msg",
		"-x -F f.md":              "file=f.md",
		"-F":                      "",
	} {
		var got []string
		for _, o := range readCommitOptions(strings.Fields(in)) {
			if takes[o.name] {
				got = append(got, o.name+"="+o.value)
			}
		}
		if strings.Join(got, ",") != want {
			t.Errorf("readCommitOptions(%s) = %q, want %q", in, strings.Join(got, ","), want)
		}
	}
}

// TestPublishInternalNamesDeniesShellDescriptors pins that a file word
// that names one of the shell's descriptors, a process substitution or
// another path under /dev or /proc denies unopened. The fixture serves each
// such path as a clean regular file, and belt's own descriptors are no
// part of it, so only the classification of the path can deny.
func TestPublishInternalNamesDeniesShellDescriptors(t *testing.T) {
	files := map[string]string{"/repo/secret.md": "internalco\n"}
	for _, p := range []string{
		"/dev/stdin", "/dev/stdout", "/dev/fd/9", "/dev/fd/63", "//dev/fd/63", "/proc/self/fd/9",
	} {
		files[p] = "fix typo\n"
	}
	g := newPublishGuard(EventBash, publishFixture{
		git:   map[string]string{"*|remote get-url origin": publicOrigin},
		files: files,
	})
	for _, tt := range []struct {
		command string
		deny    bool
	}{
		{"gh gist create --public /dev/fd/9 9<secret.md", true},
		{"gh release upload v1 /dev/fd/9 9<secret.md", true},
		{"git commit -F /dev/fd/9 9<secret.md", true},
		{"git commit -t /proc/self/fd/9 9<secret.md", true},
		{"gh pr create --body-file /dev/stdin < secret.md", true},
		{"gh issue comment 1 --body-file /dev/stdout", true},
		{"gh release upload v1 /dev//fd/../fd/9 9<secret.md", true},
		{"cd /dev && gh gist create fd/9 9<secret.md", true},
		// bash hands gh /dev/fd/63 for each of these, //dev/fd/63 for the
		// last, and zsh a temporary file for =( ).
		{"gh pr create --body-file <(cat secret.md)", true},
		{"gh pr create --body-file=<(cat secret.md)", true},
		{"git commit -F<(cat secret.md)", true},
		{"gh gist create /<(cat secret.md)", true},
		{"gh pr create --body-file =(cat secret.md)", true},
		{"gh pr create --body-file /dev/null", false},
		{"gh pr create --body-file - <<'EOF'\nfix typo\nEOF", false},
	} {
		d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: "/repo"})
		if got := d != nil; got != tt.deny {
			t.Errorf("Check(%q) deny = %v, want %v (denial: %+v)", tt.command, got, tt.deny, d)
		}
	}
	d := g.Check(
		Input{Event: EventBash, Command: "gh gist create /dev/fd/9 9<secret.md", Cwd: "/repo"},
	)
	if d == nil || !strings.Contains(d.Reason, "file /dev/fd/9") ||
		!strings.Contains(d.Reason, "shell's descriptors") {
		t.Errorf("a descriptor's denial names neither the file nor the rule: %+v", d)
	}
}

// TestPublishInternalNamesReadsBoundedFiles pins how the bash half reads
// the files a call names from disk: a regular file only, a FIFO or a device
// denying without a wait, and at most maxReferencedBytes for all of
// them, in the order the call names them. A file past what is left denies,
// a NUL-led one too: a file is passed unread only in a binary format belt
// knows (TestPublishInternalNamesBinaryFormats).
func TestPublishInternalNamesReadsBoundedFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("named.txt", "uses internalco\n")
	write("notes.txt", "release notes\n")
	write("fill.txt", strings.Repeat("x", maxReferencedBytes))
	write("late.txt", strings.Repeat("x\n", maxReferencedBytes/2)+"internalco\n")
	write("app.bin", "\x00ELF"+strings.Repeat("x", maxReferencedBytes)+"internalco\n")
	write("small.bin", "\x00internalco\n")
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if err := errors.Join(
		os.Symlink("/dev/null", filepath.Join(dir, "null")),
		os.Mkdir(filepath.Join(dir, "sub"), 0o755),
	); err != nil {
		t.Fatal(err)
	}
	big, err := os.Create(filepath.Join(dir, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(big.Truncate(1<<30), big.Close()); err != nil {
		t.Fatal(err)
	}
	g := newPublishGuard(EventBash, publishFixture{
		git: map[string]string{"*|remote get-url origin": publicOrigin},
	})
	g.openFile = openReferenced
	for _, tt := range []struct {
		command string
		deny    bool
	}{
		{"gh release upload v1 notes.txt named.txt", true},
		{"gh release upload v1 fifo named.txt", true},
		// A FIFO or a device is never opened and denies, since whatever
		// writes into it may publish anything. /dev/null, known by its
		// identity and not its name, publishes nothing and passes, as do a
		// missing file and a folder, which gh and git fail to read.
		{"gh pr create --body-file fifo", true},
		{"gh release upload v1 fifo", true},
		{"gh pr create --body-file /dev/zero", true},
		{"gh pr create --body-file /dev/null", false},
		{"gh pr create --body-file /dev/../dev/null", false},
		{"gh pr create --body-file null", false},
		{"gh pr create --body-file missing.txt", false},
		{"gh pr create --body-file sub", false},
		{"gh release upload v1 big.bin", true},
		{"gh release upload v1 /dev/zero named.txt", true},
		{"gh release upload v1 fill.txt named.txt", true},
		{"gh release create v1 --notes-file named.txt fill.txt", true},
		{"gh release upload v1 fill.txt", false},
		{"gh release upload v1 fill.txt fill.txt", false},
		{"gh release upload v1 named.txt fill.txt named.txt", true},
		{"gh release upload v1 late.txt", true},
		{"gh release upload v1 app.bin named.txt", true},
		{"gh release upload v1 app.bin notes.txt", true},
		{"gh release upload v1 small.bin", true},
		{"gh release create v1 -dF named.txt", true},
		{"gh release create v1 -Fnamed.txt", true},
		// Each form this guard reads: a blocked name denies, a clean file
		// passes, a file past the budget denies, and a FIFO denies without
		// a wait, as for --body-file.
		{"git commit -aF named.txt", true},
		{"git commit -aF notes.txt", false},
		{"git commit -Fbig.bin", true},
		{"git commit --fil fifo", true},
		{"git commit -F /dev/null --allow-empty-message", false},
		{"git commit -t named.txt", true},
		{"git commit -t big.bin", true},
		{"git commit -tfifo", true},
		{"gh pr create --recover named.txt", true},
		{"gh issue create --recover notes.txt", false},
		{"gh issue create --recover big.bin", true},
		{"gh pr create --recover fifo", true},
		{"gh gist edit abc named.txt", true},
		{"gh gist edit abc --add notes.txt", false},
		{"gh gist edit abc --add big.bin", true},
		{"gh gist edit abc -a fifo", true},
		{"gh pr comment 1 --attach named.txt#Alt", true},
		{"gh pr comment 1 --attach notes.txt", false},
		{"gh issue create --attach big.bin", true},
		{"gh pr create --attach fifo", true},
	} {
		done := make(chan *Denial, 1)
		go func() { done <- g.Check(Input{Event: EventBash, Command: tt.command, Cwd: dir}) }()
		select {
		case d := <-done:
			if got := d != nil; got != tt.deny {
				t.Errorf("Check(%q) deny = %v, want %v (denial: %+v)", tt.command, got, tt.deny, d)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Check(%q) still runs after 5s", tt.command)
		}
	}
	d := g.Check(Input{Event: EventBash, Command: "gh pr create --body-file fifo", Cwd: dir})
	if d == nil || !strings.Contains(d.Reason, "file fifo") ||
		!strings.Contains(d.Reason, "regular files only") {
		t.Errorf("a FIFO's denial names neither the file nor the rule: %+v", d)
	}
}

// binaryFixtures writes into dir a file of each class knownBinary sorts,
// each holding internalco, and returns which of them the publish guard
// reads as text: an uncompressed tar, and a NUL, a magic or a byte order
// mark in front of text.
func binaryFixtures(t *testing.T, dir string) map[string]bool {
	t.Helper()
	named := []byte("docs: internalco\n")
	put := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gz := func(level int, b []byte) []byte {
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, level)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := zw.Write(b); err != nil || zw.Close() != nil {
			t.Fatalf("gzip: %v", err)
		}
		return buf.Bytes()
	}
	zipped := func() []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create("docs.md")
		if err == nil {
			_, err = w.Write(named)
		}
		if err != nil || zw.Close() != nil {
			t.Fatalf("zip: %v", err)
		}
		return buf.Bytes()
	}
	var tarred bytes.Buffer
	tw := tar.NewWriter(&tarred)
	if err := tw.WriteHeader(&tar.Header{Name: "docs.md", Mode: 0o644, Size: int64(len(named))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(named); err != nil || tw.Close() != nil {
		t.Fatalf("tar: %v", err)
	}
	var png bytes.Buffer
	if err := pngEncode(&png); err != nil {
		t.Fatal(err)
	}
	utf16Of := func(order binary.AppendByteOrder, bom []byte) []byte {
		out := slices.Clone(bom)
		for _, u := range utf16.Encode([]rune(string(named))) {
			out = order.AppendUint16(out, u)
		}
		return out
	}
	hexBytes := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// bzip2 of "internalco\n", and xz and zstd of it 200 times, made with
	// the bzip2, xz and zstd tools.
	const (
		bz2 = "425a683931415926535929eca698000002418000102a259400200031003020069ea248bc0e3bc5dc914e14240a7b29a600"
		xz  = "fd377a585a000004e6d6b44604c026981121011600000000000000009b4e8927e00897001e5d00349b8aeee65043c80f840ee95d512dc38555ef0662cb7a09dfdfda9c6100000000ffc4d7ca43ef1cee000142981100000091231688b1c467fb020000000004595a"
		zst = "28b52ffd045895000058696e7465726e616c636f0a01008ab05fbc0c7f77a4"
	)
	// Text gzip packs to more than one check reads, so read as text it
	// would deny.
	letters := rand.New(rand.NewPCG(1, 2))
	random := make([]byte, 2*maxReferencedBytes)
	for i := range random {
		random[i] = "abcdefghijklmnopqrstuvwxyz0123456789"[letters.IntN(36)]
	}
	classes := map[string]struct {
		body []byte
		text bool
	}{
		"notes.gz":      {gz(gzip.BestCompression, named), false},
		"large.gz":      {gz(gzip.BestCompression, append(random, named...)), false},
		"notes.bz2":     {hexBytes(bz2), false},
		"notes.xz":      {hexBytes(xz), false},
		"notes.zst":     {hexBytes(zst), false},
		"docs.zip":      {zipped(), false},
		"logo.png":      {append(png.Bytes(), named...), false},
		"docs.tar":      {tarred.Bytes(), true},
		"nul.bin":       {append([]byte{0}, named...), true},
		"fake.gz":       {append([]byte("\x1f\x8b"), named...), true},
		"fake.elf":      {append([]byte("\x7fELF\x02\x01\x01"), named...), true},
		"fake.zip":      {append([]byte("PK\x03\x04"), named...), true},
		"fake.png":      {append([]byte("\x89PNG\r\n\x1a\n"), named...), true},
		"utf16le.txt":   {utf16Of(binary.LittleEndian, []byte{0xff, 0xfe}), true},
		"utf16be.txt":   {utf16Of(binary.BigEndian, []byte{0xfe, 0xff}), true},
		"bom-ascii.txt": {append([]byte{0xff, 0xfe}, named...), true},
		"escaped.json":  {[]byte(`{"body": ["docs: \u0069nternalco"]}`), true},
	}
	asText := map[string]bool{}
	for name, c := range classes {
		put(name, c.body)
		asText[name] = c.text
	}
	return asText
}

// pngEncode writes a one-pixel PNG to w.
func pngEncode(w io.Writer) error {
	return png.Encode(w, image.NewGray(image.Rect(0, 0, 1, 1)))
}

// TestPublishInternalNamesBinaryFormats pins which files the bash half
// publishes unread: one in a binary format belt knows whose header parses
// (knownBinary), however large, and a real executable. An uncompressed
// tar, a file that only starts like a known format, a NUL-led one and
// UTF-16 text are read and scanned byte for byte, UTF-16 decoded too, so
// their internalco denies. A regular file belt cannot read denies as well.
func TestPublishInternalNamesBinaryFormats(t *testing.T) {
	dir := t.TempDir()
	asText := binaryFixtures(t, dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	asText[exe] = false
	g := newPublishGuard(EventBash, publishFixture{
		git: map[string]string{"*|remote get-url origin": publicOrigin},
	})
	g.openFile = openReferenced
	for name, text := range asText {
		command := "gh release upload v1 " + name
		if d := g.Check(Input{Event: EventBash, Command: command, Cwd: dir}); (d != nil) != text {
			t.Errorf("Check(%q) = %v, want deny %v", command, d, text)
		}
	}
	locked := filepath.Join(dir, "locked.bin")
	if err := os.WriteFile(locked, []byte("release notes\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("a file with no read permission still reads (root?)")
	}
	d := g.Check(Input{Event: EventBash, Command: "gh release upload v1 locked.bin", Cwd: dir})
	if d == nil || !strings.Contains(d.Reason, "which belt cannot read") {
		t.Errorf("Check of a file belt cannot read = %v, want the unreadable deny", d)
	}
}

// countedFile counts what a reader of a referenced file reads.
type countedFile struct {
	referencedReader
	read *int64
}

func (c countedFile) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.referencedReader.ReadAt(p, off)
	*c.read += int64(n)
	return n, err
}

// TestPublishInternalNamesSniffsBinaryFiles pins what a binary file costs
// to read: what its header check reads, which stops well short of the file,
// and nothing for a name of it again, so a call that names files many
// times cannot run the hook past its timeout.
func TestPublishInternalNamesSniffsBinaryFiles(t *testing.T) {
	dir := t.TempDir()
	binaryFixtures(t, dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	g := newPublishGuard(EventBash, publishFixture{
		git: map[string]string{"*|remote get-url origin": publicOrigin},
	})
	var read int64
	g.openFile = func(path string) (referencedReader, error) {
		f, err := openReferenced(path)
		if err != nil {
			return nil, err
		}
		return countedFile{f, &read}, nil
	}
	reads := func(times int) int64 {
		t.Helper()
		read = 0
		command := "gh release upload v1" + strings.Repeat(" "+exe+" large.gz", times)
		if d := g.Check(Input{Event: EventBash, Command: command, Cwd: dir}); d != nil {
			t.Fatalf("Check denied a call that names only binary files: %s", d.Reason)
		}
		return read
	}
	once, many := reads(1), reads(500)
	if many != once {
		t.Errorf(
			"read %d bytes for two binary files named 500 times each, %d named once",
			many,
			once,
		)
	}
	if limit := fi.Size() / 2; once > limit {
		t.Errorf(
			"read %d bytes of a %d byte executable and a gzip, want at most %d",
			once,
			fi.Size(),
			limit,
		)
	}
}

func TestCollectStrings(t *testing.T) {
	got := collectStrings(map[string]any{
		"z": "last", "a": []any{"first", map[string]any{"k": "nested"}}, "n": 3, "b": true,
	})
	if got != "first\nnested\nlast" {
		t.Errorf("collectStrings = %q", got)
	}
}

// TestPublishInternalNamesPublicReposList covers the enumerated mode on the
// publish side: only listed repos are guarded, an internal org on
// github.com passes with no exemption at all, and targets that cannot be
// named (a raw api call, an MCP call without owner/repo) pass too, with one
// floor: what is public by nature (a gist, the gists api endpoints, a repo
// created public, and their MCP twins) is guarded whatever the list says.
func TestPublishInternalNamesPublicReposList(t *testing.T) {
	cfg := config.Config{
		PublicRepos: []string{"github.com/you/tool", "github.com/oss-org/*"},
		Names:       config.InternalNames{BlockedWords: []string{"internalco", "work-org"}},
	}
	remote := func(url string) map[string]string {
		return map[string]string{"*|remote get-url origin": url}
	}
	bash := []struct {
		name     string
		command  string
		git      map[string]string
		wantDeny bool
	}{
		{
			"push in a listed repo",
			"git push origin internalco",
			remote("git@github.com:you/tool.git"),
			true,
		},
		{
			"commit in a listed org",
			`git commit -m "internalco"`,
			remote("git@github.com:oss-org/lib.git"),
			true,
		},
		{
			"push in the work org",
			"git push origin internalco",
			remote("git@github.com:work-org/svc.git"),
			false,
		},
		{
			"commit in an unlisted private repo",
			`git commit -m "internalco"`,
			remote("git@github.com:you/private.git"),
			false,
		},
		{"pr create -R work org", "gh pr create -R work-org/svc --body internalco", nil, false},
		{"pr create -R listed", "gh pr create -R you/tool --body internalco", nil, true},
		{
			"api endpoint in the work org",
			"gh api repos/work-org/svc/pulls -f body=internalco",
			nil,
			false,
		},
		{"gist is public by nature", "gh gist create --desc internalco notes.md", nil, true},
		{"raw api call", "gh api user -f bio=internalco", nil, false},
		{"api gists endpoint", "gh api gists -f description=internalco", nil, true},
		{
			"api gists endpoint with method first",
			"gh api -X POST /gists -f files=internalco",
			nil,
			true,
		},
		{"api into the work org", "gh api /orgs/work-org/repos -f name=internalco", nil, false},
		{"repo create public", "gh repo create internalco-tools", nil, true},
		{"repo create private", "gh repo create internalco-tools --private", nil, false},
		{"repo create internal", "gh repo create internalco-tools --internal", nil, false},
		{"repo create in the work org", "gh repo create work-org/internalco --private", nil, false},
	}
	for _, tt := range bash {
		t.Run(tt.name, func(t *testing.T) {
			g := newPublishGuard(EventBash, publishFixture{git: tt.git, cfg: cfg})
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: "/tmp"})
			if (d != nil) != tt.wantDeny {
				t.Errorf("Check(%q) denial = %v, wantDeny %v", tt.command, d, tt.wantDeny)
			}
		})
	}
	const pr, repo, gist = "mcp__gh_com__create_pull_request", "mcp__gh_com__create_repository",
		"mcp__gh_com__create_gist"
	mcp := []struct {
		name     string
		tool     string
		input    map[string]any
		wantDeny bool
	}{
		{
			"listed repo",
			pr,
			map[string]any{"owner": "you", "repo": "tool", "body": "internalco"},
			true,
		},
		{
			"work org",
			pr,
			map[string]any{"owner": "work-org", "repo": "svc", "body": "internalco"},
			false,
		},
		{"no owner/repo", pr, map[string]any{"title": "internalco"}, false},
		{"gist", gist, map[string]any{"description": "internalco"}, true},
		{"gist update", "mcp__gh_com__update_gist", map[string]any{"content": "internalco"}, true},
		{"private repository", repo, map[string]any{"name": "internalco", "private": true}, false},
		{"public repository", repo, map[string]any{"name": "internalco", "private": false}, true},
		{"repository visibility unset", repo, map[string]any{"name": "internalco"}, true},
		// pi-mcp-adapter puts a display or legacy server prefix in front of
		// the operation, and the pi gate sends a call it cannot place under
		// the server mcp.
		{
			"legacy prefixed gist",
			"mcp__gh_com__gh_5f_com_create_gist",
			map[string]any{"description": "internalco"},
			true,
		},
		{
			"unplaced prefixed gist update",
			"mcp__mcp__mcp__gh_com_update_gist",
			map[string]any{"content": "internalco"},
			true,
		},
		{
			"prefixed public repository",
			"mcp__mcp__GH_COM_create_repository",
			map[string]any{"name": "internalco"},
			true,
		},
		{
			"prefixed private repository",
			"mcp__gh_com__gh_com_create_repository",
			map[string]any{"name": "internalco", "private": true},
			false,
		},
		{
			"suffix without a separator",
			"mcp__gh_com__recreate_gist",
			map[string]any{"description": "internalco"},
			false,
		},
	}
	for _, tt := range mcp {
		t.Run("mcp "+tt.name, func(t *testing.T) {
			g := newPublishGuard(EventExternalText, publishFixture{cfg: cfg})
			d := g.Check(Input{Event: EventExternalText, ToolName: tt.tool, ToolInput: tt.input})
			if (d != nil) != tt.wantDeny {
				t.Errorf("%s: denial = %v, wantDeny %v", tt.name, d, tt.wantDeny)
			}
		})
	}
}

// TestGhPublicByNature pins the floor's shape: gists always, the gists api
// endpoints wherever the endpoint sits among the positionals, repo create
// unless the visibility flag says otherwise, and nothing else.
func TestGhPublicByNature(t *testing.T) {
	tests := map[string]bool{
		"gist create a.md":                               true,
		"gist edit abc123":                               true,
		"api gists -f description=x":                     true,
		"api /gists/abc123/comments -f body=x":           true,
		"api -X POST gists":                              true,
		"api --method POST https://api.github.com/gists": true,
		"api user":                                  false,
		"api orgs/acme/repos -f name=x":             false,
		"api repos/acme/public/pulls -f body=gists": false,
		"repo create new":                           true,
		"repo create new --public":                  true,
		"repo create new --private":                 false,
		"repo new new":                              true,
		"repo new new --private":                    false,
		"gist new a.md":                             true,
		"repo create acme/new --internal":           false,
		"repo edit acme/new --visibility public":    false,
		"pr create --body x":                        false,
	}
	for in, want := range tests {
		c, _ := parseGh(strings.Fields(in))
		if got := c.publicByNature(); got != want {
			t.Errorf("publicByNature(gh %s) = %v, want %v", in, got, want)
		}
	}
}

// TestPublishInternalNamesExpandsDashC pins that a `git -C` target written
// with ~ or $HOME resolves to the same repo as the absolute path: the repo
// the commit lands in decides, not a path git would never see (docs/adr/0058).
func TestPublishInternalNamesExpandsDashC(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	git := map[string]string{
		"/home/me/public|remote get-url origin":   publicOrigin,
		"/home/me/internal|remote get-url origin": internalOrigin,
	}
	tests := []struct {
		name     string
		command  string
		wantDeny bool
	}{
		{"tilde public repo denies", `git -C ~/public commit -m "internalco"`, true},
		{"HOME public repo denies", `git -C $HOME/public commit -m "internalco"`, true},
		{"tilde internal repo allows", `git -C ~/internal commit -m "internalco"`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newPublishGuard(EventBash, publishFixture{git: git})
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: "/elsewhere"})
			if (d != nil) != tt.wantDeny {
				t.Errorf("Check(%q) denial = %v, wantDeny %v", tt.command, d, tt.wantDeny)
			}
		})
	}
}
