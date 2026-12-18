package guard

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mad01/thismoon/kit/gitloc"
	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/mcptool"
)

// PublishInternalNamesID identifies the publish-time internal-name firewall.
const PublishInternalNamesID = "publish-internal-names"

// PublishInternalNames blocks internal org/repo/host names on their way to a
// public (github.com) remote. write-internal-names guards the file being
// written; this guard covers everything else an agent publishes: PR and
// issue text, comments, branch and tag names, commit messages, and content
// pushed through the gh MCP without a local commit. One id is registered on
// two events: bash (git push, git commit, branch and tag creation, gh) and
// external-text (the gh MCP tools the consuming repo routes here; the
// call's owner/repo is resolved as a github.com repo and judged like a
// remote). Targets that cannot be named follow the mode, except the ones
// public by nature (gists, public repo creation), which are guarded under
// both. The name set is the same derivation write-internal-names uses, and
// per-guard allow_repos exempts a private companion repo by canonical
// identity.
type PublishInternalNames struct {
	cfg   config.Config
	event string
	// git runs one git command in dir and returns its trimmed stdout, or ""
	// on any failure. Every repo, branch, and commit lookup goes through it.
	// Injectable for tests.
	git func(dir string, args ...string) string
	// openFile opens a file a command references (--body-file, commit -F,
	// a release asset) for reading: errNotOpened for one that holds nothing
	// to publish (missing, a folder, /dev/null), errSpecialFile for a FIFO,
	// a socket or another device, any other error for a regular file belt
	// cannot open. Injectable for tests.
	openFile func(path string) (referencedReader, error)
	// emit sends the soft-mode warning to the events service. Injectable
	// for tests.
	emit emitFunc
}

// NewPublishInternalNames builds the guard for one of its two events with
// the real git, filesystem, and events backends.
func NewPublishInternalNames(cfg config.Config, event string) *PublishInternalNames {
	return &PublishInternalNames{
		cfg:      cfg,
		event:    event,
		git:      gitOutput,
		openFile: openReferenced,
		emit:     notify.EmitSync,
	}
}

func (g *PublishInternalNames) ID() string    { return PublishInternalNamesID }
func (g *PublishInternalNames) Event() string { return g.event }

// publication is one piece of text about to reach a public remote, with
// enough context for the deny reason to say where the name was found.
type publication struct {
	action string // what is being done: "git push origin feat", "gh pr create", an MCP tool name
	repo   string // canonical target repo; "" when the action has none (a gist, a new repo)
	where  string // the part carrying the text: "branch name x", "commit 1a2b3c4 message", "field body"
	text   string
	// unread marks a file belt did not read in full, and read says why: the
	// check's budget stopped it (fileOver, readReferenced), it could not
	// read the file (fileFailed), the file is no regular file
	// (fileNotRegular), or the path names one of the shell's descriptors
	// (fileDescriptor). Its text is unknown, so the check denies.
	unread bool
	read   fileRead
}

// Check collects the text the tool call would publish, then matches the
// blocked-name set against it. Parsing comes first and derivation second on
// purpose: deriving the name set walks the workspace dirs, and most bash
// calls publish nothing.
func (g *PublishInternalNames) Check(in Input) *Denial {
	var pubs []publication
	if g.event == EventExternalText {
		pubs = g.toolPublications(in)
	} else {
		pubs = g.bashPublications(in)
	}
	if len(pubs) == 0 {
		return nil
	}
	m := newNameMatcher(g.cfg.Names)
	if m.empty() {
		return nil
	}
	var first, unread *publication
	var found []string
	for i := range pubs {
		if pubs[i].unread && unread == nil {
			unread = &pubs[i]
		}
		hits := m.hits(pubs[i].text)
		if len(hits) == 0 {
			continue
		}
		if first == nil {
			first = &pubs[i]
		}
		found = append(found, pubs[i].where+": "+summarizeHits(hits))
	}
	switch {
	case first != nil:
		target := "a public repo"
		if first.repo != "" {
			target = "public repo " + first.repo
		}
		return g.deny(first, fmt.Sprintf("%s would publish internal names to %s (%s). "+
			"Internal org/repo/host names must never reach a public repo — "+
			"rename, reword, or drop them before retrying.",
			first.action, target, strings.Join(found, "; ")))
	case unread != nil:
		return g.deny(unread, unreadReason(unread))
	}
	return nil
}

// unreadReason is the deny reason for a file belt did not read, by why it
// did not (publication.read).
func unreadReason(p *publication) string {
	switch p.read {
	case fileFailed:
		return fmt.Sprintf("%s would publish the %s, which belt cannot read, "+
			"so it cannot tell what the file holds. "+
			"Let the user run it with ! <command> in the prompt.",
			p.action, p.where)
	case fileNotRegular:
		return fmt.Sprintf("%s would publish the %s, which is not a regular file. "+
			"belt reads regular files only: it does not open a FIFO, a socket or a device, "+
			"so it cannot tell what a writer puts there. "+
			"Write the text to a regular file and name that, "+
			"or let the user run it with ! <command> in the prompt.",
			p.action, p.where)
	case fileDescriptor:
		return fmt.Sprintf("%s would publish the %s, which names one of the shell's "+
			"descriptors (/dev/stdin, /dev/fd/N, a process substitution) "+
			"or another path under /dev or /proc. belt runs in a process of its own, "+
			"so it cannot read what the shell connects there. "+
			"Write the text to a regular file and name that, or name - and give the text "+
			"in a heredoc, or let the user run it with ! <command> in the prompt.",
			p.action, p.where)
	}
	return fmt.Sprintf("%s would publish more text than belt can check in time: "+
		"it stops at the %s, past the %d KiB of files one check reads. "+
		"A file passes unread only in a binary format belt knows (%s). "+
		"Split the command so each part names fewer files, "+
		"or let the user run it with ! <command> in the prompt.",
		p.action, p.where, maxReferencedBytes>>10, binaryFormatNames)
}

