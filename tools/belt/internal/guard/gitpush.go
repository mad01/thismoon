package guard

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mad01/thismoon/kit/gitloc"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// GitPushMainID identifies the git-push-to-default-branch guard.
const GitPushMainID = "git-push-main"

var defaultBranches = map[string]bool{"main": true, "master": true}

// GitPushMain blocks `git push` to main/master unless the target repository
// is on the guard's allow_repos allowlist. A machine class where direct
// pushes are fine (a personal machine, say) disables the guard in its
// rendered config; everywhere else, and on a machine with no config at all,
// pushes to the default branch are denied (docs/adr/0010).
type GitPushMain struct {
	cfg config.Config
	// resolveBranch returns the current branch of the repo at dir, or ""
	// when it cannot be determined. Injectable for tests.
	resolveBranch func(dir string) string
	// resolveRepo returns the canonical host/owner/repo the repo at dir
	// pushes to through origin (e.g. github.com/mad01/dotfiles), or "" when
	// it cannot be determined. Injectable for tests.
	resolveRepo func(dir string) string
	// resolvePushRemote returns the remote a bare push of branch goes to
	// from the repo at dir, or "" when it cannot be determined. Injectable
	// for tests.
	resolvePushRemote func(dir, branch string) string
	// resolveHasBranch reports whether the repo at dir has the local branch
	// name (pushHeads.verify). Injectable for tests.
	resolveHasBranch func(dir, name string) bool
	// resolveInRepo reports whether dir is inside a git repository
	// (opaqueDenial). Injectable for tests.
	resolveInRepo func(dir string) bool
	// resolvePushConfig reads the config git maps a push from dir through
	// (pushConfig). Injectable for tests.
	resolvePushConfig func(dir string) pushConfig
}

// NewGitPushMain builds the guard with the real git-backed resolvers.
func NewGitPushMain(cfg config.Config) *GitPushMain {
	return &GitPushMain{
		cfg:               cfg,
		resolveBranch:     gitCurrentBranch,
		resolveRepo:       canonicalPushRepoAt,
		resolvePushRemote: gitPushRemote,
		resolveHasBranch:  gitHasBranch,
		resolveInRepo:     gitInRepo,
		resolvePushConfig: gitPushConfig,
	}
}

func (g *GitPushMain) ID() string    { return GitPushMainID }
func (g *GitPushMain) Event() string { return EventBash }

// Check scans every git push in the command (compound commands included) and
// denies when one targets main or master. Each push is judged in the
// directory it runs in (gitCommandsAt tracks `cd`/`pushd` and resolves `git
// -C`), not the session cwd. Without that, `cd <other-repo> && git push
// origin main` from an exempt repo's cwd would be checked against the exempt
// repo and wrongly allowed. A variable the command sets to a literal path
// resolves to that path first (`S=~/repo; git -C $S push`), but only when
// nothing in the command could leave it empty or change it
// (resolveLiteralVars). A cd or git -C whose target still cannot be resolved
// without a shell leaves the directory unknown, and checkPush then fails
// closed instead of guessing. A push wrapped in a subshell, a substitution,
// a shell's -c script or eval is judged like a plain one (walkCommands). A
// refspec variable the command sets to the current branch in the one shape
// branchVars vouches for reads as the current branch.
func (g *GitPushMain) Check(in Input) *Denial {
	var pushes []gitPush
	for _, c := range gitCommandsAt(in.Command, in.Cwd, "push") {
		pushes = append(pushes, parsePushArgs(c))
	}
	vars := branchVars(in.Command, pushes)
	for _, push := range pushes {
		push.branchVars = vars
		if d := g.checkPush(push); d != nil {
			return d
		}
	}
	return nil
}

