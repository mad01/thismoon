package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mad01/thismoon/kit/gitloc"
	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// GitDiscardID identifies the guard against discarding uncommitted work.
const GitDiscardID = "git-discard"

// gitGoAhead opens the tail of every deny: the command did not run, and the
// hook never sees the user's message, so a go-ahead cannot pass it.
const gitGoAhead = "Nothing ran. belt cannot see the user's message, so a go-ahead does not pass this check"

// gitDiscardAsk is the tail of a discard's deny, with the two ways forward.
const gitDiscardAsk = gitGoAhead +
	": save the work first, or let the user run it with `! <command>`."

// stashDropReason is what the model reads when a command may delete stash
// entries (stashDrops).
const stashDropReason = "this deletes stash entries. Every worktree of a repo shares one " +
	"stash list, so an entry may be another session's set-aside work, and a dropped one " +
	"comes back only through `git fsck` until the next gc. Run `git stash list` to see the " +
	"entries, and set your own work aside with a WIP commit, not a stash. " + gitGoAhead +
	": let the user run it with `! <command>`."

// gitDiscardRule says when a discard the proof reads passes.
const gitDiscardRule = "It passes only when everything it drops is already in HEAD, " +
	"its upstream or origin's default branch."

// gitDiscardReason is what the model reads on a deny. why names the first
// loss or the reason the losses could not be listed; a command the proof
// does not read passes on a clean tree alone.
func gitDiscardReason(why error) string {
	if errors.Is(why, errNoProof) {
		return "this discards uncommitted work and passes only on a clean tree. " + gitDiscardAsk
	}
	rule := gitDiscardRule
	switch {
	case errors.As(why, new(submoduleLoss)):
		rule = submoduleRule
	case errors.As(why, new(ignoredLoss)):
		rule = ignoredRule
	}
	return "this discards uncommitted work: " + why.Error() + ". " + rule + " " + gitDiscardAsk
}

// GitDiscard blocks git commands that throw away uncommitted work: a stash
// push, `reset --hard` or `--merge`, a checkout or restore over the
// worktree, a clean that deletes (forced, or with clean.requireForce off), a
// forced worktree remove, rm or mv, an apply, a `read-tree -u`, a forced
// checkout-index, the --abort or --skip of a stopped merge, cherry-pick,
// revert, rebase or am (sequencerDrops), whose plain form passes with no
// such operation stopped or no tracked change (judgeEnd), a forced submodule deinit or
// update, which pass when
// every submodule they touch is clean (judgeSubmodules). A session audit
// found agents running these over the user's own edits without being
// asked, and the edits are not in any reflog. A clean working tree has
// nothing to lose, so the guard allows
// there. So does a discard other than a stash push or switch proven to lose
// nothing (prover): every file version it drops is committed in HEAD, its
// upstream or origin's default branch. A git call whose subcommand belt
// cannot see (hiddenGit) passes on a clean tree alone. It also blocks
// `stash drop`, `stash clear` and a reflog or ref delete that reaches
// refs/stash, which delete stash entries any worktree of the repo may have
// set aside, whatever the tree holds, and any worktree remove or prune that
// deletes the HEAD and HEAD reflog that alone hold some commits
// (keepsWorktreeCommits, judgePrune), and a plain checkout, switch, merge or
// reset --keep that would overwrite an ignored file the target tracks
// (checkMove), on any tree. It blocks the commands that make the
// loss of a commit off its branch final (finalLoss: a reflog expire, gc,
// prune or repack that deletes sooner than git's default, a reflog delete
// or drop, a call or config write with such a gc expiry), and a fetch,
// pull or remote update that may force-update or prune a local branch that
// holds a commit no remote-tracking ref holds (checkFetch). allow_repos exempts repos by canonical
// identity, and `mode: soft` warns instead of denying.
type GitDiscard struct {
	cfg config.Config
	// resolveRepo returns the canonical host/owner/repo of the repo at dir,
	// or "" when it cannot be determined. Injectable for tests.
	resolveRepo func(dir string) string
	// status returns `git status --porcelain` output for the repo at dir
	// (extra args appended) and whether git succeeded before ctx ran out.
	// Injectable for tests.
	status func(ctx context.Context, dir string, extra ...string) (string, bool)
	// statusBudget bounds every status call of one Check together, with
	// the reads of the commit an --abort returns to (endKeeps) and of the
	// ignored files a discard on a clean tree overwrites (ignored).
	statusBudget time.Duration
	// ignored returns the first ignored file a discard c, run on a tree git
	// status reads as clean, overwrites (ignoredOverwrites), nil for none.
	// Injectable for tests.
	ignored func(ctx context.Context, c gitInvocation, fed bool) error
	// moved returns the first ignored file a plain move c overwrites
	// (moveOverwrites), nil for none; wide says a step or setting may change
	// the files first. Injectable for tests.
	moved func(ctx context.Context, c gitInvocation, wide bool) error
	// isTree reports whether rev names a tree-ish in the repo at dir, which
	// sorts a checkout's operands (sortCheckoutOperands); err is set when
	// ctx ran out first. Injectable for tests.
	isTree func(ctx context.Context, dir, rev string) (bool, error)
	// remotes returns the remote-tracking branches of a name in the repo at
	// dir (gitRemoteTracking), which tell a checkout's guessed branch from a
	// path (guessesBranch). Injectable for tests.
	remotes func(ctx context.Context, dir, name string) ([]string, error)
	// lookupBudget bounds every isTree and remotes call of one Check
	// together.
	lookupBudget time.Duration
	// worktrees lists the worktrees of the repository at dir, which places
	// a worktree remove (removedWorktrees). Injectable for tests.
	worktrees func(dir string) ([]listedWorktree, error)
	// requireForce reports whether git in dir refuses a clean without -f or
	// -i (cleanRequiresForce). Injectable for tests.
	requireForce func(ctx context.Context, dir string) bool
	// stranded counts the commits a remove of the linked worktree wt, run
	// in dir, strands (keepsWorktreeCommits). Injectable for tests.
	stranded func(ctx context.Context, dir string, wt listedWorktree) (lostCommits, error)
	// pruned counts the commits a `worktree prune` with the expire words,
	// run in dir, strands (judgePrune). Injectable for tests.
	pruned func(ctx context.Context, dir string, expire []string) (lostCommits, error)
	// unpushed returns a commit the local branches rev names hold that no
	// remote-tracking ref holds, "" for none (unpushedCommit), which judges
	// a fetch that may move or delete them. Injectable for tests.
	unpushed func(ctx context.Context, dir, rev string) (string, error)
	// repoFetch returns what the config files git reads in dir say about
	// its fetches (repoFetchConfig). Injectable for tests.
	repoFetch func(ctx context.Context, dir string) (fetchConfig, error)
	// expiry reads an expiry date as git does, in Unix seconds (gitExpiry).
	// Injectable for tests.
	expiry func(ctx context.Context, date string) (uint64, error)
	// prove returns nil when a discard provably loses nothing, else the
	// first loss. Injectable for tests.
	prove func(c gitInvocation) error
	// submoduleCheck returns nil when every submodule work tree a forced
	// deinit or update run in dir touches is clean, else the first loss
	// (submoduleDirt). Injectable for tests.
	submoduleCheck func(ctx context.Context, dir string, touch submoduleTouch) error
	// stopped reports whether a merge, cherry-pick, revert, rebase or am
	// (sub) is stopped in the work tree at dir (stoppedOperation).
	// Injectable for tests.
	stopped func(ctx context.Context, dir, sub string) (bool, error)
	// env returns the value of a variable in the guard's own environment,
	// which names the program an expansion runs (expandedName). Injectable
	// for tests.
	env func(name string) (string, bool)
	// emit sends the soft-mode warning to the events service. Injectable
	// for tests.
	emit emitFunc
}

