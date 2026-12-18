package commands

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/mad01/thismoon/kit/gitloc"
	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
)

// repoTrust is whether the suppressions in a repo's .suspenders.yaml count.
type repoTrust struct {
	remote  string // the origin remote as git has it, "" without one
	repo    string // remote as host/owner/repo, "" when it names none
	trusted bool   // repo matches trusted_repos
}

// trustFor reports whether the suppressions in the .suspenders.yaml at path
// count: the repo that holds the file has an origin remote whose
// host/owner/repo matches trusted_repos (tools/suspenders/docs/adr/0003).
// git reads the remote from the config every linked worktree shares, so a
// worktree of a trusted repo is trusted too. The entries that add checks
// count either way.
func trustFor(path string, cfg *config.Config) repoTrust {
	remote, err := readGitRemote(filepath.Dir(path))
	if err != nil {
		return repoTrust{}
	}
	repo := gitloc.CanonicalRepo(remote)
	return repoTrust{remote: remote, repo: repo, trusted: cfg != nil && cfg.TrustsRepo(repo)}
}

// reason says why an untrusted repo's suppressions do not count.
func (t repoTrust) reason() string {
	switch {
	case t.remote == "":
		return "the repo has no origin remote to match against trusted_repos"
	case t.repo == "":
		return "the origin remote " + termSafe(withoutUserinfo(t.remote)) +
			" names no host/owner/repo to match against trusted_repos"
	}
	return termSafe(t.repo) + " is not in trusted_repos"
}

// withoutUserinfo drops the user part of a URL remote, which can hold a
// token, so the remote can be printed. Any other remote comes back as is.
func withoutUserinfo(remote string) string {
	scheme, rest, ok := strings.Cut(remote, "://")
	if !ok {
		return remote
	}
	// The last "@" anywhere, not only before the first "/": a token can
	// hold a "/", and cutting too much only shortens what is printed.
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	return scheme + "://" + rest
}

// noteIgnoredRepoConfig writes one line to w when root's .suspenders.yaml
// holds suppressions that do not count because its repo is not trusted. A
// file that does not parse writes nothing here: the checks that read it
// fail on it with the reason.
func noteIgnoredRepoConfig(w io.Writer, root string, cfg *config.Config) {
	p := repoConfigPath(root)
	if p == "" {
		return
	}
	ic, err := secretscan.LoadIgnoreConfig(p)
	if err != nil || !ic.Suppresses() {
		return
	}
	trust := trustFor(p, cfg)
	if trust.trusted {
		return
	}
	fmt.Fprintf(w, "suspenders: ignoring the suppressions in %s: %s\n",
		termSafe(p), trust.reason())
}