// checkPush judges one push against the directory it runs in. An empty
// push.dir means that directory could not be determined, and the push is
// handed to unknownDirDenial rather than resolved against a guessed location
// (docs/adr/0058).
// So is a push that needs the current branch where git cannot read one: the
// shell may not be in that directory at all, after a cd that failed before a
// `;` or one that found its target through CDPATH, and a push from a
// directory with no repository fails anyway. A push from code the reader
// could not follow goes to unreadDenial, and one with an option, value or
// remote only a shell can resolve to shellWordDenial. A git checkout or
// switch earlier in the command may leave another branch checked out, so the
// push is judged on each branch it may find (pushHeads.candidates). In an
// exempt repo those switches never turn an allow into a denial: a push they
// would deny is judged on the branch git reads, as if the command had no
// switch. A push the config git reads at push time may send elsewhere
// (gitPush.mayBeMapped) reads that config once, for mappedDenial.
func (g *GitPushMain) checkPush(push gitPush) *Denial {
	switch {
	case push.opaque.what != "":
		return g.opaqueDenial(push)
	case push.unread:
		return unreadDenial(push)
	case push.shellWord != "":
		return shellWordDenial(push.shellWord)
	case push.dir == "":
		return unknownDirDenial(push)
	}
	if push.mayBeMapped() {
		cfg := g.resolvePushConfig(push.dir)
		push.mapConfig = &cfg
	}
	push.heads = push.heads.verified(
		func(name string) bool { return g.resolveHasBranch(push.dir, name) },
	)
	for _, head := range push.heads.candidates() {
		d := g.checkPushOn(push, head)
		if d != nil && len(push.heads.switched) > 0 && g.pushExempt(push.dir) {
			return g.checkPushOn(push, pushHead{fromRepo: true})
		}
		if d != nil {
			return d
		}
	}
	return nil
}

// checkPushOn judges a push with head as the current branch: the one git
// reads in the push directory, or one a checkout or switch moved to. One the
// guard could not read is unreadSwitchDenial; one on a default branch goes to
// defaultBranchDenial. A push that sweeps branches it does not name goes to
// sweepDenial: one with no refspec first, whatever branch is checked out,
// and one with refspecs once they name no default branch outright. A push
// that names no default branch is then judged on where the persisted
// config sends it (mappedDenial).
func (g *GitPushMain) checkPushOn(push gitPush, head pushHead) *Denial {
	if push.sweep != "" && !push.explicit {
		return g.sweepDenial(push, head)
	}
	noBranch, current := false, ""
	branch, unsure := push.targetBranch(func() string {
		current = head.name
		if head.fromRepo {
			current = g.resolveBranch(push.dir)
		}
		noBranch = current == ""
		return current
	})
	switch {
	case noBranch && !head.fromRepo:
		return unreadSwitchDenial(head.move)
	case noBranch:
		return unknownDirDenial(push)
	case unsure != "":
		return unsureRefDenial(unsure)
	case defaultBranches[branch]:
		return g.defaultBranchDenial(push, head, branch, current)
	case push.sweep != "":
		return g.sweepDenial(push, head)
	}
	return g.mappedDenial(push, current)
}

// mappedDenial decides a push the config read before the command may send
// to a default branch it does not name (pushConfig.mapsToDefault), or one
// whose config belt could not read. It is judged like `git push origin
// main`: denied unless the repo is exempt and the push plainly goes to
// origin. current is the branch a bare push sends.
func (g *GitPushMain) mappedDenial(push gitPush, current string) *Denial {
	if push.mapConfig == nil {
		return nil
	}
	why := push.mapConfig.mapsToDefault(push, current)
	switch {
	case why == "":
		return nil
	case !g.pushExempt(push.dir):
		return Reasonf(
			GitPushMainID,
			"%s, so git may send this push to main or master, and direct pushes to the default "+
				"branch are never allowed here. Name the destination after a colon: "+
				"git push origin <branch>:<branch>.",
			why,
		)
	case !g.toPlainOrigin(push, current):
		return originOnlyDenial(
			"a push the git config may send to main or master",
			"git push origin <branch>",
		)
	}
	return nil
}