// NewGitDiscard builds the guard with the real git and events backends.
func NewGitDiscard(cfg config.Config) *GitDiscard {
	return &GitDiscard{
		cfg:            cfg,
		resolveRepo:    CanonicalRepoAt,
		status:         gitStatusPorcelain,
		statusBudget:   treeStatusBudget,
		ignored:        ignoredOverwrites,
		moved:          moveOverwrites,
		isTree:         gitIsTree,
		remotes:        gitRemoteTracking,
		lookupBudget:   treeLookupBudget,
		worktrees:      gitWorktrees,
		requireForce:   cleanRequiresForce,
		stranded:       removeStranded,
		pruned:         pruneStranded,
		unpushed:       unpushedCommit,
		repoFetch:      repoFetchConfig,
		expiry:         gitExpiry,
		prove:          newProver().prove,
		submoduleCheck: submoduleDirt,
		stopped:        stoppedOperation,
		env:            os.LookupEnv,
		emit:           notify.EmitSync,
	}
}

func (g *GitDiscard) ID() string    { return GitDiscardID }
func (g *GitDiscard) Event() string { return EventBash }

// Check judges every discarding git invocation in the command in the
// directory it runs in (the same cd/pushd and `git -C` tracking the other
// git guards use). An invocation whose directory only a shell can name is
// denied: there is no tree to check for changes. So is one in code the
// reader could not follow (walkStep.unread), where no directory is certain.
// A checkout is judged in the form git reads it as (sortCheckoutOperands),
// with one lookupBudget for all its ref lookups. The walk is read whole
// first, since a step after a discard may run beside it (proofBlocker). An
// invocation that may delete stash entries (stashDrops) is judged on its own
// (checkStashDrop), outside text no shell runs (walkStep.prose), and so is
// one whose subcommand belt cannot see (hiddenGit, checkHidden), a script in
// another language that names git next to a subcommand this guard judges
// (readScriptGit, judgeUnseen), and
// a plain move that may overwrite an ignored file (readPlainMove,
// checkMove). So is one
// that makes a loss final (checkFinalLoss) or fetches in a way that may
// move or delete a local branch (checkFetch), outside text no shell runs,
// with the settings its -c words, its environment and the steps before it
// give it (callSettings). A command found past xargs and the wrappers,
// whose name an expansion builds, is read as what it names, git when belt
// cannot tell (gitTokens). A clean without -f or -i counts when
// clean.requireForce may be off (unforcedCleanDeletes). A discard the
// command may point at another work tree runs where belt cannot tell
// (withWorkTree). A denial for a step
// of a message read as code for bash 3.2 alone says how to pass the message
// as data (bash32Hinted), and one for a step of a heredoc an interpreter
// reads says which Python heredoc passes (interpHinted). A command that is
// one Python heredoc script-deny-list proves inert (inertPythonHeredoc) runs
// no git, and a lookup whose output runs nowhere (printsOnly) runs none.
func (g *GitDiscard) Check(in Input) *Denial {
	if _, inert := inertPythonHeredoc(in.Command); inert {
		return nil
	}
	var steps []walkStep
	walkCommands(in.Command, in.Cwd, func(s walkStep) { steps = append(steps, s) })
	scope := &stepScope{
		steps:   steps,
		beside:  runsBeside(in.Command),
		command: in.Command,
		env:     expansionEnv(steps, g.env),
	}
	quiet := printsOnly(in.Command, 0)
	lookups, cancel := context.WithTimeout(context.Background(), g.lookupBudget)
	defer cancel()
	statuses, cancelStatuses := context.WithTimeout(context.Background(), g.statusBudget)
	defer cancelStatuses()
	for i, s := range steps {
		if quiet && looksUp(s) {
			continue
		}
		if d := g.checkStep(statuses, lookups, scope, i); d != nil {
			return interpHinted(bash32Hinted(d, s.bash32), s.interp)
		}
	}
	return scope.fallback
}

// stepScope is what checkStep reads around one step of a command.
type stepScope struct {
	// steps are the command's steps, and beside says it may run two of them
	// at once (runsBeside).
	steps  []walkStep
	beside bool
	// command is the whole command text, and env the environment an
	// expansion in it names a program from (expansionEnv).
	command string
	env     func(string) (string, bool)
	// fallback is the first denial for a name belt cannot tell
	// (unknownProgramReason), which counts only when no step denies.
	fallback *Denial
}

// expansionEnv is env, the guard's environment, for a command none of
// whose steps may set variables from text belt does not read
// (setsVariables), and an environment with no variable for one that has
// such a step anywhere.
func expansionEnv(steps []walkStep, env func(string) (string, bool)) func(string) (string, bool) {
	if slices.ContainsFunc(steps, setsVariables) {
		return noVariables
	}
	return env
}