// deny is the verdict on the publication at with reason: a denial, or in
// soft mode a warning and a pass.
func (g *PublishInternalNames) deny(at *publication, reason string) *Denial {
	if g.cfg.Guards[PublishInternalNamesID].Soft() {
		g.emit(warning(
			"publish-internal-names (soft)",
			fmt.Sprintf("belt[%s]: %s Allowed (soft mode).", PublishInternalNamesID, reason),
			map[string]string{
				"guard": PublishInternalNamesID,
				"repo":  at.repo,
				"event": g.event,
			},
		))
		return nil
	}
	return Reasonf(PublishInternalNamesID, "%s", reason)
}

// --- external-text: the gh MCP tools ---------------------------------------

// toolPublications turns an MCP tool call into publications: every string
// in the input except the owner/repo pair that names the target. Read-only
// operations publish nothing, so a server-wide matcher costs nothing on
// fetches. The target decides as it does for gh: public-bound by the
// config's rule and not allowlisted. A call with no resolvable target
// follows unknownToolGuarded: guarded under the legacy host rule, and with
// a public_repos list guarded only when the operation is public by nature
// (a gist, a repository created public), since no list entry could name
// those.
func (g *PublishInternalNames) toolPublications(in Input) []publication {
	if !mcptool.Publishes(in.ToolName) {
		return nil
	}
	repo := toolRepo(in.ToolInput)
	if repo == "" && !g.unknownToolGuarded(in.ToolName, in.ToolInput) {
		return nil
	}
	if repo != "" && !g.guarded(repo) {
		return nil
	}
	var pubs []publication
	for _, key := range slices.Sorted(maps.Keys(in.ToolInput)) {
		if key == "owner" || key == "repo" {
			continue
		}
		text := collectStrings(in.ToolInput[key])
		if text == "" {
			continue
		}
		pubs = append(pubs, publication{
			action: in.ToolName, repo: repo, where: "field " + key, text: text,
		})
	}
	return pubs
}

// toolRepo resolves the canonical target of a gh MCP call from its
// owner/repo pair. The event's matcher only admits the github.com server,
// so the host is fixed.
func toolRepo(input map[string]any) string {
	owner, _ := input["owner"].(string)
	repo, _ := input["repo"].(string)
	if owner == "" || repo == "" {
		return ""
	}
	return "github.com/" + owner + "/" + repo
}

// unknownToolGuarded decides an MCP call with no owner/repo. Under the
// legacy host rule every call on the github.com server is public-bound.
// With a public_repos list the floor is what is public by nature: gist
// creation and update, and repository creation unless the input says
// private. Everything else without a target is by definition not on the
// list and passes.
func (g *PublishInternalNames) unknownToolGuarded(tool string, input map[string]any) bool {
	if !g.cfg.HasPublicRepos() {
		return true
	}
	_, op, _ := mcptool.Split(tool)
	switch {
	case operationIs(op, "create_gist"), operationIs(op, "update_gist"):
		return true
	case operationIs(op, "create_repository"):
		private, _ := input["private"].(bool)
		return !private
	}
	return false
}

// operationIs reports whether an MCP operation is want, alone or behind a
// prefix ending in "_", in any case. pi-mcp-adapter accepts an operation
// under its display and legacy server prefixes (gh_com_create_gist,
// gh_5f_com_create_gist), and a caller that cannot strip one must not slip
// past the public-by-nature floor.
func operationIs(op, want string) bool {
	op = strings.ToLower(op)
	return op == want || strings.HasSuffix(op, "_"+want)
}

// collectStrings joins every string inside v, nested maps and arrays
// included, one per line. A label list, a reviewer team slug, and a
// push_files content entry all count: each is text that leaves the machine.
func collectStrings(v any) string {
	var parts []string
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			if t != "" {
				parts = append(parts, t)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(t)) {
				walk(t[key])
			}
		case []any:
			for _, item := range t {
				walk(item)
			}
		}
	}
	walk(v)
	return strings.Join(parts, "\n")
}

// --- bash: git push, git commit, branch and tag creation, gh ---------------

// bashPublications walks the command's segments with the same cd-tracking
// walk every git guard uses (walkSegments) and collects what each git or gh
// invocation would publish. A heredoc body spans several segments, which is
// why the command text (not one segment) is what gets scanned for commit and
// gh text.
func (g *PublishInternalNames) bashPublications(in Input) []publication {
	if in.Command == "" {
		return nil
	}
	var pubs []publication
	files := newFileBudget()
	walkSegments(in.Command, in.Cwd, func(tokens []string, cwd string) {
		for i, tok := range tokens {
			switch {
			case isGitWord(tok):
				if c, ok := parseGitCmd(tokens[i+1:], cwd); ok {
					pubs = append(pubs, g.gitPublications(in.Command, c, files)...)
				}
			case tok == "gh":
				if c, ok := parseGh(tokens[i+1:]); ok {
					pubs = append(pubs, g.ghPublications(in.Command, c, cwd, files)...)
				}
			default:
				continue
			}
			break // one invocation per segment, as gitCommandsAt does
		}
	})
	return pubs
}

// gitPublications dispatches one git invocation by subcommand, in the
// directory the parser placed it. An unknown directory scans nothing: g.git
// answers "" for an empty dir rather than running in belt's own process cwd
// (docs/adr/0058).
func (g *PublishInternalNames) gitPublications(
	command string,
	c gitInvocation,
	files *fileBudget,
) []publication {
	dir := c.dir
	switch c.sub {
	case "push":
		return g.pushPublications(c, dir)
	case "commit":
		return g.commitPublications(command, c, dir, files)
	case "tag":
		return g.tagPublications(command, c, dir)
	case "checkout", "switch", "branch", "worktree":
		return g.branchPublications(c, dir)
	}
	return nil
}