// defaultBranchDenial decides a push that lands on the default branch
// branch. When that is the current branch, the reason says where it comes
// from: a switch moved there (switchedDefaultDenial), or git reads it and a
// switch before the push could not be sure (unsureSwitchDenial). An exempt
// repo allows the push when it plainly goes to origin.
func (g *GitPushMain) defaultBranchDenial(
	push gitPush,
	head pushHead,
	branch, current string,
) *Denial {
	if !head.fromRepo && current == branch {
		return switchedDefaultDenial(branch, head.move)
	}
	switch exempt := g.pushExempt(push.dir); {
	case !exempt && current == branch && len(push.heads.switched) > 0:
		return unsureSwitchDenial(branch, push.heads)
	case !exempt:
		return Reasonf(
			GitPushMainID,
			"pushing to %q is blocked on this machine (direct pushes to the default branch are never allowed here). "+
				"Create a feature branch and open a PR instead: git checkout -b <branch> && git push -u origin <branch>.",
			branch,
		)
	case !g.toPlainOrigin(push, current):
		return originOnlyDenial(fmt.Sprintf("pushing to %q", branch), "git push origin "+branch)
	}
	return nil
}

// sweepDenial decides a push that may update a default branch without
// naming one (gitPush.sweep). It is judged like `git push origin main`:
// denied unless the repo is exempt and the push plainly goes to origin. A
// bare push goes to the remote git picks for head, the branch checked out.
func (g *GitPushMain) sweepDenial(push gitPush, head pushHead) *Denial {
	if !g.pushExempt(push.dir) {
		return Reasonf(
			GitPushMainID,
			"%s may make this push update branches it does not name, main or master among them, "+
				"and direct pushes to the default branch are never allowed here. Push one branch "+
				"by name instead: git push -u origin <branch>.",
			push.sweep,
		)
	}
	current := head.name
	if head.fromRepo {
		current = g.resolveBranch(push.dir)
	}
	if !g.toPlainOrigin(push, current) {
		plain := "git push origin <branch>"
		switch {
		case push.mirror:
			plain = "git push --mirror origin"
		case push.all:
			plain = "git push --all origin"
		}
		return originOnlyDenial("pushing with "+push.sweep, plain)
	}
	return nil
}

// originOnlyDenial decides a default-branch push in an exempt repo that does
// not plainly go to origin (toPlainOrigin). what names the push, and plain is
// the form the exemption covers.
func originOnlyDenial(what, plain string) *Denial {
	return Reasonf(
		GitPushMainID,
		"%s is blocked: this repo's direct-push exemption covers a push to its origin remote "+
			"only, with no -c, --config-env, --repo, sudo, or GIT_CONFIG*, GIT_SSH*, HOME or "+
			"XDG_CONFIG_HOME override. Push with a plain `%s`.",
		what,
		plain,
	)
}

// shellWordDenial decides a push with a word outside its refspecs that only
// a shell can resolve (gitPush.shellWord). It may turn into --mirror, --all,
// a remote with a refspec, or no word at all, so the push is denied
// wherever it runs.
func shellWordDenial(word string) *Denial {
	return Reasonf(
		GitPushMainID,
		"cannot tell what %s gives git push: a variable, substitution, quote, brace or glob in "+
			"an option or the remote may turn into --mirror, --all or a refspec that names main. "+
			"Write the options and the remote in plain text (git push -u origin <branch>).",
		word,
	)
}

// toPlainOrigin reports whether a push goes to the remote named origin with
// nothing in the command that could change where origin points: the
// exemption names the repo origin's push URL resolves to, so a URL, another
// remote, --repo, or a config override would push past that check. A bare
// push goes where git picks for current, the branch it pushes.
func (g *GitPushMain) toPlainOrigin(push gitPush, current string) bool {
	switch {
	case push.configured || push.repoFlag:
		return false
	case push.remote != "":
		return push.remote == "origin"
	}
	return g.resolvePushRemote(push.dir, current) == "origin"
}