// checkStep judges the step scope.steps[i] as Check describes. lookups
// bounds its ref lookups and statuses its status calls. A step whose
// command name the shell builds from an expansion is judged as what it
// names (gitTokens), and text env -S or sudo -s hands on is split again;
// the other steps keep their own reading. A shell an expansion names has
// its -c script walked as a named shell's (checkShellText). A name belt
// cannot tell that is handed text (handsText) but no git subcommand denies
// when no other step does (stepScope.fallback, unknownProgramReason),
// outside the lines of a heredoc an interpreter reads.
func (g *GitDiscard) checkStep(
	statuses, lookups context.Context,
	scope *stepScope,
	i int,
) *Denial {
	steps, beside := scope.steps, scope.beside
	read, rewritten := gitTokens(steps[i].tokens, scope.command, scope.env)
	rewritten = rewritten && !steps[i].prose
	if rewritten && read.runsShell() {
		return g.checkShellText(statuses, lookups, scope, i, shellText(steps[i], read))
	}
	if rewritten {
		steps = slices.Clone(steps)
		steps[i].tokens = read.tokens
	}
	s := steps[i]
	dir := s.dir
	if s.unread || rewritten && read.moved {
		dir = ""
	}
	shifted := fileShifter(steps, i, beside)
	if c, drops, hidden := hiddenGit(s, dir); hidden {
		shifted = cmp.Or(shifted, ownShifter(s, c))
		return g.checkHidden(statuses, withWorkTree(c, steps, i, beside), drops, shifted)
	}
	if call, ok := readScriptGit(s); ok {
		if call.moved {
			dir = ""
		}
		c := withWorkTree(gitInvocation{dir: dir, hidden: call.ignored}, steps, i, beside)
		d := g.judgeUnseen(statuses, c, call.drops, cmp.Or(shifted, interpSettings(s)))
		return interpHinted(scriptGitHinted(d, call.sub), readsPythonHeredoc(s))
	}
	c, ok := segmentGitCommand(s.tokens, dir)
	if !ok {
		if rewritten && read.unknown && !s.interp && handsText(s, read) {
			d := g.denyAnyTree(
				gitInvocation{dir: dir},
				"may run a program belt cannot name",
				unknownProgramReason(read.word),
			)
			scope.fallback = cmp.Or(scope.fallback, bash32Hinted(d, s.bash32))
		}
		return nil
	}
	fed := fedOperands(s.tokens)
	if !s.prose && stashDrops(c, fed) {
		return g.checkStashDrop(c)
	}
	if !s.prose {
		settings := callSettings(c, steps, i)
		if d := g.checkFinalLoss(c, settings, fed); d != nil {
			return d
		}
		if d := g.checkFetch(c, settings, fed); d != nil {
			return d
		}
	}
	c, unsorted := g.sortCheckoutOperands(lookups, withWorkTree(c, steps, i, beside))
	if !discards(c, fed) && !g.unforcedCleanDeletes(lookups, c, steps, i, beside) {
		if _, move := readPlainMove(c); move && !s.prose {
			return g.checkMove(statuses, c, cmp.Or(shifted, ownShifter(s, c)))
		}
		return nil
	}
	unsure := cmp.Or(shifted, ownShifter(s, c), proofBlocker(steps, i, beside), unsorted)
	return g.checkDiscard(statuses, c, fed, unsure)
}

// checkShellText judges the steps the walk finds in text, the command of
// scope.steps[i] with the shell its expansion names written out
// (shellText), in place of that step, so its -c script is read as a named
// shell's and each step of it is judged with the steps around it. The text
// starts in the step's directory, none when belt cannot name it.
func (g *GitDiscard) checkShellText(
	statuses, lookups context.Context,
	scope *stepScope,
	i int,
	text string,
) *Denial {
	step := scope.steps[i]
	dir := step.dir
	if step.unread {
		dir = ""
	}
	var inner []walkStep
	walkCommands(text, dir, func(s walkStep) { inner = append(inner, s) })
	all := slices.Concat(scope.steps[:i], inner, scope.steps[i+1:])
	in := &stepScope{
		steps:   all,
		beside:  scope.beside || runsBeside(text),
		command: scope.command,
		env:     expansionEnv(all, g.env),
	}
	defer func() { scope.fallback = cmp.Or(scope.fallback, in.fallback) }()
	for k := range inner {
		if d := g.checkStep(statuses, lookups, in, i+k); d != nil {
			return d
		}
	}
	return nil
}

// unknownProgramReason is what the model reads when a command name built
// from the expansion word names a program belt cannot tell, and the words
// after it name no git subcommand: it may be git, a shell or another
// program that runs text it is handed (gitTokens).
func unknownProgramReason(word string) string {
	return fmt.Sprintf("belt cannot tell which program `%s` runs, and the words after it "+
		"name no git subcommand, so it may be git, a shell or another program that runs "+
		"the text it is handed. Write the program by name (python3, bash, git), or run "+
		"each git command as a shell command of its own, where belt reads it. %s: let "+
		"the user run it with `! <command>`.", word, gitGoAhead)
}

// interpHeredocHint is added to a git-discard denial for a step of a
// heredoc an interpreter reads: belt reads that text for the git calls it
// may hand a shell, and one Python form it can prove runs none.
const interpHeredocHint = "belt reads a heredoc an interpreter runs for the git commands it may " +
	"hand a shell. " + pyHeredocHint

// interpHinted is d with interpHeredocHint added when interp says it comes
// from a step of a heredoc an interpreter reads (walkStep.interp).
func interpHinted(d *Denial, interp bool) *Denial {
	if d == nil || !interp {
		return d
	}
	return &Denial{Guard: d.Guard, Reason: d.Reason + " " + interpHeredocHint}
}

// checkDiscard decides one discarding invocation: exempt repo, clean tree
// or a proof that nothing is lost allows, soft mode warns, anything else
// denies with the first loss. fed says a command in front of git may hand
// it words (fedOperands). unsure, when set, says why the command around the
// discard voids the proof. statuses bounds the check's status calls.
func (g *GitDiscard) checkDiscard(
	statuses context.Context,
	c gitInvocation,
	fed bool,
	unsure error,
) *Denial {
	why := errors.New("belt cannot tell which repository it runs in")
	if c.dir != "" {
		if g.cfg.RepoAllowed(GitDiscardID, g.resolveRepo(c.dir)) {
			return nil
		}
		if why = g.judge(statuses, c, fed, unsure); why == nil {
			return nil
		}
	}
	if g.warnSoft(c, "would discard uncommitted work") {
		return nil
	}
	return Reasonf(GitDiscardID, "%s", gitDiscardReason(why))
}

// judge returns nil when the discard c loses nothing in the tree it
// discards in, else the first loss. A worktree remove is judged in each
// worktree it may delete (removedWorktrees), not where it runs: its HEAD and
// HEAD reflog must strand no commit (keepsWorktreeCommits), forced or not,
// and a forced remove must lose no file (judgeTree). The commit counts of
// one remove share one proofBudget. A prune is judged on its own
// (judgePrune), and so is a forced submodule deinit or update
// (judgeSubmodules) and the plain end of a stopped operation (judgeEnd).
// The end of an operation git reads as not stopped passes in any form
// (nothingStopped).
func (g *GitDiscard) judge(
	statuses context.Context,
	c gitInvocation,
	fed bool,
	unsure error,
) error {
	if touch, ok := readSubmoduleCall(c, fed); ok {
		return g.judgeSubmodules(c, touch)
	}
	if g.nothingStopped(c, fed, unsure) {
		return nil
	}
	if plainSequencerEnd(c, fed) {
		return g.judgeEnd(statuses, c, unsure)
	}
	if c.sub != "worktree" {
		return g.judgeTree(statuses, c, fed, unsure)
	}
	if len(c.args) > 0 && c.args[0] == "prune" {
		return g.judgePrune(c, fed)
	}
	rm, err := g.removedWorktrees(c, fed)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), proofBudget)
	defer cancel()
	for _, wt := range rm.targets {
		in := c
		in.dir = wt.path
		err := g.keepsWorktreeCommits(ctx, c.dir, wt)
		if err == nil && rm.forced {
			err = g.judgeTree(statuses, in, fed, unsure)
		}
		if err != nil {
			return fmt.Errorf("in the worktree at %s, %w", wt.path, err)
		}
	}
	return nil
}