// publicRepoAt resolves the origin of the repo at dir and returns its
// canonical identity when it is public and not allowlisted, "" otherwise.
func (g *PublishInternalNames) publicRepoAt(dir string) string {
	return g.publicRemote(dir, "origin")
}

// publicRemote is publicRepoAt for a named remote: the push target.
func (g *PublishInternalNames) publicRemote(dir, remote string) string {
	repo := gitloc.CanonicalRepo(g.git(dir, "remote", "get-url", remote))
	if !g.guarded(repo) {
		return ""
	}
	return repo
}

// guarded reports whether internal names must stay out of the canonical
// repo: public-bound by the config's rule and not on the guard's
// allow_repos.
func (g *PublishInternalNames) guarded(repo string) bool {
	return g.cfg.PublicBound(repo) && !g.cfg.RepoAllowed(PublishInternalNamesID, repo)
}

// unknownTargetGuarded decides a gh action whose target repo cannot be
// named and that is not public by nature (a raw api call outside repos/ and
// gists, say). Under the legacy host rule everything on github.com is
// public-bound, so the unknown target is guarded; with a public_repos list
// the unknown target is by definition not on it. The floor for targets that
// are public whatever the list says is ghInvocation.publicByNature.
func (g *PublishInternalNames) unknownTargetGuarded() bool {
	return !g.cfg.HasPublicRepos()
}

// commitPublications covers a git commit that carries its message: -m, a
// message file (-F) or a template (-t), which a commit run with an editor
// that changes nothing keeps as the message, and a --trailer, which git adds
// to any message, an --amend --no-edit one included. The message travels
// with the next push, so the check happens where it is cheapest to reword.
// A commit that only opens an editor carries no text to scan, and -C, -c,
// --fixup and --squash take a message from a commit, which the push reads.
func (g *PublishInternalNames) commitPublications(
	command string,
	c gitInvocation,
	dir string,
	files *fileBudget,
) []publication {
	opts := readCommitOptions(c.args)
	if !slices.ContainsFunc(opts, carriesMessage) {
		return nil
	}
	repo := g.publicRepoAt(dir)
	if repo == "" {
		return nil
	}
	pubs := []publication{{action: "git commit", repo: repo, where: "command text", text: command}}
	for _, o := range opts {
		if where, ok := commitMessageFiles[o.name]; ok {
			body, read := g.readReferenced(files, dir, o.value)
			pubs = append(
				pubs,
				referencedPublication("git commit", repo, where+" "+o.value, body, read)...)
		}
	}
	return pubs
}

// commitMessageFiles are the git commit options whose value names a file
// the message comes from, each with how a deny reason names that file.
var commitMessageFiles = map[string]string{"file": "message file", "template": "template file"}

// carriesMessage reports whether a read git commit option gives the commit
// message text: -m, --trailer, or a file commitMessageFiles names.
func carriesMessage(o gitOptRead) bool {
	_, file := commitMessageFiles[o.name]
	return o.name == "message" || o.name == "trailer" || file
}

// readCommitOptions reads a git commit call's words the way git's option
// parser does (readOptWord over commitOptions), so a value counts in every
// form git takes: in a bundle (-aF msg.md, -am text), stuck on (-Fmsg.md),
// after = and behind an abbreviated long name (--fil msg.md). Options count
// up to -- or --end-of-options. A word git refuses is passed over: the
// commit then fails and publishes nothing. A --no- form gives no value and
// is left out.
func readCommitOptions(args []string) []gitOptRead {
	var opts []gitOptRead
	for i := 0; i < len(args); i++ {
		word := args[i]
		switch {
		case word == "--" || word == "--end-of-options":
			return opts
		case word == "-" || !strings.HasPrefix(word, "-"):
			continue
		}
		read, next, err := readOptWord(word, commitOptions)
		switch {
		case err != nil:
			continue
		case next && i+1 == len(args):
			continue
		case next:
			i++
			read[len(read)-1].value = args[i]
		}
		for _, o := range read {
			if !o.unset {
				opts = append(opts, o)
			}
		}
	}
	return opts
}

// commitOptions are the options of `git commit -h` (git 2.56) and its
// hidden --allow-empty and --allow-empty-message, so an abbreviated long
// name resolves to the option git resolves it to.
var commitOptions = []gitOpt{
	{long: "quiet", short: 'q', negates: true},
	{long: "verbose", short: 'v', negates: true},
	{long: "file", short: 'F', arg: argNeeded, negates: true},
	{long: "author", arg: argNeeded, negates: true},
	{long: "date", arg: argNeeded, negates: true},
	{long: "message", short: 'm', arg: argNeeded, negates: true},
	{long: "reedit-message", short: 'c', arg: argNeeded, negates: true},
	{long: "reuse-message", short: 'C', arg: argNeeded, negates: true},
	{long: "fixup", arg: argNeeded, negates: true},
	{long: "squash", arg: argNeeded, negates: true},
	{long: "reset-author", negates: true},
	{long: "trailer", arg: argNeeded, negates: true},
	{long: "signoff", short: 's', negates: true},
	{long: "template", short: 't', arg: argNeeded, negates: true},
	{long: "edit", short: 'e', negates: true},
	{long: "cleanup", arg: argNeeded, negates: true},
	{long: "status", negates: true},
	{long: "gpg-sign", short: 'S', arg: argOptional, negates: true},
	{long: "all", short: 'a', negates: true},
	{long: "include", short: 'i', negates: true},
	{long: "interactive", negates: true},
	{long: "patch", short: 'p', negates: true},
	{long: "unified", short: 'U', arg: argNeeded},
	{long: "inter-hunk-context", arg: argNeeded},
	{long: "only", short: 'o', negates: true},
	{long: "no-verify", short: 'n'},
	{long: "verify"},
	{long: "dry-run", negates: true},
	{long: "short", negates: true},
	{long: "branch", negates: true},
	{long: "ahead-behind", negates: true},
	{long: "porcelain", negates: true},
	{long: "long", negates: true},
	{long: "null", short: 'z', negates: true},
	{long: "amend", negates: true},
	{long: "no-post-rewrite"},
	{long: "post-rewrite"},
	{long: "untracked-files", short: 'u', arg: argOptional, negates: true},
	{long: "pathspec-from-file", arg: argNeeded, negates: true},
	{long: "pathspec-file-nul", negates: true},
	{long: "allow-empty", negates: true},
	{long: "allow-empty-message", negates: true},
}