// opaqueDenial decides a command that runs text the walk could not read
// (walkStep.opaque). An alias body belt cannot read, or text past what belt
// reads in one command, may push to a default branch from any branch, so it
// is denied wherever it runs, an exempt repo included. Scoped text (shell
// text printed into a shell from a variable or a command, anything but a
// printer piped into one, or an interpreter script that may run a push) is
// denied only where the guard would deny a default-branch push: in a repo
// (resolveInRepo) with no direct-push exemption, or in a directory belt
// cannot tell.
func (g *GitPushMain) opaqueDenial(push gitPush) *Denial {
	if !push.opaque.scoped {
		return Reasonf(
			GitPushMainID,
			"cannot read %s, so a git push in it cannot be checked. Write the push as a plain "+
				"command (git push origin <branch>), not through a git alias or text the command "+
				"builds and runs.",
			push.opaque.what,
		)
	}
	if push.dir != "" && (!g.resolveInRepo(push.dir) || g.pushExempt(push.dir)) {
		return nil
	}
	return Reasonf(
		GitPushMainID,
		"cannot read %s, so a git push in it cannot be checked in a repo that blocks direct "+
			"pushes. Write that text to a file and run it in a command of its own, or run the "+
			"command directly.",
		push.opaque.what,
	)
}

// gitInRepo reports whether dir is inside a git repository, one with no
// commit yet included (resolveInRepo), bounded by branchLookupTimeout.
func gitInRepo(dir string) bool {
	return gitInRepoWithin(dir, branchLookupTimeout)
}

// gitInRepoWithin runs `git rev-parse --git-dir` in the nearest directory on
// the way up from dir that exists, since a command may cd into a directory
// it creates first. Only git's own answer that this is not a git repository
// (exit 128 with that message) reads as outside a repo. Any other failure,
// such as a repo git refuses for its owner, git missing, or the timeout,
// reads as inside one, so the push guard fails closed.
func gitInRepoWithin(dir string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--git-dir")
	cmd.Dir = existingAncestor(dir)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = rootLookupGrace
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	notRepo := errors.As(err, &exit) && exit.ExitCode() == 128 && ctx.Err() == nil &&
		strings.Contains(stderr.String(), "not a git repository")
	return !notRepo
}

// rootLookupGrace bounds how long gitInRepoWithin waits for git's pipes to
// close after git exits, as kit/gitloc does.
const rootLookupGrace = 100 * time.Millisecond

// existingAncestor returns the nearest directory on the way up from dir
// that exists, dir itself when it does. An empty or relative dir stays as
// it is.
func existingAncestor(dir string) string {
	if !filepath.IsAbs(dir) {
		return dir
	}
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if info, err := os.Stat(d); (err == nil && info.IsDir()) || d == filepath.Dir(d) {
			return d
		}
	}
}

// unreadDenial decides a push the walk found in code readShell could not
// follow, so its words come from the token split and a quote may hide where
// it goes. It is denied unless its refspecs name non-default branches in
// plain words, which is safe wherever it runs. A push in a message read that
// way for bash 3.2 alone (gitPush.bash32) is told how to pass the message as
// data (bash32Hint) instead of how to write the push.
func unreadDenial(push gitPush) *Denial {
	plain := push.explicit && !slices.ContainsFunc(push.refspecs, func(s string) bool {
		return strings.ContainsAny(s, unresolvableChars+`\#`)
	})
	if plain && unknownDirDenial(push) == nil {
		return nil
	}
	fix := "Write the push as a plain command (git push origin <branch>), outside quotes and substitutions."
	if push.bash32 {
		fix = bash32Hint
	}
	return Reasonf(
		GitPushMainID,
		"cannot read this command's quoting or substitutions, so the push in it cannot be checked. %s",
		fix,
	)
}