// judgeTree passes a discard when the tree at c.dir is clean, unless the
// command may also write past it (writesOutside) or over an ignored file
// git status does not list (ignored), or when the proof passes. A step
// that may change the files the status reads (filesShifted) voids both, and
// so does a status that did not answer within the check's budget
// (statuses). fed says a command in front of git may hand it words
// (fedOperands), which statusExtra reads as any option. A status read with
// --ignored (statusExtra) has listed every ignored file already.
func (g *GitDiscard) judgeTree(
	statuses context.Context,
	c gitInvocation,
	fed bool,
	unsure error,
) error {
	if filesShifted(unsure) {
		return unsure
	}
	extra := statusExtra(c, fed)
	out, ok := g.status(statuses, c.dir, extra...)
	if statuses.Err() != nil {
		return errStatusSlow
	}
	if !ok || out != "" || writesOutside(c) {
		return g.proveUnless(c, unsure)
	}
	if len(extra) > 0 {
		return nil
	}
	err := g.ignored(statuses, c, fed)
	if statuses.Err() != nil {
		return errStatusSlow
	}
	return err
}

// treeStatusBudget bounds the status calls of one git-discard check, with
// the reads endKeeps makes, well inside the hook's timeout: a status with
// --ignored walks every ignored folder.
const treeStatusBudget = 5 * time.Second

// errStatusSlow is the loss of a discard whose tree git status did not list
// in time: belt cannot tell what it drops.
var errStatusSlow = errors.New(
	"git status did not list the tree in time, so belt cannot tell what it drops",
)

// outsideWriters are the options that make a discard write past the tree
// git status sees, per subcommand: a --prefix export, a patch path outside
// the worktree, a fake ancestor or index file at a path the user names.
var outsideWriters = map[string]struct {
	table []gitOpt
	names []string
}{
	"checkout-index": {checkoutIndexOptions, []string{"prefix"}},
	"apply":          {applyOptions, []string{"unsafe-paths", "build-fake-ancestor"}},
	"read-tree":      {readTreeOptions, []string{"index-output"}},
}

// writesOutside reports whether a discard sets an outsideWriters option, so
// a clean tree alone does not pass it. Words belt cannot read count as a
// discard already and keep the clean-tree rule.
func writesOutside(c gitInvocation) bool {
	o, ok := outsideWriters[c.sub]
	if !ok {
		return false
	}
	w, err := readGitWords(c.args, o.table)
	return err == nil && slices.ContainsFunc(o.names, w.on)
}

// checkStashDrop decides one invocation that may delete stash entries
// (stashDrops). The loss is the entry, not the tree, so a clean tree or a
// proof allows nothing: only an exempt repo allows, and soft mode warns.
func (g *GitDiscard) checkStashDrop(c gitInvocation) *Denial {
	return g.denyAnyTree(c, "would delete stash entries", stashDropReason)
}

// checkFinalLoss decides one invocation that makes a loss final
// (finalLoss), with one proofBudget for the dates it reads. It is a rule
// with no proof: only an exempt repo allows, and soft mode warns.
func (g *GitDiscard) checkFinalLoss(c gitInvocation, settings []callSetting, fed bool) *Denial {
	ctx, cancel := context.WithTimeout(context.Background(), proofBudget)
	defer cancel()
	what := finalLoss(c, settings, fed, expiryReader{ctx: ctx, parse: g.expiry})
	if what == "" {
		return nil
	}
	return g.denyAnyTree(c, "would make a loss final", finalLossReason(what))
}

// checkFetch decides one fetch, pull, remote update, remote prune or remote
// add -f (readFetchCall) that may force-update or prune local branches
// (fetchTargets): it passes when none of them holds a commit no
// remote-tracking ref holds (judgeFetch), and in an exempt repo; soft mode
// warns. A dry run updates none. What the
// repository's config says about fetches (repoFetch) counts too, read in a
// directory belt can name; a failed read may hold any refspec. A fetch that
// prunes in a bare mirror with linked worktrees denies with no count
// (mirrorWorktreesReason). One proofBudget covers the read and every count.
func (g *GitDiscard) checkFetch(c gitInvocation, settings []callSetting, fed bool) *Denial {
	f, ok := readFetchCall(c, fed)
	if !ok || f.dry {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), proofBudget)
	defer cancel()
	var repo fetchConfig
	if c.dir != "" && !f.anyRef {
		cfg, err := g.repoFetch(ctx, c.dir)
		repo, f.anyRef = cfg, err != nil
	}
	if repo.mirrorWorktrees && f.prunes(settings, repo.prune) {
		return g.denyAnyTree(
			c,
			"would prune branches in a bare mirror that has linked worktrees",
			mirrorWorktreesReason,
		)
	}
	targets := fetchTargets(f, settings, repo)
	if len(targets) == 0 || g.exempt(c) {
		return nil
	}
	why := g.judgeFetch(ctx, c.dir, targets)
	if why == nil ||
		g.warnSoft(c, "would move or delete a local branch that holds unpushed commits") {
		return nil
	}
	return Reasonf(GitDiscardID, "%s", fetchLossReason(why))
}

// denyAnyTree denies an invocation whose loss no tree state undoes, with
// reason: only an exempt repo allows, and soft mode warns that c loses what
// loss says.
func (g *GitDiscard) denyAnyTree(c gitInvocation, loss, reason string) *Denial {
	if g.exempt(c) || g.warnSoft(c, loss) {
		return nil
	}
	return Reasonf(GitDiscardID, "%s", reason)
}

// exempt reports whether allow_repos exempts the repo c runs in.
func (g *GitDiscard) exempt(c gitInvocation) bool {
	return c.dir != "" && g.cfg.RepoAllowed(GitDiscardID, g.resolveRepo(c.dir))
}

// checkHidden decides a git call whose subcommand belt cannot see
// (hiddenGit), with its clean tree read as for the worst subcommand it may
// be (gitInvocation.hidden), ignored files included (judgeUnseen).
func (g *GitDiscard) checkHidden(
	statuses context.Context,
	c gitInvocation,
	drops bool,
	shifted error,
) *Denial {
	c.hidden = true
	return g.judgeUnseen(statuses, c, drops, shifted)
}