// tagPublications covers tag creation: the name and any -m message. Listing,
// verifying, and deleting tags publish nothing.
func (g *PublishInternalNames) tagPublications(
	command string,
	c gitInvocation,
	dir string,
) []publication {
	if hasFlag(c.args, "-d", "--delete", "-l", "--list", "-v", "--verify") ||
		len(positionals(c.args)) == 0 {
		return nil
	}
	repo := g.publicRepoAt(dir)
	if repo == "" {
		return nil
	}
	return []publication{{action: "git tag", repo: repo, where: "command text", text: command}}
}

// branchPublications covers the commands that mint a branch name: checkout
// -b, switch -c, branch <name>, worktree add -b. The name becomes public on
// the next push; catching it here means a rename instead of a force-push.
func (g *PublishInternalNames) branchPublications(c gitInvocation, dir string) []publication {
	names := newBranchNames(c)
	if len(names) == 0 {
		return nil
	}
	repo := g.publicRepoAt(dir)
	if repo == "" {
		return nil
	}
	var pubs []publication
	for _, name := range names {
		pubs = append(pubs, publication{
			action: "git " + c.sub, repo: repo, where: "branch name " + name, text: name,
		})
	}
	return pubs
}

// branchListingFlags are the `git branch` forms that list, delete, move, or
// configure rather than create.
var branchListingFlags = []string{
	"-d", "-D", "--delete", "-m", "-M", "--move", "-c", "-C", "--copy",
	"-l", "--list", "-a", "--all", "-r", "--remotes", "-u", "--set-upstream-to",
	"--unset-upstream", "--edit-description", "--show-current",
}

// newBranchNames extracts the branch names a git invocation would create.
func newBranchNames(c gitInvocation) []string {
	switch c.sub {
	case "checkout":
		return flagValues(c.args, "-b", "-B", "--orphan")
	case "switch":
		return flagValues(c.args, "-c", "-C", "--create", "--force-create", "--orphan")
	case "worktree":
		if len(c.args) > 0 && c.args[0] == "add" {
			return flagValues(c.args[1:], "-b", "-B")
		}
	case "branch":
		if hasFlag(c.args, branchListingFlags...) {
			return nil
		}
		if pos := positionals(c.args); len(pos) > 0 {
			return pos[:1]
		}
	}
	return nil
}

// outgoingLogLimit bounds the commit-message scan on a push. A branch with
// more new commits than this is not what an agent session produces, and a
// hook has to stay fast.
const outgoingLogLimit = "200"

// pushPublications covers `git push`: the names of the refs being pushed
// and the messages of the commits the remote does not have yet. Deletions
// publish nothing (they remove a name). The base for "new commits" is the
// remote-tracking ref of the pushed branch when it exists, else the
// remote's HEAD; with neither, only ref names are checked.
func (g *PublishInternalNames) pushPublications(c gitInvocation, dir string) []publication {
	push := parsePushArgs(c)
	if push.del {
		return nil
	}
	remote, upstreamBranch := push.remote, ""
	if remote == "" {
		remote, upstreamBranch = g.pushDefault(dir)
	}
	repo := g.publicRemote(dir, remote)
	if repo == "" {
		return nil
	}
	action := "git push " + remote
	if push.explicit {
		action += " " + strings.Join(push.refspecs, " ")
	}
	var pubs []publication
	add := func(where, text string) {
		pubs = append(pubs, publication{action: action, repo: repo, where: where, text: text})
	}
	for _, ref := range g.pushedRefs(push, dir, upstreamBranch) {
		add(ref.kind+" name "+ref.name, ref.name)
		if ref.local == "" {
			continue
		}
		base := g.pushBase(dir, remote, ref.name)
		if base == "" {
			continue
		}
		for _, commit := range g.outgoingCommits(dir, base, ref.local) {
			add("commit "+commit.sha+" message", commit.message)
		}
	}
	return pubs
}

// pushedRef is one ref a push would create or update on the remote: its
// name there, the local ref holding the commits (empty for --all/--tags
// sweeps, which check names only), and whether it is a branch or a tag.
type pushedRef struct {
	name  string
	local string
	kind  string // "branch" or "tag"
}

// pushedRefs resolves what a push sends: explicit refspecs, the current
// branch for a bare push, or every local branch and tag for the sweep
// flags.
func (g *PublishInternalNames) pushedRefs(push gitPush, dir, upstreamBranch string) []pushedRef {
	var refs []pushedRef
	if push.all || push.mirror {
		for _, name := range g.localRefs(dir, "refs/heads") {
			refs = append(refs, pushedRef{name: name, kind: "branch"})
		}
	}
	if push.tags || push.mirror {
		for _, name := range g.localRefs(dir, "refs/tags") {
			refs = append(refs, pushedRef{name: name, kind: "tag"})
		}
	}
	if push.all || push.mirror {
		return refs
	}
	if !push.explicit {
		if push.tags {
			return refs
		}
		name := upstreamBranch
		if name == "" {
			name = g.git(dir, "rev-parse", "--abbrev-ref", "HEAD")
		}
		if name == "" || name == "HEAD" {
			return refs
		}
		return append(refs, pushedRef{name: name, local: "HEAD", kind: "branch"})
	}
	for _, spec := range push.refspecs {
		if ref, ok := g.parseRefspec(dir, spec); ok {
			refs = append(refs, ref)
		}
	}
	return refs
}