// unknownDirDenial decides a push whose directory could not be determined: a
// cd, pushd, popd, or git -C before it with a target only a shell can
// resolve (cd -, a stack entry, a CDPATH search, a substitution, a variable
// resolveLiteralVars cannot vouch for), a cd the shell may not have run, a
// --git-dir/--work-tree or GIT_DIR and its siblings pointing git elsewhere,
// or a directory where git reads no branch (checkPush). Neither the current
// branch nor the repo can be resolved without running git somewhere it does
// not belong, so the push is denied unless its refspecs name a non-default
// branch outright and it sweeps no other branch (gitPush.sweep), which is
// safe wherever it runs.
func unknownDirDenial(push gitPush) *Denial {
	needsBranch := false
	branch, unsure := push.targetBranch(func() string {
		needsBranch = true
		return ""
	})
	if push.sweep == "" && !needsBranch && unsure == "" && !defaultBranches[branch] {
		return nil
	}
	return Reasonf(
		GitPushMainID,
		"cannot tell which repo this push runs in: its directory comes from a cd, pushd, popd, or "+
			"git -C only a shell can resolve (cd -, cd +1, a CDPATH search, a substitution, or a "+
			"variable belt cannot pin to one literal path), from a cd that may not have run, from "+
			"--git-dir, --work-tree, or GIT_DIR, or git reads no branch there. Use an absolute "+
			"path, ~, or $HOME in a plain cd or git -C, or a variable set to one of those at the "+
			"start of a plain command (S=~/repo; git -C $S push), so the target repo can be checked.",
	)
}

// retargetsPush reports whether one step can change where a push goes once
// it has run: a git config write (gitConfigWrites), a git remote add,
// set-url, rename or remove, a git branch upstream change, or a write into
// a git config file by other means (writesGitConfigFile).
func retargetsPush(s walkStep) bool {
	if writesGitConfigFile(s) {
		return true
	}
	c, ok := segmentGitCommand(s.tokens, s.dir)
	if s.prose || !ok {
		return false
	}
	switch c.sub {
	case "config":
		return gitConfigWrites(c.args)
	case "remote":
		return len(c.args) > 0 && remoteWrites[c.args[0]]
	case "branch":
		return slices.ContainsFunc(c.args, upstreamFlag)
	}
	return false
}

// writesGitConfigFile reports whether one step may write a git config file
// other than through a git subcommand: a redirection into one
// (gitConfigFile), or a command other than git that names one in its words
// or takes the output of one that does through a pipe (`grep -l x
// .git/config | xargs sed -i ...`). A command that only reads or prints
// (readOnlyCommand) writes through its redirections alone, and a comment or
// a heredoc body no shell runs (walkStep.prose) changes nothing.
func writesGitConfigFile(s walkStep) bool {
	if s.prose {
		return false
	}
	writes := append(slices.Clone(s.targets), redirectOperands(s.tokens)...)
	if slices.ContainsFunc(writes, func(t string) bool { return gitConfigFile(t, s.dir) }) {
		return true
	}
	if _, ok := segmentGitCommand(s.tokens, s.dir); ok {
		return false
	}
	words := stripWrappers(s.tokens)
	if len(words) == 0 || readOnlyCommand(words) {
		return false
	}
	return s.pipedConfig ||
		slices.ContainsFunc(words, func(w string) bool { return gitConfigFile(w, s.dir) })
}

// readOnlyCommands only read the files they name, or print their words.
var readOnlyCommands = wordSet("echo printf cat head tail less more grep rg ls stat wc diff file")

// readOnlyCommand reports whether words run a readOnlyCommands command. rg
// with --pre runs a command on each file, so it is no read.
func readOnlyCommand(words []string) bool {
	name := path.Base(words[0])
	if !readOnlyCommands[name] {
		return false
	}
	return name != "rg" || !slices.ContainsFunc(words, func(w string) bool {
		return strings.HasPrefix(w, "--pre")
	})
}

// remoteWrites are the git remote subcommands that change a remote.
var remoteWrites = wordSet("add set-url rename remove rm")

// upstreamFlag reports whether a git branch argument changes a branch's
// upstream, which a bare push may follow.
func upstreamFlag(arg string) bool {
	return arg == "-u" || arg == "--unset-upstream" || strings.HasPrefix(arg, "--set-upstream")
}

// gitConfigReadFlags make a git config call read only.
var gitConfigReadFlags = wordSet(`
	--get --get-all --get-regexp --get-urlmatch --get-color --get-colorbool -l --list
`)