// judgeUnseen decides a git call whose subcommand belt cannot see. It may
// discard, so only a clean tree passes, with no proof to read, and none
// after a step that may change the files the status reads (shifted,
// fileShifter). c.hidden says the clean tree counts ignored files too
// (statusExtra). When it may delete stash entries too (drops), only an
// exempt repo passes (checkStashDrop), so such a step changes no verdict
// and the clean tree's reason stays the stash rule's.
func (g *GitDiscard) judgeUnseen(
	statuses context.Context,
	c gitInvocation,
	drops bool,
	shifted error,
) *Denial {
	if drops {
		shifted = nil
	}
	if d := g.checkDiscard(statuses, c, false, cmp.Or(shifted, errNoProof)); d != nil || !drops {
		return d
	}
	return g.checkStashDrop(c)
}

// warnSoft sends the soft-mode warning that c loses what loss says, and
// reports whether soft mode is on, so the caller allows instead of denying.
func (g *GitDiscard) warnSoft(c gitInvocation, loss string) bool {
	if !g.cfg.Guards[GitDiscardID].Soft() {
		return false
	}
	g.emit(warning(
		"git-discard (soft)",
		"belt["+GitDiscardID+"]: git "+c.sub+" "+strings.Join(c.args, " ")+" "+loss+
			". Allowed (soft mode).",
		map[string]string{"guard": GitDiscardID, "dir": c.dir},
	))
	return true
}

// proveUnless runs the nothing-lost proof unless unsure says the command
// around the discard voids it. A subcommand the proof never reads (stash,
// switch) keeps its own reason.
func (g *GitDiscard) proveUnless(c gitInvocation, unsure error) error {
	if unsure == nil {
		return g.prove(c)
	}
	if _, err := readDiscardSpec(c); errors.Is(err, errNoProof) {
		return err
	}
	return unsure
}

// proofBlocker says why the nothing-lost proof cannot vouch for the discard
// at steps[i], or nil. The proof reads the tree before the command runs, so
// no step before the discard may change the tree, a ref or git's
// environment (mayChangeTree), and no step after it may when the command
// can run two steps at once (beside). The proof runs git as belt does, so
// the discard takes no word in front of git and writes through no
// redirection of its own.
func proofBlocker(steps []walkStep, i int, beside bool) error {
	s := steps[i]
	if pre, _ := beforeGit(s.tokens); len(pre) > 0 || s.configEnv {
		return notListed("a word before git or a git config variable may change how git reads it")
	}
	if writesThrough(s) {
		return notListed("a redirection on it writes a file")
	}
	for j, o := range steps {
		if j != i && (j < i || beside) && mayChangeTree(o) {
			return sameCommandStep(o)
		}
	}
	return nil
}

// sameCommandStep is the reason a step o in the discard's own command voids
// a pass.
func sameCommandStep(o walkStep) error {
	return fmt.Errorf(
		"`%s` runs in the same command and may change what it drops; "+
			"run the discard in a command of its own",
		stepText(o.tokens),
	)
}

// readOnlyGit are the git subcommands that change no file, index content or
// ref.
var readOnlyGit = wordSet("status log diff show rev-parse ls-files")

// mayChangeTree reports whether a step may change a worktree file, the
// index, a ref or the environment git runs with. Text no shell runs
// (walkStep.prose) changes nothing. A plainly run readOnlyGit command, or a
// readOnlyCommand, with no redirection and no word in front of git, an
// override or --output, changes nothing either. Anything else may: a bare
// assignment (an exported variable keeps its new value), a function
// definition, code the reader could not follow.
func mayChangeTree(s walkStep) bool {
	switch {
	case s.prose:
		return false
	case s.unread || s.defines || s.configEnv || writesThrough(s):
		return true
	}
	if c, ok := segmentGitCommand(s.tokens, s.dir); ok {
		pre, _ := beforeGit(s.tokens)
		return len(pre) > 0 || !readOnlyGit[c.sub] || c.configured ||
			slices.ContainsFunc(c.args, outputOption)
	}
	words := stripWrappers(s.tokens)
	return len(words) == 0 || !readOnlyCommand(words)
}

// writesThrough reports whether a step has a redirection that may write a
// file. /dev/null and a lone digit, which is how the walk records a
// descriptor copy (`2>&1`), do not count; any other target does, an input
// or a heredoc delimiter included, since the walk does not keep the
// direction.
func writesThrough(s walkStep) bool {
	targets := append(slices.Clone(s.targets), redirectOperands(s.tokens)...)
	return slices.ContainsFunc(targets, func(t string) bool {
		fdCopy := len(t) == 1 && '0' <= t[0] && t[0] <= '9'
		return t != "/dev/null" && !fdCopy
	})
}

// runsBeside reports whether a command may run two of its steps at once: it
// holds a pipe or a lone & that is no part of &&, ||, or a redirection
// (`2>&1`, `&>`, `>|`). Quotes are not read, so a quoted | or & counts too.
func runsBeside(command string) bool {
	at := func(i int) byte {
		if i < 0 || i >= len(command) {
			return 0
		}
		return command[i]
	}
	for i := 0; i < len(command); i++ {
		ch, prev, next := command[i], at(i-1), at(i+1)
		switch {
		case ch != '|' && ch != '&':
		case next == ch:
			i++
		case ch == '|' && prev != '>':
			return true
		case ch == '&' && prev != '>' && prev != '<' && next != '>':
			return true
		}
	}
	return false
}

// statusExtra widens the clean-tree check for `git clean -x`/`-X`, which
// also deletes ignored files that plain `git status --porcelain` never
// lists, and for `-e`, whose `!` pattern brings an ignored file in. A clean
// whose words belt cannot read (readGitWords), or one a command in front of
// git may hand more words (fed, as `echo -fdx | xargs git clean`), may hold
// any of them. A
// forced mv may overwrite an ignored file at its destination, and so may
// the end of a stopped cherry-pick, revert, rebase or am (endKeeps). A call
// whose subcommand belt cannot see (hidden) may be any of them.
func statusExtra(c gitInvocation, fed bool) []string {
	if c.hidden {
		return []string{"--ignored"}
	}
	switch c.sub {
	case "mv", "cherry-pick", "revert", "rebase", "am":
		return []string{"--ignored"}
	}
	if c.sub != "clean" {
		return nil
	}
	w, err := readGitWords(c.args, cleanOptions)
	if fed || err != nil || w.sets("x") || w.sets("X") || w.sets("exclude") {
		return []string{"--ignored"}
	}
	return nil
}

// workSubcommands are the git subcommands that may discard or move
// uncommitted work, or delete stash entries: those discards, stashDrops
// and readPlainMove read. A script in another language that names one next
// to git is judged as a git call (readScriptGit). The subcommands that lose
// commits on any tree (finalLoss, readFetchCall) are not among them: a
// clean tree rules none of their losses out. TestWorkSubcommands holds the
// table to those readers.
var workSubcommands = wordSet(`
	am apply checkout checkout-index cherry-pick clean merge mv pull read-tree
	rebase reflog reset restore revert rm stash submodule submodule--helper switch
	update-ref worktree`)