// parseRefspec reads one push refspec into the ref it updates. A refspec
// with an empty source (":branch") deletes and is skipped; HEAD resolves to
// the current branch name.
func (g *PublishInternalNames) parseRefspec(dir, spec string) (pushedRef, bool) {
	spec = strings.TrimPrefix(spec, "+")
	src, dst, hasDst := strings.Cut(spec, ":")
	if src == "" {
		return pushedRef{}, false
	}
	name := src
	if hasDst && dst != "" {
		name = dst
	}
	kind := "branch"
	if strings.HasPrefix(name, "refs/tags/") || strings.HasPrefix(src, "refs/tags/") {
		kind = "tag"
	}
	name = strings.TrimPrefix(strings.TrimPrefix(name, "refs/heads/"), "refs/tags/")
	if name == "HEAD" {
		name = g.git(dir, "rev-parse", "--abbrev-ref", "HEAD")
		if name == "" || name == "HEAD" {
			return pushedRef{}, false
		}
	}
	return pushedRef{name: name, local: src, kind: kind}, true
}

// pushDefault resolves where a bare `git push` goes: the branch's push
// upstream when configured (remote and remote branch), else origin and the
// current branch.
func (g *PublishInternalNames) pushDefault(dir string) (remote, branch string) {
	upstream := g.git(dir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{push}")
	if remote, branch, ok := strings.Cut(upstream, "/"); ok && remote != "" && branch != "" {
		return remote, branch
	}
	return "origin", ""
}

// pushBase finds the commit the remote already has for a pushed branch: its
// remote-tracking ref, else the remote's HEAD. "" means unknown, and then
// commit messages are not scanned rather than scanning all of history.
func (g *PublishInternalNames) pushBase(dir, remote, branch string) string {
	for _, ref := range []string{
		"refs/remotes/" + remote + "/" + branch,
		"refs/remotes/" + remote + "/HEAD",
	} {
		if g.git(dir, "rev-parse", "--verify", "--quiet", ref) != "" {
			return ref
		}
	}
	return ""
}

// outgoingCommit is one commit the push would publish.
type outgoingCommit struct {
	sha     string
	message string
}

// outgoingCommits lists the commits in base..local with their full
// messages, NUL-separated so a message may span lines.
func (g *PublishInternalNames) outgoingCommits(dir, base, local string) []outgoingCommit {
	out := g.git(dir, "log", "-z", "--format=%h%n%B", "-n", outgoingLogLimit, base+".."+local)
	var commits []outgoingCommit
	for record := range strings.SplitSeq(out, "\x00") {
		sha, message, _ := strings.Cut(strings.TrimSpace(record), "\n")
		if sha == "" {
			continue
		}
		commits = append(commits, outgoingCommit{sha: sha, message: message})
	}
	return commits
}

// localRefs lists the short names under a ref namespace (refs/heads,
// refs/tags).
func (g *PublishInternalNames) localRefs(dir, namespace string) []string {
	out := g.git(dir, "for-each-ref", "--format=%(refname:short)", namespace)
	return strings.Fields(out)
}

// --- gh -------------------------------------------------------------------

// ghInvocation is one parsed `gh` call: the command group (pr, issue, api),
// its subcommand (create, comment; the endpoint for api), and every token
// after `gh`.
type ghInvocation struct {
	group string
	sub   string
	args  []string
}

// ghPublishing lists the gh subcommands that put text on github.com. A nil
// list means every subcommand of the group publishes (api). Anything else
// (view, list, checkout, status, diff) reads.
var ghPublishing = map[string][]string{
	"pr":      {"create", "edit", "comment", "review", "merge", "close", "reopen"},
	"issue":   {"create", "edit", "comment", "close", "reopen", "develop"},
	"release": {"create", "edit", "upload"},
	"repo":    {"create", "edit", "rename"},
	"gist":    {"create", "edit", "rename"},
	"label":   {"create", "edit"},
	"api":     nil,
}

// ghNewAlias are the groups whose create gh also runs as `new`, as `gh
// <group> create --help` lists under ALIASES (gh 2.106).
var ghNewAlias = wordSet("pr issue release repo gist")

// parseGh reads the tokens after `gh`: the first two non-flag tokens are
// the group and subcommand, with the value of a -R or --repo before either
// left out (ghPositionals) and gh's `new` alias read as create. ok is false
// when no group follows.
func parseGh(tokens []string) (ghInvocation, bool) {
	pos := ghPositionals(tokens)
	if len(pos) == 0 {
		return ghInvocation{}, false
	}
	c := ghInvocation{group: pos[0], args: tokens}
	if len(pos) > 1 {
		c.sub = pos[1]
	}
	if c.sub == "new" && ghNewAlias[c.group] {
		c.sub = "create"
	}
	return c, true
}

// ghPositionals is positionals with the value of each `-R <repo>` and
// `--repo <repo>` left out: gh reads the flag before the group as well as
// after it, so `gh -R o/r pr create` names group pr. `--repo=o/r` and
// `-Ro/r` are one flag token already.
func ghPositionals(tokens []string) []string {
	var pos []string
	for i := 0; i < len(tokens); i++ {
		switch tok := tokens[i]; {
		case tok == "-R" || tok == "--repo":
			i++
		case !strings.HasPrefix(tok, "-"):
			pos = append(pos, tok)
		}
	}
	return pos
}

// publishes reports whether the invocation is one of the publishing
// subcommands.
func (c ghInvocation) publishes() bool {
	subs, ok := ghPublishing[c.group]
	if !ok {
		return false
	}
	return subs == nil || slices.Contains(subs, c.sub)
}

// label names the invocation in a deny reason.
func (c ghInvocation) label() string {
	if c.group == "api" || c.sub == "" {
		return "gh " + c.group
	}
	return "gh " + c.group + " " + c.sub
}

// ghPublications covers the gh CLI: the invocation's own text (title, body,
// head, tag, heredoc bodies are all in the command) plus the files it
// reads text from and the ones it attaches, out of the check's files
// budget.
func (g *PublishInternalNames) ghPublications(
	command string,
	c ghInvocation,
	cwd string,
	files *fileBudget,
) []publication {
	if !c.publishes() {
		return nil
	}
	repo, public := g.ghTarget(c, cwd)
	if !public {
		return nil
	}
	pubs := []publication{{action: c.label(), repo: repo, where: "command text", text: command}}
	for _, file := range slices.Concat(c.files(), c.attachments()) {
		body, read := g.readReferenced(files, cwd, file)
		pubs = append(pubs, referencedPublication(c.label(), repo, "file "+file, body, read)...)
	}
	return pubs
}

// ghTarget resolves which repo a gh call writes to and whether it is public
// and unexempted: the -R/--repo flag first, then the repo the call names
// itself (a `repos/{owner}/{repo}` api endpoint, the OWNER/REPO argument of
// `repo create`), then the cwd's origin. Resolving the named repo matters
// for an org that lives on github.com but is internal: its allow_repos
// wildcard can only exempt a call whose target is known. Before the cwd
// fallback comes the public-by-nature floor: a gist, an api call on the
// gists endpoints, or a repo created without --private/--internal is
// public whatever the cwd's origin is, so it is guarded under both modes.
// With no repo resolved, an api call or a `repo create` follows
// unknownTargetGuarded, and any other call is unguarded. A --hostname other
// than github.com exempts any call the way an internal remote does: it is
// checked right after -R/--repo, before the named repo and the floor.
func (g *PublishInternalNames) ghTarget(c ghInvocation, cwd string) (repo string, public bool) {
	if v, ok := c.flagValue("-R", "--repo"); ok {
		repo = ghRepoArg(v)
		return repo, g.guarded(repo)
	}
	if host, ok := c.flagValue("--hostname"); ok && host != "github.com" {
		return "", false
	}
	if repo = c.namedRepo(); repo != "" {
		return repo, g.guarded(repo)
	}
	if c.publicByNature() {
		return "", true
	}
	if repo = gitloc.CanonicalRepo(g.git(cwd, "remote", "get-url", "origin")); repo != "" {
		return repo, g.guarded(repo)
	}
	switch c.group {
	case "gist", "api":
		return "", g.unknownTargetGuarded()
	case "repo":
		return "", c.sub == "create" && g.unknownTargetGuarded()
	}
	return "", false
}

// publicByNature reports whether the call's target is public whatever repo
// list the config carries: a gist (secret gists are unlisted, not private),
// an api call on the gists endpoints, or a repo created without --private
// or --internal. Every positional is checked for the gists endpoint, not
// just the parsed subcommand, because `gh api -X POST gists` puts the
// method where the endpoint usually sits. Other api endpoints stay out of
// the floor on purpose: the whole command text is scanned, so guarding
// `gh api orgs/<org>/...` would deny every call into an internal org
// (docs/adr/0015).
func (c ghInvocation) publicByNature() bool {
	switch c.group {
	case "gist":
		return true
	case "api":
		for _, arg := range positionals(c.args)[1:] {
			if apiPath(arg)[0] == "gists" {
				return true
			}
		}
	case "repo":
		return c.sub == "create" && !hasFlag(c.args, "--private", "--internal")
	}
	return false
}

// namedRepo returns the canonical repo a gh call names in its own
// arguments: the `repos/{owner}/{repo}` prefix of an api endpoint, or the
// OWNER/REPO argument of `repo create`. "" when the call names none.
func (c ghInvocation) namedRepo() string {
	switch {
	case c.group == "api":
		if parts := apiPath(c.sub); len(parts) >= 3 && parts[0] == "repos" {
			return ghRepoArg(parts[1] + "/" + parts[2])
		}
	case c.group == "repo" && c.sub == "create":
		if pos := positionals(c.args); len(pos) > 2 && strings.Contains(pos[2], "/") {
			return ghRepoArg(pos[2])
		}
	}
	return ""
}

// apiPath splits a gh api endpoint argument into its path segments, with
// the full API URL form and a leading slash stripped. Never empty: "" and
// "/" both split to one empty segment.
func apiPath(arg string) []string {
	path := strings.TrimPrefix(arg, "https://api.github.com/")
	return strings.Split(strings.TrimPrefix(path, "/"), "/")
}

// ghRepoArg canonicalizes a -R value: OWNER/REPO (github.com implied),
// HOST/OWNER/REPO, or a full URL.
func ghRepoArg(v string) string {
	if strings.Contains(v, "://") {
		return gitloc.CanonicalRepo(v)
	}
	v = strings.TrimSuffix(v, ".git")
	switch strings.Count(v, "/") {
	case 1:
		return "github.com/" + v
	case 2:
		return v
	}
	return ""
}

// files lists the paths a gh call reads text from: the file flags'
// values (ghFileFlags), `key=@path` field values, the file arguments of
// gist create, the file gist edit adds (--add) or takes the new text from
// (the operand after the gist), and the asset files of release create and
// upload, after the tag. The flag values and the operands come from one
// reading of the call's words (readArgs), so no word is taken for neither.
func (c ghInvocation) files() []string {
	a := c.readArgs()
	files := a.valuesOf(ghFileFlags...)
	for _, tok := range c.args {
		if _, path, ok := strings.Cut(tok, "=@"); ok && path != "" {
			files = append(files, path)
		}
	}
	switch {
	case c.group == "gist" && c.sub == "create":
		if len(a.operands) > 2 {
			files = append(files, a.operands[2:]...)
		}
	case c.group == "gist" && c.sub == "edit":
		files = append(files, a.valuesOf("-a", "--add")...)
		if len(a.operands) > 3 {
			files = append(files, a.operands[3])
		}
	case c.group == "release" && (c.sub == "create" || c.sub == "upload"):
		if len(a.operands) > 3 {
			for _, asset := range a.operands[3:] {
				files = append(files, assetFile(asset))
			}
		}
	}
	return files
}

// attachments lists the files a gh call uploads with --attach (pr and
// issue create, edit and comment). gh reads a value as <file>#<alt text>:
// the whole value when that file exists, else the longest part before a #
// that does (gh 2.106, attachments.SplitFileArg). Every candidate is listed,
// longest first, since a missing file is skipped: the one gh uploads is read
// whichever it is. gh takes the type from the extension alone and uploads
// the bytes as they are, so an attachment is read like a release asset.
// files leaves them out because the em-dash hint reads files() as text.
func (c ghInvocation) attachments() []string {
	var files []string
	for _, v := range c.readArgs().valuesOf("--attach") {
		files = append(files, v)
		for i := strings.LastIndex(v, "#"); i > 0; i = strings.LastIndex(v[:i], "#") {
			files = append(files, v[:i])
		}
	}
	return files
}

// flagValue returns the value the first of the flags is given in the call
// (readArgs).
func (c ghInvocation) flagValue(flags ...string) (string, bool) {
	values := c.readArgs().valuesOf(flags...)
	if len(values) == 0 {
		return "", false
	}
	return values[0], true
}

// assetFile is the file a release asset argument names: gh reads the text
// from a `#` past the first character as the asset's display label.
func assetFile(arg string) string {
	if i := strings.IndexByte(arg, '#'); i > 0 {
		return arg[:i]
	}
	return arg
}

// --- shared token helpers -------------------------------------------------

// maxReferencedBytes is how much text one check reads from the files a
// command names, all of them together, in the order the command names
// them. Each blocked name is matched over all the text on its own, so the
// cost grows with the name set as well, and this bound keeps a call that
// names a large file, or many, well inside the hook's timeout. A file it
// stops belt from reading in full denies (readReferenced).
const maxReferencedBytes = 256 << 10

// fileBudget is what one check has left of maxReferencedBytes, and what it
// made of each file it read, by resolved path.
type fileBudget struct {
	left int64
	read map[string]referencedFile
}

// referencedFile is one file's reading: its text and what it was.
type referencedFile struct {
	body string
	read fileRead
}

func newFileBudget() *fileBudget {
	return &fileBudget{left: maxReferencedBytes, read: map[string]referencedFile{}}
}

// fileRead is what readReferenced made of a file a command names.
type fileRead int

const (
	fileSkipped    fileRead = iota // nothing to scan: missing, a folder, /dev/null, or a known binary
	fileText                       // read whole, within the budget
	fileOver                       // a file past what is left of the budget
	fileFailed                     // a regular file belt could not read
	fileNotRegular                 // a FIFO, a socket or a device, never opened
	fileDescriptor                 // a process substitution, or a path under /dev or /proc, never opened
)

// readReferenced reads the file a command names with word, resolved
// against dir, out of what is left of the check's budget. A process
// substitution (processSubstitution) and a clean path specialPath names are
// fileDescriptor, and are never opened or looked at: /dev/stdin, /dev/fd/N
// and /proc/<pid>/fd/N name a descriptor of the process that opens them,
// so belt would find its own and not the one the shell hands the command,
// and any other path under /dev or /proc but /dev/null is a device or a
// file of the process table. A missing file (or "-" for stdin)
// contributes nothing: the same command may be creating it, and its text
// is then in the command. Nor do a folder, which gh and git fail to read,
// and /dev/null, which reads empty. A FIFO, a socket or another device is
// never opened, since a read of one may never end, and is fileNotRegular:
// whatever writes into it may publish anything, so the check denies. A
// file in a binary format belt knows (knownBinary) is neither scanned nor
// charged, and only as much of it is read as its header check needs. Any
// other file is scanned byte for byte, as it is published, a NUL, an
// uncompressed tar or an unknown format included, and its decoded text as
// well (referencedText). One longer than what is left is
// fileOver, and a regular file belt fails to read is fileFailed: belt
// cannot tell what it holds, so the check denies. A file named again gets
// its first reading back, with no read and no charge, so a call that names
// one file many times costs one read.
func (g *PublishInternalNames) readReferenced(b *fileBudget, dir, word string) (string, fileRead) {
	if processSubstitution(word) {
		return "", fileDescriptor
	}
	path, ok := ReferencedPath(dir, word)
	if !ok {
		return "", fileSkipped
	}
	path = filepath.Clean(path)
	if specialPath(path) != "" {
		return "", fileDescriptor
	}
	if f, ok := b.read[path]; ok {
		return f.body, f.read
	}
	body, read := g.readNew(b, path)
	b.read[path] = referencedFile{body: body, read: read}
	return body, read
}

// processSubstitution reports whether a file word the walk gives is a
// process substitution, which the shell swaps for a path before the
// command runs: bash and zsh put /dev/fd/N in place of a <( ) or >( )
// anywhere in the word (`/<(cat x)` is //dev/fd/63), and zsh puts a
// temporary file in place of a =( ) that starts a word, which the walk
// gives as the word = before a subshell. A file literally named = is taken
// for one too, and denies.
func processSubstitution(word string) bool {
	return word == "=" || strings.Contains(word, "<(") || strings.Contains(word, ">(")
}

// readNew is readReferenced's reading of a file the check has not read.
func (g *PublishInternalNames) readNew(b *fileBudget, path string) (string, fileRead) {
	f, err := g.openFile(path)
	switch {
	case errors.Is(err, errNotOpened):
		return "", fileSkipped
	case errors.Is(err, errSpecialFile):
		return "", fileNotRegular
	case err != nil:
		return "", fileFailed
	}
	defer func() { _ = f.Close() }()
	size := f.Size()
	switch {
	case knownBinary(f, size):
		return "", fileSkipped
	case size > b.left:
		return "", fileOver
	}
	body, err := io.ReadAll(io.NewSectionReader(f, 0, b.left+1))
	switch {
	case err != nil:
		return "", fileFailed
	case int64(len(body)) > b.left:
		return "", fileOver
	}
	b.left -= int64(len(body))
	return referencedText(body), fileText
}

// referencedPublication is the publication of the file a command names,
// when it has one to scan: its text, or none when belt did not read it
// (publication.unread).
func referencedPublication(action, repo, where, body string, read fileRead) []publication {
	switch read {
	case fileText:
		return []publication{{action: action, repo: repo, where: where, text: body}}
	case fileOver, fileFailed, fileNotRegular, fileDescriptor:
		return []publication{{action: action, repo: repo, where: where, unread: true, read: read}}
	}
	return nil
}

// ReferencedPath resolves a file path a command names against dir: ~
// expanded, absolute kept, relative joined onto dir. ok is false for "",
// "-" (stdin), and a relative path from an unknown dir.
func ReferencedPath(dir, path string) (string, bool) {
	switch {
	case path == "" || path == "-":
		return "", false
	case strings.HasPrefix(path, "~"):
		return config.ExpandHome(path), true
	case filepath.IsAbs(path):
		return path, true
	case dir == "":
		return "", false
	}
	return filepath.Join(dir, path), true
}

// GhCall is one gh invocation in a shell command, placed in the directory
// it runs in by the same cd-tracking walk the git guards use. Exported for
// the em-dash hint, which watches the same publishing calls this guard
// scans.
type GhCall struct {
	Group string   // pr, issue, api, ...
	Sub   string   // create, edit, comment; for api, the endpoint
	Args  []string // every token after gh
	Dir   string   // "" when only a shell can name the directory
}

// GhCalls returns every gh invocation in a shell command, one per segment.
func GhCalls(command, cwd string) []GhCall {
	var calls []GhCall
	walkSegments(command, cwd, func(tokens []string, dir string) {
		for i, tok := range tokens {
			if tok != "gh" {
				continue
			}
			if c, ok := parseGh(tokens[i+1:]); ok {
				calls = append(calls, GhCall{Group: c.group, Sub: c.sub, Args: c.args, Dir: dir})
			}
			return
		}
	})
	return calls
}

// Files lists the paths the call reads text from, as written (see
// ghInvocation.files). Resolve them with ReferencedPath.
func (c GhCall) Files() []string {
	return ghInvocation{group: c.Group, sub: c.Sub, args: c.Args}.files()
}

// FlagValues returns every value the call gives any of the flags, read as
// gh reads its words (readArgs).
func (c GhCall) FlagValues(flags ...string) []string {
	return ghInvocation{group: c.Group, sub: c.Sub, args: c.Args}.readArgs().valuesOf(flags...)
}

// errNotOpened is openReferenced's error for a path that holds nothing to
// publish: a missing file, a folder or /dev/null.
var errNotOpened = errors.New("nothing to read")

// errSpecialFile is openReferenced's error for a FIFO, a socket or a device
// other than /dev/null, which belt never opens.
var errSpecialFile = errors.New("not a regular file")

// referencedReader is a file the publish guard reads: what it holds at an
// offset, and its size.
type referencedReader interface {
	io.ReaderAt
	io.Closer
	Size() int64
}

// sizedFile is an open regular file with the size it had when belt opened
// it.
type sizedFile struct {
	*os.File
	size int64
}

func (f sizedFile) Size() int64 { return f.size }

// openReferenced is the real openFile backend: the regular file at path. A
// FIFO, a socket or a device is never opened, since a read of one may never
// end (openRegularFile), and gives the error unopened says.
func openReferenced(path string) (referencedReader, error) {
	f, err := openRegularFile(path)
	if errors.Is(err, errNotRegular) {
		return nil, unopened(path)
	}
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return sizedFile{File: f, size: fi.Size()}, nil
}

// unopened is openReferenced's error for a path openRegularFile opened
// nothing at, from a look that opens nothing. A missing file and a folder
// are errNotOpened, since gh and git fail to read them and publish nothing,
// and so is /dev/null, known by its identity and not its name
// (os.SameFile), which reads empty. Anything else there is errSpecialFile:
// a FIFO, a socket or another device, and a file swapped in between the
// two looks.
func unopened(path string) error {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return errNotOpened
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, null) {
		return errNotOpened
	}
	return errSpecialFile
}

// hasFlag reports whether any of the flags appears among the args, in bare
// or =value form.
func hasFlag(args []string, flags ...string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if slices.Contains(flags, arg) || slices.Contains(flags, name) {
			return true
		}
	}
	return false
}

// flagValues returns every value given to any of the flags, in order.
func flagValues(args []string, flags ...string) []string {
	var values []string
	for i := 0; i < len(args); i++ {
		if slices.Contains(flags, args[i]) {
			if i+1 < len(args) {
				values = append(values, args[i+1])
				i++
			}
			continue
		}
		name, value, ok := strings.Cut(args[i], "=")
		if ok && strings.HasPrefix(name, "--") && slices.Contains(flags, name) {
			values = append(values, value)
		}
	}
	return values
}

// positionals returns the non-flag tokens. Flags with a separate value are
// not modelled here; callers that need a value read it with flagValues.
func positionals(args []string) []string {
	var pos []string
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			pos = append(pos, arg)
		}
	}
	return pos
}
