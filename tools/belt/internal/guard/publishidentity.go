package guard

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// The author and committer of a commit and the tagger of an annotated tag
// reach the remote with them and are read there like a message, so the
// publish guard scans them as published text (docs/adr/0015): where a
// commit is made, and where a push sends it.

// Each fix is the way out a deny reason gives when a blocked name sits in an
// identity, which no rewording of the text changes.
const (
	pushedIdentityFix = "A commit carries its author and committer to the remote: " +
		"set user.name and user.email to an identity without the name, then amend the commit " +
		"(git commit --amend --no-edit --reset-author), or redo every commit the push sends " +
		"(git rebase --exec 'git commit --amend --no-edit --reset-author' <base>)."
	commitIdentityFix = "A commit records its author and committer, and a push publishes both: " +
		"set user.name and user.email for this repo to an identity without the name " +
		"(git config user.email <address>), or for this commit alone " +
		"(git -c user.name=<name> -c user.email=<address> commit ...). " +
		"--author names the author only, not the committer."
	taggerFix = "An annotated tag carries its tagger to the remote: " +
		"set user.name and user.email to an identity without the name, " +
		"then delete the tag (git tag -d <tag>) and create it again."
)

// commitIdentityFields name the identity values of a commit in the order
// outgoingFormat prints them.
var commitIdentityFields = []string{
	"author name",
	"author email",
	"committer name",
	"committer email",
}

// taggerFields name the identity values of an annotated tag in the order
// taggerFormat prints them.
var taggerFields = []string{"tagger name", "tagger email"}

// outgoingFormat prints a commit's short id, its author name and email and
// its committer name and email, one per line (git keeps a newline out of
// an identity), then its raw message.
const outgoingFormat = "--format=%h%n%an%n%ae%n%cn%n%ce%n%B"

// taggerFormat prints an annotated tag as its name, its tagger name and its
// tagger email, split by NUL, and a lightweight tag, which has no tagger, as
// an empty line.
const taggerFormat = "--format=%(if:equals=tag)%(objecttype)%(then)" +
	"%(refname:short)%00%(taggername)%00%(taggeremail)%(end)"

// outgoingCommit is one commit the push would publish: its short id, its
// message, and its identity values in commitIdentityFields order.
type outgoingCommit struct {
	sha     string
	message string
	idents  []string
}

// parseOutgoing reads the git log output of outgoingFormat, one record per
// commit, split by NUL. A record short of fields keeps what it has, so no
// printed text goes unscanned.
func parseOutgoing(out string) []outgoingCommit {
	var commits []outgoingCommit
	for record := range strings.SplitSeq(out, "\x00") {
		fields := strings.SplitN(strings.TrimSpace(record), "\n", len(commitIdentityFields)+2)
		if fields[0] == "" {
			continue
		}
		c := outgoingCommit{sha: fields[0]}
		rest := fields[1:]
		if len(rest) > len(commitIdentityFields) {
			c.message = rest[len(commitIdentityFields)]
			rest = rest[:len(commitIdentityFields)]
		}
		c.idents = rest
		commits = append(commits, c)
	}
	return commits
}

// maxPushLogBytes bounds the git output one push reads, its commits (at most
// outgoingLogLimit per pushed ref) and its taggers together.
const maxPushLogBytes = 4 << 20

// pushedText gathers what the commits and tags of one push carry, with the
// state the push shares: each identity value already published, and the
// bytes git printed, which the push holds to maxPushLogBytes.
type pushedText struct {
	base publication // the push's action and repo
	seen map[string]bool
	size int
	pubs []publication
}

func newPushedText(action, repo string) *pushedText {
	return &pushedText{base: publication{action: action, repo: repo}, seen: map[string]bool{}}
}

// commits adds the message and the identity values of each commit, from git
// output of size bytes.
func (t *pushedText) commits(list []outgoingCommit, size int) {
	t.size += size
	for _, c := range list {
		t.add("commit "+c.sha+" message", withANSIC(c.message), "")
		t.identity("commit "+c.sha, pushedIdentityFix, commitIdentityFields, c.idents)
	}
}

// taggers adds the tagger of each annotated tag in git output of
// taggerFormat.
func (t *pushedText) taggers(out string) {
	t.size += len(out)
	for line := range strings.SplitSeq(out, "\n") {
		name, ident, ok := strings.Cut(line, "\x00")
		if !ok {
			continue
		}
		t.identity(
			"tag "+name,
			taggerFix,
			taggerFields,
			strings.SplitN(ident, "\x00", len(taggerFields)),
		)
	}
}