// gitConfigWriteFlags make a git config call write.
var gitConfigWriteFlags = wordSet(`
	--add --replace-all --unset --unset-all --rename-section --remove-section -e --edit
`)

// gitConfigValueFlags are the git config options that take the next word as
// their value.
var gitConfigValueFlags = wordSet("-f --file --blob --type --default --comment --value")

// gitConfigWrites reports whether git config with these arguments may write:
// a write flag or subcommand, or two positionals (key and value). A read
// flag, the get and list subcommands, and a lone key only read.
func gitConfigWrites(args []string) bool {
	var positional []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case gitConfigWriteFlags[arg]:
			return true
		case gitConfigReadFlags[arg]:
			return false
		case gitConfigValueFlags[arg]:
			i++
		case !strings.HasPrefix(arg, "-"):
			positional = append(positional, arg)
		}
	}
	switch {
	case len(positional) == 0:
		return false
	case positional[0] == "get" || positional[0] == "list":
		return false
	}
	return len(positional) > 1
}

// gitConfigVars are the variables that name a git config file or the git
// directory, so a path built from one may be a config file.
var gitConfigVars = wordSet("GIT_CONFIG GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_DIR GIT_COMMON_DIR")

// gitDirFlags are the git rev-parse options that print the git directory.
var gitDirFlags = []string{"--git-dir", "--git-common-dir", "--git-path", "--absolute-git-dir"}

// gitConfigFile reports whether a word, a path relative to dir where it is
// relative, may name a git config file: anything under a .git directory, a
// .gitconfig, the XDG git/config, a file a GIT_CONFIG* variable names (in
// the word, or the value belt's own environment holds), or a path built from
// what rev-parse says the git directory is.
func gitConfigFile(word, dir string) bool {
	w := unquoteWord(word)
	switch {
	case w == "":
		return false
	case mentionsName(w, gitConfigVars),
		strings.Contains(w, "gitconfig"), strings.Contains(w, "git/config"),
		slices.ContainsFunc(gitDirFlags, func(f string) bool { return strings.Contains(w, f) }):
		return true
	}
	for _, name := range []string{"GIT_CONFIG", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM"} {
		if v := os.Getenv(name); v != "" && strings.Contains(w, v) {
			return true
		}
	}
	if dir != "" && !path.IsAbs(w) && !strings.HasPrefix(w, "~") {
		w = path.Join(dir, w)
	}
	return slices.Contains(strings.FieldsFunc(w, func(r rune) bool {
		return strings.ContainsRune("/ \t\n=,:;()<>{}[]$`|&", r)
	}), ".git")
}

// redirectOperands returns what the redirections in a token-walk command's
// tokens name (`>>f`, `>> f`, `2>f`).
func redirectOperands(tokens []string) []string {
	var out []string
	for i, tok := range tokens {
		redir, operandNext := redirection(tok)
		switch {
		case !redir:
		case operandNext && i+1 < len(tokens):
			out = append(out, tokens[i+1])
		case !operandNext:
			out = append(out, strings.TrimLeft(tok, "0123456789&<>|"))
		}
	}
	return out
}

// unsureRefDenial decides a push with a refspec word only a shell can
// resolve (targetBranch): it may name a default branch, or a colon and one,
// so the push is denied wherever it runs.
func unsureRefDenial(word string) *Denial {
	return Reasonf(
		GitPushMainID,
		"cannot tell which branch the refspec %s pushes to: a variable, substitution, $'...' "+
			"string, brace or glob may name main or master. Name the branch in plain text "+
			"(git push origin <branch>), or push the current branch as HEAD "+
			"(git push -u origin HEAD).",
		word,
	)
}

// pushExempt reports whether the repo at dir may take a direct default-
// branch push: the shared direct_main_repos list (this guard is one of its
// two readers, docs/adr/0013) or the guard's own allow_repos. Empty lists
// and unresolved repos fail closed: only an explicit, successfully-resolved
// match exempts a push. Patterns match as they do everywhere else in the
// config — exactly, or by trailing "/*" org wildcard.
func (g *GitPushMain) pushExempt(dir string) bool {
	repo := g.resolveRepo(dir)
	if repo == "" {
		return false
	}
	return g.cfg.DirectMain(repo) ||
		config.RepoMatches(g.cfg.Guards[GitPushMainID].AllowRepos, repo)
}