// discards reports whether one git invocation throws away uncommitted work.
// fed marks one a command in front of git may hand more words (xargs,
// fedOperands), which for a reset or clean may be any option.
func discards(c gitInvocation, fed bool) bool {
	switch c.sub {
	case "stash":
		return stashDiscards(c.args, fed)
	case "reset":
		return fed || resetDiscards(c.args)
	case "checkout":
		return checkoutDiscards(c.args, fed)
	case "switch":
		return fed || switchDiscards(c.args)
	case "restore":
		return restoreDiscards(c.args)
	case "clean":
		return fed || cleanDiscards(c.args)
	case "worktree":
		return worktreeDeletes(c.args, fed)
	case "apply":
		return fed || applyWrites(c.args)
	case "read-tree":
		return fed || readTreeUpdates(c.args)
	case "checkout-index":
		return fed || checkoutIndexForces(c.args)
	case "rm":
		return fed || rmDeletes(c.args)
	case "mv":
		return fed || mvOverwrites(c.args)
	case "submodule", "submodule--helper":
		_, drops := readSubmoduleCall(c, fed)
		return drops
	case "merge", "cherry-pick", "revert", "rebase", "am":
		return fed || sequencerDiscards(sequencerDrops[c.sub], c.args)
	}
	return false
}

// resetDiscards: a reset drops worktree changes in --hard mode, and staged
// ones in --merge mode, written in any form git reads as it (`--ha`,
// readGitWords). Words belt cannot read count too.
func resetDiscards(args []string) bool {
	w, err := readGitWords(args, resetOptions)
	return err != nil || w.sets("hard") || w.sets("merge")
}

// sequencerDrops are the options that end a stopped merge, cherry-pick,
// revert, rebase or am by resetting the index and work tree. git's docs
// name `merge --abort` the same as `reset --merge`; an --abort of the others
// returns to the state before the operation, and a --skip drops the stopped
// step. --quit and --continue keep both. None has a short form.
var sequencerDrops = map[string][]string{
	"merge":       {"abort"},
	"cherry-pick": {"abort", "skip"},
	"revert":      {"abort", "skip"},
	"rebase":      {"abort", "skip"},
	"am":          {"abort", "skip"},
}