// identity adds each value not published yet, named after its field and
// the commit or tag that carries it (owner). One author signs most commits
// of a branch, and each publication costs a match per blocked name, so a
// value repeated down the history costs once; the newest carrier names it.
func (t *pushedText) identity(owner, fix string, fields, values []string) {
	for k, v := range values {
		key := fields[k] + "\x00" + v
		if v == "" || t.seen[key] {
			continue
		}
		t.seen[key] = true
		t.add(owner+" "+fields[k], v, fix)
	}
}

func (t *pushedText) add(where, text, fix string) {
	p := t.base.with(where, text)
	p.fix = fix
	t.pubs = append(t.pubs, p)
}

// all returns the publications, with one that denies when git printed more
// than the push may read: past the bound, matching every blocked name over
// the text would run the hook past its timeout.
func (t *pushedText) all() []publication {
	if t.size > maxPushLogBytes {
		p := t.base.with("commits and tags the push sends", "")
		p.unread, p.read = true, historyOver
		t.pubs = append(t.pubs, p)
	}
	return t.pubs
}

// with is p carrying text found at where.
func (p publication) with(where, text string) publication {
	p.where, p.text = where, text
	return p
}

// pushedTaggers lists the annotated tags a push sends with their taggers
// (taggerFormat), in one git call: every tag for --tags and --mirror, else
// each refspec source read as a tag, since `git push origin v1` sends tag v1
// when no branch has that name. "" when the push names no ref and sweeps no
// tags.
func (g *PublishInternalNames) pushedTaggers(dir string, push gitPush) string {
	var patterns []string
	switch {
	case push.tags || push.mirror:
		patterns = []string{"refs/tags"}
	default:
		for _, spec := range push.refspecs {
			src, _, _ := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
			if src == "" ||
				(strings.HasPrefix(src, "refs/") && !strings.HasPrefix(src, "refs/tags/")) {
				continue
			}
			patterns = append(patterns, "refs/tags/"+strings.TrimPrefix(src, "refs/tags/"))
		}
	}
	if len(patterns) == 0 {
		return ""
	}
	return g.git(dir, append([]string{"for-each-ref", taggerFormat}, patterns...)...)
}

// identityKeys are the git config keys that set the identity a commit
// records, as a `git -c` sets them.
var identityKeys = wordSet(
	"user.name user.email author.name author.email committer.name committer.email",
)

// identityVars are the environment variables that set the identity a commit
// records, ahead of any config.
var identityVars = []string{
	"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
}

// identRoles map the git var names of the identities a commit records to
// the role each plays.
var identRoles = map[string]string{"GIT_AUTHOR_IDENT": "author", "GIT_COMMITTER_IDENT": "committer"}

// commitIdentities is the identity a commit in c.dir records, read where the
// line shows it and from the repo: each --author value, a -c setting of an
// identity key, the command text when the line sets an identity variable,
// and the author and committer git resolves for the repo with the line's
// own -c settings and identity variables (resolvedIdentity), the author
// only where no --author names one. words are the commit's arguments as git
// receives them, and opts and at what readCommitOptionsAt read from them.
func (g *PublishInternalNames) commitIdentities(
	c gitInvocation,
	repo string,
	site callSite,
	words []sourceWord,
	opts []gitOptRead,
	at []int,
) []publication {
	base := publication{action: "git commit", repo: repo, fix: commitIdentityFix}
	var pubs []publication
	authored := false
	for i, o := range opts {
		switch w := words[at[i]]; {
		case o.name != "author":
		case !w.known && strings.ContainsAny(w.text, "$`"):
			p := base.with("--author value", "")
			p.unread, p.read = true, identityUnread
			pubs = append(pubs, p)
		default:
			authored = true
			pubs = append(pubs, base.with("--author value", o.value))
		}
	}
	var settings []string
	for _, setting := range c.config {
		key, value, _ := strings.Cut(setting, "=")
		if !identityKeys[strings.ToLower(key)] {
			continue
		}
		pubs = append(pubs, base.with("-c "+key+" value", value))
		if !strings.ContainsAny(setting, "$`\"'\\") {
			settings = append(settings, "-c", setting)
		}
	}
	for _, name := range identityVars {
		if lineSets(site.line, name) {
			pubs = append(pubs, base.with("command text, which sets "+name, withANSIC(site.line)))
			break
		}
	}
	read := identityRead{
		args: append(settings, "var", "-l"), env: lineIdentityEnv(site), authored: authored,
	}
	return append(pubs, g.resolvedIdentity(c.dir, base, read)...)
}