// gitPush is one parsed `git push` invocation.
type gitPush struct {
	dir      string   // the directory the push runs in; "" when unknown
	remote   string   // first positional; "" for a bare push
	refspecs []string // positional args after the remote
	explicit bool     // true when at least one refspec was given
	// refspecAt is the index in the push's args of each refspec, so a reader
	// can render the word as the shell does.
	refspecAt []int
	// The sweep and delete flags decide what publish-internal-names scans:
	// --all/--mirror push every branch, --tags every tag, and --delete
	// removes a ref rather than publishing one.
	all, tags, mirror, del bool
	// sweep names what makes the push update branches it does not name
	// (pushSweep), so it may land on a default branch; "" when it pushes
	// only what it names.
	sweep string
	// shellWord is the first word outside the refspecs that only a shell can
	// resolve (noteShellWord); it may turn into any option or refspec.
	shellWord string
	// configured, repoFlag and unread decide whether the exemption may apply:
	// a config override (gitInvocation.configured), a --repo flag naming the
	// destination, and words from code the reader could not follow. bash32
	// marks such words from a message read that way for bash 3.2 alone
	// (gitInvocation.bash32).
	configured, repoFlag, unread, bash32 bool
	// moved marks a git -C: a substitution in the push's words runs in the
	// shell's directory, not the one git pushes from.
	moved bool
	// branchVars are the variables the command sets to the current branch
	// (branchVars), so a refspec "$NAME" reads like HEAD.
	branchVars map[string]bool
	// heads are the branches the checkouts and switches before the push may
	// leave checked out (gitInvocation.heads).
	heads pushHeads
	// opaque names text the command runs that the walk could not read
	// (gitInvocation.opaque).
	opaque opacity
	// setsUpstream marks a command with a step that may give a branch an
	// upstream (gitInvocation.setsUpstream).
	setsUpstream bool
	// mapConfig is the persisted config git maps the push through, read in
	// checkPush; nil when the push names every destination itself
	// (mayBeMapped).
	mapConfig *pushConfig
}

// mayBeMapped reports whether config git reads at push time may change
// where the push lands: a push with no refspec, unless --all, --mirror or
// --tags fix what it sends, or one with a refspec that has no :dst
// (mappedRefspec), unless it deletes.
func (p gitPush) mayBeMapped() bool {
	if !p.explicit {
		return !p.all && !p.mirror && !p.tags
	}
	return !p.del && slices.ContainsFunc(p.refspecs, mappedRefspec)
}

// targetBranch resolves which branch the push lands on. For explicit refspecs
// the destination side (after ':') decides; bare pushes and HEAD ask
// currentBranch for the branch checked out in the push directory. A refspec
// word that is not plain text (plainRefspec) is unsure, the first such word
// returned as written, unless it is a current-branch idiom
// (currentBranchWord) or a variable branchVars vouches for, which read like
// HEAD. A default branch named outright wins over an unsure word.
func (p gitPush) targetBranch(currentBranch func() string) (branch, unsure string) {
	if !p.explicit {
		return currentBranch(), ""
	}
	for _, spec := range p.refspecs {
		if !plainRefspec(spec) {
			name, isVar := refspecVar(spec)
			readsAsCurrent := currentBranchWord(spec) || (isVar && p.branchVars[name])
			if p.moved || !readsAsCurrent {
				unsure = cmp.Or(unsure, spec)
				continue
			}
			spec = "HEAD"
		}
		if spec = destBranch(spec); spec == "HEAD" {
			spec = currentBranch()
		}
		if defaultBranches[spec] {
			return spec, ""
		}
	}
	return "", unsure
}