// sequencerDiscards reports whether a word before `--` may be one of the
// drops options: `--` and any prefix of its name, which git reads as it or
// refuses as ambiguous, with the shell's quotes and backslashes taken out.
// A word the shell may still turn into an option counts too: one
// mayBecomeOption names, or a long one holding a glob.
func sequencerDiscards(drops, args []string) bool {
	for _, a := range args {
		if a == "--" || a == "--end-of-options" {
			return false
		}
		if mayBecomeOption(a) {
			return true
		}
		name, long := strings.CutPrefix(a, "--")
		if !long {
			continue
		}
		if strings.ContainsAny(name, "*?[") {
			return true
		}
		name = strings.NewReplacer(`'`, "", `"`, "", `\`, "").Replace(name)
		if name != "" && slices.ContainsFunc(drops, func(d string) bool {
			return strings.HasPrefix(d, name)
		}) {
			return true
		}
	}
	return false
}

// stashKeeps are the stash subcommands that leave the working tree alone
// or only add to it. drop and clear delete stash entries, not worktree
// changes, which stashDrops judges on its own.
var stashKeeps = []string{
	"list",
	"show",
	"apply",
	"pop",
	"branch",
	"drop",
	"clear",
	"create",
	"store",
	"export",
	"import",
}

// stashDiscards: a bare `git stash`, a flag-led one (`git stash -u`), and
// the push/save subcommands all move worktree changes off the tree, unless
// git only prints their usage (stashHelp). fed says a command in front of
// git may hand it words.
func stashDiscards(args []string, fed bool) bool {
	switch {
	case stashHelp(args, fed):
		return false
	case len(args) == 0 || strings.HasPrefix(args[0], "-"):
		return true
	}
	return !slices.Contains(stashKeeps, args[0])
}

// helpOption is how git's parse-options reads -h and --help in any
// subcommand's options: it prints the usage and runs nothing. An option
// git does not know, a prefix of --help among them, runs nothing either.
var helpOption = gitOpt{long: "help", short: 'h'}

// stashHelp reports whether git prints the usage of a stash call instead
// of running it: the words of the subcommand git runs, read against its
// option table (stashOptions, readGitWords), hold -h or --help, alone or in
// a bundle, before any `--`. An option's value is no help (`git stash -m -h`
// pushes), and neither is a word after `--` (`git stash drop -- -h`). A
// word belt cannot read, a subcommand with no table here and words a
// command in front of git may add (fed, `xargs -I`) count as no help.
func stashHelp(args []string, fed bool) bool {
	table, words, ok := stashOptions(args)
	if !ok || fed {
		return false
	}
	w, err := readGitWords(words, append(slices.Clip(table), helpOption))
	return err == nil && w.sets(helpOption.long)
}

// stashOptions returns the option table of the stash subcommand git runs
// for these words, and the words it reads against it. A bare or flag-led
// stash is a push, which reads every word. ok is false for the subcommands
// belt passes anyway and for a first word git takes as no subcommand.
func stashOptions(args []string) (table []gitOpt, words []string, ok bool) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return stashPushOptions, args, true
	}
	switch args[0] {
	case "push":
		return stashPushOptions, args[1:], true
	case "save":
		return stashSaveOptions, args[1:], true
	case "drop":
		return stashDropOptions, args[1:], true
	case "clear":
		return nil, args[1:], true
	}
	return nil, nil, false
}

// stashDrops reports whether a git invocation may delete stash entries: a
// stash call that drops them (stashCommandDrops), or a reflog or ref delete
// that may reach refs/stash, which holds them (reflogDrops, updateRefDrops).
// fed says a command in front of git may hand it words.
func stashDrops(c gitInvocation, fed bool) bool {
	switch c.sub {
	case "stash":
		return stashCommandDrops(c.args, fed)
	case "reflog":
		return reflogDrops(c.args, fed)
	case "update-ref":
		return updateRefDrops(c.args, fed)
	}
	return false
}

// stashCommandDrops reports whether the words of a stash call drop entries:
// `stash drop` or `stash clear`. git takes the stash subcommand from the
// first word alone, matched exactly; an option there makes the stash a push,
// where a later `drop` is a pathspec or an error (git 2.55 fails `git stash
// -q drop`). Every drop or clear git runs deletes, so the words after the
// subcommand change nothing, unless git only prints its usage (stashHelp).
// A first word the shell may still rewrite (asWritten) may be either, and
// so may a missing one a command in front of git may hand over (fed, `xargs
// git stash`). pop and branch drop an entry only once its work is back in
// the tree, so they pass.
func stashCommandDrops(args []string, fed bool) bool {
	if len(args) == 0 {
		return fed
	}
	switch first := args[0]; {
	case first == "drop" || first == "clear":
		return !stashHelp(args, fed)
	case strings.HasPrefix(first, "-"):
		return false // no shell rewrite drops the leading -
	default:
		return !asWritten(first)
	}
}

// asWritten reports whether the shell hands a word to git as the walk shows
// it: letters, digits and plainValuePunct alone, with nothing to expand,
// split or glob.
func asWritten(word string) bool {
	for _, r := range word {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) &&
			!strings.ContainsRune(plainValuePunct, r) {
			return false
		}
	}
	return true
}

// checkoutDiscards: a path checkout (`checkout -- <path>`, `checkout <ref>
// -- <path>`, the forms sortCheckoutOperands gives one without `--` or in
// patch mode, and `checkout .`) overwrites the worktree copy, and a forced
// branch switch drops local changes on the way. Options count in any form
// git reads (`--forc`, `-qf`, readGitWords), and words belt cannot read
// count as a discard. Paths read from a file (--pathspec-from-file) or
// handed over by a command in front of git (fed) may be any, so either
// counts as a path checkout too.
func checkoutDiscards(args []string, fed bool) bool {
	w, err := readGitWords(args, checkoutOptions)
	if err != nil {
		return true
	}
	return fed || len(w.paths) > 0 || slices.Contains(w.operands, ".") ||
		w.on("force") || w.on("pathspec-from-file")
}

// switchDiscards: a switch drops local changes with -f or
// --discard-changes, read in any form git reads (readGitWords). Words belt
// cannot read count as a discard.
func switchDiscards(args []string) bool {
	w, err := readGitWords(args, switchOptions)
	return err != nil || w.on("force") || w.on("discard-changes")
}

// restoreDiscards: restore touches the worktree unless only --staged is
// given; `--staged --worktree` touches both.
func restoreDiscards(args []string) bool {
	staged := hasFlag(args, "--staged", "-S")
	worktree := hasFlag(args, "--worktree", "-W")
	return !staged || worktree
}

// cleanDiscards: clean deletes with -f, or with -i once the user picks what
// goes (git refuses a plain clean under the default clean.requireForce,
// which unforcedCleanDeletes reads), unless the last -n or --no-dry-run
// left it a dry run. Options count in any
// form git reads (`--fo`, `-fd`, readGitWords), and words belt cannot read
// count as a delete.
func cleanDiscards(args []string) bool {
	w, err := readGitWords(args, cleanOptions)
	if err != nil {
		return true
	}
	return !w.on("dry-run") && (w.sets("force") || w.sets("interactive"))
}

// unforcedCleanDeletes reports whether a clean that sets neither -f nor -i
// deletes all the same: git runs one when clean.requireForce is false. The
// command may set that itself (setsGitConfig), and any config scope on disk
// may hold it, read in the repository the clean runs in (requireForce). A
// dry run deletes nothing, and words belt cannot read already count as a
// delete (cleanDiscards).
func (g *GitDiscard) unforcedCleanDeletes(
	ctx context.Context,
	c gitInvocation,
	steps []walkStep,
	i int,
	beside bool,
) bool {
	if c.sub != "clean" {
		return false
	}
	if w, err := readGitWords(c.args, cleanOptions); err != nil || w.on("dry-run") {
		return false
	}
	return setsGitConfig(steps, i, c, beside) || !g.requireForce(ctx, c.dir)
}

// setsGitConfig reports whether the command may hand the git call c at
// steps[i] config the repository does not hold: its own -c or --config-env,
// a config variable set in front of it or exported before it, or a step
// before it, or beside it, that writes git config or sets such a variable
// (retargetsPush, setsConfigEnv).
func setsGitConfig(steps []walkStep, i int, c gitInvocation, beside bool) bool {
	s := steps[i]
	if pre, _ := beforeGit(s.tokens); c.configured || s.configEnv || overridesConfig(pre) {
		return true
	}
	for j, o := range steps {
		if j != i && (j < i || beside) && (retargetsPush(o) || setsConfigEnv(o)) {
			return true
		}
	}
	return false
}

// withWorkTree returns the git call c at steps[i] with no directory when
// the command may point it at another work tree than the one its config
// names now: a setting it runs with may set core.worktree (namesWorkTree,
// callSettings), or a step before it, or beside it, may change the key
// (changesWorkTree). Like --work-tree, that names a tree only git itself
// can find, and a git status belt reads before the command runs would see
// the old one.
func withWorkTree(c gitInvocation, steps []walkStep, i int, beside bool) gitInvocation {
	moved := namesWorkTree(callSettings(c, steps, i))
	for j, s := range steps {
		moved = moved || j != i && (j < i || beside) && changesWorkTree(s)
	}
	if moved {
		c.dir = ""
	}
	return c
}

// namesWorkTree reports whether a setting a git call runs with
// (callSettings) may set core.worktree: the key itself, an include that
// may set it, or a key the shell may still rewrite.
func namesWorkTree(settings []callSetting) bool {
	return slices.ContainsFunc(settings, func(s callSetting) bool {
		return s.anyKey || s.key == "core.worktree" || s.key == "include.path" ||
			strings.HasPrefix(s.key, "includeif.") && strings.HasSuffix(s.key, ".path")
	})
}

// changesWorkTree reports whether one step may change the core.worktree a
// git config file holds: a write into the file other than git config
// (writesGitConfigFile), or a git config call that may set the key
// (configWriteSettings, namesWorkTree) or drop it (dropsWorkTree). Words a
// command in front of git may hand over may make any call a write. A
// comment or a text body changes nothing.
func changesWorkTree(s walkStep) bool {
	if s.prose {
		return false
	}
	if writesGitConfigFile(s) {
		return true
	}
	c, ok := segmentGitCommand(s.tokens, "")
	if !ok || c.sub != "config" {
		return false
	}
	return namesWorkTree(configWriteSettings(c.args, fedOperands(s.tokens))) ||
		dropsWorkTree(c.args)
}

// dropsWorkTree reports whether a git config call may remove a
// core.worktree a config file holds, or bring one in, other than by
// setting it: an unset of the key, a removal or rename of the core
// section, from it or to it, or an edit, which may change any key. A name
// the shell may still rewrite may be the key or the section. In a call
// that is no plain read, such a word where an option may stand may be any
// option or subcommand.
func dropsWorkTree(args []string) bool {
	op, names, unread := readConfigClear(args)
	switch op {
	case "":
		return unread && !gitConfigReads(args, names)
	case "edit":
		return true
	}
	want, n := "core.worktree", 1
	if op == "section" {
		want, n = "core", 2
	}
	return slices.ContainsFunc(names[:min(n, len(names))], func(w string) bool {
		return mayExpand(w) || strings.ToLower(unquoteWord(w)) == want
	})
}

// configClearOps say what each configClearFlags and configClearSubs word
// makes a git config call do: unset a key, remove or rename a section, or
// edit the file.
var configClearOps = map[string]string{
	"--unset": "unset", "--unset-all": "unset", "unset": "unset",
	"--remove-section": "section", "--rename-section": "section",
	"remove-section": "section", "rename-section": "section",
	"-e": "edit", "--edit": "edit", "edit": "edit",
}

// readConfigClear reads the words of a git config call: what a clear
// option or subcommand makes it do (configClearOps), "" for none, and the
// other words that are no option, in order. unread says a word the shell
// may still rewrite came up before the first of them: git config reads
// options up to the first other word, so only there may one be an option.
func readConfigClear(args []string) (op string, names []string, unread bool) {
	for i := 0; i < len(args); i++ {
		unread = unread || len(names) == 0 && mayExpand(args[i])
		switch w := unquoteWord(args[i]); {
		case configClearFlags[w]:
			op = configClearOps[w]
		case gitConfigValueFlags[w]:
			i++
		case strings.HasPrefix(w, "-"):
		case op == "" && len(names) == 0 && configClearSubs[w]:
			op = configClearOps[w]
		default:
			names = append(names, args[i])
		}
	}
	return op, names, unread
}

// gitConfigReads reports whether a git config call is a read as written: a
// read flag in its words, or get or list as the first of the names
// readConfigClear returns.
func gitConfigReads(args, names []string) bool {
	if len(names) > 0 && (names[0] == "get" || names[0] == "list") {
		return true
	}
	return slices.ContainsFunc(
		args,
		func(a string) bool { return gitConfigReadFlags[unquoteWord(a)] },
	)
}

// cleanRequiresForce reports whether git in dir refuses a clean without -f
// or -i: clean.requireForce as every config scope git reads sets it, true
// when none does. fsmonitor is off for the read, so no repo config runs a
// program. A value git cannot read as a boolean, a dir belt cannot name and
// a read past ctx all read as false, so the clean counts as a delete.
func cleanRequiresForce(ctx context.Context, dir string) bool {
	out := gitloc.Output(
		ctx, dir, "-c", "core.fsmonitor=false", "config", "--type=bool", "--default=true",
		"--get", "clean.requireForce",
	)
	return out == "true"
}

// worktreeDeletes: `worktree remove` deletes a linked worktree with its
// HEAD and HEAD reflog, so every remove counts: commits only they hold go
// with it, forced or not. With --force (twice for a locked worktree) the
// changes and untracked files go too; without it git refuses a tree that
// has them. A prune deletes the HEAD and HEAD reflog of each worktree whose
// folder is gone, so one counts unless it is a dry run (-n), and so does one
// a command in front of git may hand more words (fed). judge reads the
// words. git takes the subcommand from the first word alone, so one the
// shell may still rewrite may be either, and so may a missing one a command
// in front of git hands over (fed).
func worktreeDeletes(args []string, fed bool) bool {
	if len(args) == 0 {
		return fed
	}
	switch args[0] {
	case "remove":
		return true
	case "prune":
		w, err := readGitWords(args[1:], worktreePruneOptions)
		return fed || err != nil || !w.on("dry-run")
	}
	return !strings.HasPrefix(args[0], "-") && !asWritten(args[0])
}

// applyWrites: apply rewrites the files its patches touch, and may drop
// edits either way: -R reverts them, and a forward hunk replaces the lines
// it matches. It writes nothing when it only reports (applyReports), and
// keeps the worktree with --cached, which like a mixed reset only changes
// the index. --build-fake-ancestor writes its file in any mode.
func applyWrites(args []string) bool {
	w, err := readGitWords(args, applyOptions)
	switch {
	case err != nil || w.on("build-fake-ancestor"):
		return true
	case w.on("cached"):
		return false
	}
	return !applyReports(w)
}

// applyReports reports whether apply only checks or describes its patches:
// --check never applies them, and --stat, --numstat and --summary turn
// applying off unless --apply turns it back on. The last of an option and
// its --no- form decides. main-checkout reads apply through it too.
func applyReports(w gitWords) bool {
	if w.on("check") {
		return true
	}
	return (w.on("stat") || w.on("numstat") || w.on("summary")) && !w.on("apply")
}

// readTreeUpdates: read-tree writes the worktree with -u, over uncommitted
// edits with --reset and over staged ones with -m, and --index-output
// writes the index over whatever file it names. -n leaves both a dry run.
// Without either only the index changes, as in a mixed reset.
func readTreeUpdates(args []string) bool {
	w, err := readGitWords(args, readTreeOptions)
	return err != nil || ((w.sets("u") || w.sets("index-output")) && !w.on("dry-run"))
}

// checkoutIndexForces: checkout-index overwrites a worktree file from the
// index only with --force; without it an existing file is left alone, and
// --temp writes to new temporary files instead.
func checkoutIndexForces(args []string) bool {
	w, err := readGitWords(args, checkoutIndexOptions)
	return err != nil || (w.on("force") && !w.on("temp"))
}

// rmDeletes: rm deletes a file that differs from HEAD only with --force;
// without it git refuses one, --cached keeps the worktree file, and -n
// deletes nothing.
func rmDeletes(args []string) bool {
	w, err := readGitWords(args, rmOptions)
	return err != nil || (w.on("force") && !w.on("cached") && !w.on("dry-run"))
}

// mvOverwrites: mv overwrites a file at the destination only with --force;
// without it git refuses one that exists, and -n moves nothing.
func mvOverwrites(args []string) bool {
	w, err := readGitWords(args, mvOptions)
	return err != nil || (w.on("force") && !w.on("dry-run"))
}

// gitStatusPorcelain runs `git status --porcelain` in dir. ok is false when
// dir is empty or git fails (not a repo), which the guard treats as dirty.
// A submodule's `ignore` setting is overridden: under submodule.recurse a
// reset rewrites a dirty submodule that plain status would hide. So is
// status.showUntrackedFiles, which can hide every untracked file: normal
// lists an untracked directory once, as the default does, which is enough
// to tell a clean tree from a dirty one. The run stops at ctx (execGit).
func gitStatusPorcelain(ctx context.Context, dir string, extra ...string) (string, bool) {
	if dir == "" {
		return "", false
	}
	args := append(
		[]string{"status", "--porcelain", "--ignore-submodules=none", "--untracked-files=normal"},
		extra...,
	)
	out, _, err := execGit(ctx, gitExec{dir: dir}, args...)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}