// identityRead is how resolvedIdentity reads an identity: args are git var
// -l with the line's -c settings in front, env the line's identity
// variables (lineIdentityEnv), and authored marks a commit whose --author
// names the author, so only the committer is git's to resolve.
type identityRead struct {
	args, env []string
	authored  bool
}

// lineIdentityEnv returns the identityVars assignments in front of the
// call at site whose values belt knows, as NAME=value, the environment git
// reads the identity from. A value with an expansion belt cannot make is
// left out: the command text, scanned as it stands, is all belt has of it.
func lineIdentityEnv(site callSite) []string {
	var env []string
	for k, tok := range site.step.tokens {
		if !isAssignment(tok) || k >= len(site.words) {
			break
		}
		name, value, _ := strings.Cut(site.words[k].text, "=")
		if site.words[k].known && slices.Contains(identityVars, name) {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// resolvedIdentity reads the author and committer git resolves for a commit
// at dir, from its config, its environment and its fallbacks, in one call
// (identityRead). git var -l prints the editor and the pager it would use
// whatever else it finds, so no output means the read failed, and the
// commit denies.
func (g *PublishInternalNames) resolvedIdentity(
	dir string,
	base publication,
	read identityRead,
) []publication {
	out := ""
	if len(read.env) == 0 {
		out = g.git(dir, read.args...)
	} else {
		out = g.gitEnv(dir, read.env, read.args...)
	}
	if out == "" {
		p := base.with("author and committer", "")
		p.unread, p.read, p.detail = true, identityUnread, "git var -l"
		return []publication{p}
	}
	var pubs []publication
	for line := range strings.SplitSeq(out, "\n") {
		key, ident, _ := strings.Cut(line, "=")
		role, ok := identRoles[key]
		if !ok || read.authored && role == "author" {
			continue
		}
		name, email := splitIdent(ident)
		pubs = append(
			pubs,
			base.with(
				role+" name git resolves",
				name,
			),
			base.with(role+" email git resolves", email),
		)
	}
	return pubs
}

// gitOutputEnv is gitOutput with env added to belt's own environment.
func gitOutputEnv(dir string, env []string, args ...string) string {
	if dir == "" {
		return ""
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// splitIdent splits a git identity, "Name <email> time zone", into its name
// and email. One that does not parse is all name, so all of it is scanned.
func splitIdent(ident string) (name, email string) {
	open, end := strings.LastIndex(ident, "<"), strings.LastIndex(ident, ">")
	if open < 0 || end < open {
		return ident, ""
	}
	return strings.TrimSpace(ident[:open]), ident[open+1 : end]
}

// identityReason is the deny reason for an identity belt cannot read
// (identityUnread): git var printed nothing (detail names the call), or an
// --author word holds a substitution or a variable.
func identityReason(p *publication) string {
	if p.detail != "" {
		return fmt.Sprintf("%s would record an %s belt cannot read: %s printed nothing, "+
			"so belt cannot tell whether they hold an internal name on their way to %s. "+
			"Check that git runs in that repo, or let the user run it with ! <command> in the prompt.",
			p.action, p.where, p.detail, publicTarget(p.repo))
	}
	return fmt.Sprintf("%s would record the %s, which holds a substitution or a variable "+
		"belt does not read, so belt cannot tell whether it holds an internal name on its way to %s. "+
		"Write the identity out in the call (--author 'Name <address>'), "+
		"or let the user run it with ! <command> in the prompt.",
		p.action, p.where, publicTarget(p.repo))
}

// historyReason is the deny reason for a push whose commits and tags print
// more than maxPushLogBytes (historyOver).
func historyReason(p *publication) string {
	return fmt.Sprintf("%s would publish more commit and tag text than belt can check in time: "+
		"the messages and identities of the commits the remote does not have yet, "+
		"and the taggers of the tags it sends, run past %d MiB. Push fewer commits at a time, "+
		"an older one first (git push <remote> <commit>:<branch>), "+
		"or let the user run it with ! <command> in the prompt.",
		p.action, maxPushLogBytes>>20)
}

// publicTarget names the repo a publication goes to in a deny reason.
func publicTarget(repo string) string {
	if repo == "" {
		return "a public repo"
	}
	return "public repo " + repo
}