// destBranch returns the branch name a plain refspec pushes to, the way git
// reads it: the side after the last colon (the source when there is none),
// without a leading +, and without refs/heads/ or the heads/ git expands to
// it. @ is HEAD, as it is to git.
func destBranch(spec string) string {
	spec = strings.TrimPrefix(spec, "+")
	if i := strings.LastIndex(spec, ":"); i >= 0 {
		spec = spec[i+1:]
	}
	if name, ok := strings.CutPrefix(spec, "refs/heads/"); ok {
		return name
	}
	if spec == "@" {
		return "HEAD"
	}
	return strings.TrimPrefix(spec, "heads/")
}

// refspecShellChars are the characters a refspec token still holds when
// placedWord.token could not reduce it to plain text: an expansion, a quote
// around text with shell characters, an escape, a brace or a glob the shell
// expands, a ( glued on.
const refspecShellChars = "$`\"'\\{}*?[]()<>"

// plainRefspec reports whether a refspec token is text the shell passes as
// written. A ~ stays plain: HEAD~1:feature names its destination outright.
func plainRefspec(spec string) bool {
	return !strings.ContainsAny(spec, refspecShellChars)
}

// currentBranchCommands print the branch checked out where they run; a
// branch name holds no colon or space, so the word is that branch.
var currentBranchCommands = map[string]bool{
	"git branch --show-current":       true,
	"git rev-parse --abbrev-ref HEAD": true,
	"git symbolic-ref --short HEAD":   true,
}

// currentBranchWord reports whether a refspec token is one substitution of a
// currentBranchCommands command, in double quotes or bare:
// "$(git branch --show-current)" or `git branch --show-current`.
func currentBranchWord(spec string) bool {
	if inner, ok := strings.CutPrefix(spec, `"`); ok {
		if spec, ok = strings.CutSuffix(inner, `"`); !ok {
			return false
		}
	}
	var body string
	switch {
	case strings.HasPrefix(spec, "$(") && strings.HasSuffix(spec, ")"):
		body = spec[2 : len(spec)-1]
	case len(spec) > 1 && spec[0] == '`' && spec[len(spec)-1] == '`':
		body = spec[1 : len(spec)-1]
	default:
		return false
	}
	return currentBranchCommands[strings.Join(strings.Fields(body), " ")]
}

// canonicalPushRepoAt resolves where origin pushes to from the repo at dir:
// its push URL, with pushurl and the pushInsteadOf and insteadOf rewrites
// applied, as host/owner/repo. "" when there is no resolvable origin.
func canonicalPushRepoAt(dir string) string {
	return gitloc.CanonicalRepo(gitOutput(dir, "remote", "get-url", "--push", "origin"))
}

// gitPushRemote returns the remote a bare push of branch goes to from the
// repo at dir, as git picks it: branch.<name>.pushRemote, remote.pushDefault
// or branch.<name>.remote, else origin. "" when git cannot tell, as for a
// branch with no commit yet.
func gitPushRemote(dir, branch string) string {
	if branch == "" {
		return ""
	}
	out := gitOutput(
		dir,
		"for-each-ref",
		"--format=remote:%(push:remotename)",
		"refs/heads/"+branch,
	)
	name, ok := strings.CutPrefix(out, "remote:")
	switch {
	case !ok:
		return ""
	case name == "":
		return "origin"
	}
	return name
}

// segment is one piece of a compound shell command, with its byte offset in
// the original command so callers can scan from the segment onward.
type segment struct {
	text string
	off  int
}

// splitSegments splits a compound shell command on &&, ||, ;, | and newlines.
// Separators are replaced by same-length filler so offsets stay valid.
func splitSegments(command string) []segment {
	replaced := command
	for _, sep := range []string{"&&", "||", ";", "|", "\n"} {
		replaced = strings.ReplaceAll(replaced, sep, strings.Repeat("\x00", len(sep)))
	}
	var segs []segment
	pos := 0
	for _, piece := range strings.Split(replaced, "\x00") {
		if strings.TrimSpace(piece) != "" {
			segs = append(segs, segment{text: piece, off: pos})
		}
		pos += len(piece) + 1
	}
	return segs
}
