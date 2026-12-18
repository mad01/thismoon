package hint

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/guard"
)

// CommitPolicyID identifies the commit-policy hint.
const CommitPolicyID = "commit-policy"

// mainBranches are the branches the hint watches — the same set the
// git-push-main guard denies pushes to.
var mainBranches = map[string]bool{"main": true, "master": true}

// CommitPolicy advises when a `git commit` lands on a repo's default branch.
// It is the post-commit half of the branch-discipline pair: the git-push-main
// guard denies the push, this hint catches the mistake earlier — right after
// the commit, while moving it to a branch is still a two-command fix. Repos
// where committing straight to main is the norm (a dotfiles repo, say) are
// opted out via hints.commit-policy.exclude_repos, the same canonical
// host/owner/repo patterns the guard's allow_repos reads.
type CommitPolicy struct {
	cfg config.Config
	// resolveBranch returns the current branch of the repo at dir, or ""
	// when it cannot be determined. Injectable for tests.
	resolveBranch func(dir string) string
	// resolveRepo returns the canonical host/owner/repo identity of the
	// repo at dir, or "" when it has no resolvable origin. Injectable for
	// tests.
	resolveRepo func(dir string) string
	// resolveRoot returns the working-tree root of the repo at dir, where
	// the .belt.yaml overlay lives, or "" outside a repo. Injectable for
	// tests.
	resolveRoot func(dir string) string
	// landed reports whether a commit just landed in the repo at dir.
	// Injectable for tests.
	landed func(dir string) bool
}

// NewCommitPolicy builds the hint with the real git-backed resolvers.
func NewCommitPolicy(cfg config.Config) *CommitPolicy {
	return &CommitPolicy{
		cfg:           cfg,
		resolveBranch: gitCurrentBranch,
		resolveRepo:   guard.CanonicalRepoAt,
		resolveRoot:   gitTopLevel,
		landed:        gitCommitLanded,
	}
}

func (h *CommitPolicy) ID() string    { return CommitPolicyID }
func (h *CommitPolicy) Event() string { return EventBash }

// Check fires when a commit in the command ran on a protected branch of a
// repo that is not opted out. The default protected set is main/master; a
// repo-local .belt.yaml overlay can replace the set, opt the repo out (or
// back in over the machine's exclude_repos), and append its own message
// (docs/adr/0012). A repo with no resolvable origin stays silent — unlike
// the push guard there is nothing upstream to protect, and a scratch
// `git init` repo lives its whole life on its default branch.
//
// The branch is read in the directory the commit ran in (GitCommitDirs: a
// tracked cd, a git -C target, else the session cwd), so a commit inside a
// linked worktree is judged by the worktree's branch, not the session
// checkout's. git answers for the worktree on its own; nothing
// worktree-specific is needed once the directory is right.
//
// The advice says the commit landed, so it needs one: a dry run is skipped
// from the command, and any other commit only counts when the repo's newest
// HEAD reflog entry is a commit from the last landedWindow (gitCommitLanded).
// That covers a commit that failed or that a hook stopped, whose exit status
// the hook payload does not carry: Claude Code's Bash tool_response holds
// stdout and stderr, and a commit inside a chain exits on its own anyway.
func (h *CommitPolicy) Check(in Input) *Advice {
	if in.Command == "" {
		return nil
	}
	for _, dir := range guard.GitRecordingCommitDirs(in.Command, in.Cwd) {
		if dir == "" {
			// The commit ran in a directory only a shell can name: a cd or
			// git -C with a variable, `cd -`, or a substitution. A hint
			// that cannot tell stays quiet, where the push guard fails
			// closed, and never falls back to the session cwd
			// (docs/adr/0058).
			continue
		}
		overlay, err := loadRepoOverlay(h.resolveRoot(dir))
		if err != nil {
			// A broken repo file draws one line on every commit there
			// until it is fixed (docs/adr/0012).
			return &Advice{Hint: CommitPolicyID, Text: fmt.Sprintf(
				"could not evaluate this repo's commit policy: %s — fix or remove the file.",
				oneLine(err.Error()))}
		}
		local := overlay.Hints[CommitPolicyID]
		branch := h.resolveBranch(dir)
		if len(local.ProtectedBranches) > 0 {
			if !branchMatches(local.ProtectedBranches, branch) {
				continue
			}
		} else if !mainBranches[branch] {
			continue
		}
		repo := h.resolveRepo(dir)
		if repo == "" {
			continue
		}
		if local.Exclude != nil {
			if *local.Exclude {
				continue
			}
		} else if h.cfg.DirectMain(repo) || h.cfg.HintRepoExcluded(CommitPolicyID, repo) {
			// direct_main_repos states the workflow this hint advises
			// about, so it silences the advice; commit-policy is the
			// list's only hint-side reader (docs/adr/0013).
			continue
		}
		if !h.landed(dir) {
			// Last, because it is the one check that reads the reflog.
			continue
		}
		return &Advice{Hint: CommitPolicyID, Text: commitAdvice(repo, branch, local.Message)}
	}
	return nil
}

// commitAdvice names the violation and hands back the exact recovery, so the
// model can act without guessing: the branch switch carries the commit along
// and the branch -f drops the local default branch back onto the remote. A
// repo-authored overlay message is appended when present. The repo name comes
// from the checkout's origin URL, which its .git/config sets, so it is folded
// onto one line like the message.
func commitAdvice(repo, branch, message string) string {
	repo = oneLine(repo)
	s := fmt.Sprintf(
		"this commit landed on %s of %s, and %s is not opted out of the commit policy — "+
			"changes there go feature branch + PR. Move it before pushing: "+
			"git switch -c <branch> (the commit comes along), then git branch -f %s origin/%s. "+
			"If direct commits are actually this repo's workflow, add it to "+
			"the top-level direct_main_repos list instead.",
		branch, repo, repo, branch, branch)
	if message != "" {
		s += " Repo policy: " + message
	}
	return s
}

// gitCurrentBranch shells out to git; "" when dir is empty, not a repo, or
// git fails — all of which degrade to silence.
func gitCurrentBranch(dir string) string {
	return gitLine(dir, "rev-parse", "--abbrev-ref", "HEAD")
}

// landedWindow is how old the newest commit in a HEAD reflog may be and still
// count as the one the command made. The hint runs once the whole Bash call
// returns, so the window has to cover what ran after the commit in the same
// call. A call that commits and fails within the window of an earlier commit
// still draws the advice, and that earlier commit is on the branch.
const landedWindow = time.Minute

// gitCommitLanded reports whether the newest HEAD reflog entry of the repo at
// dir is a commit from the last landedWindow. A commit that failed, that a
// hook stopped, or that the command never reached leaves the reflog as it
// was. A command that moves HEAD again after its commit (a pull --rebase)
// reads as no commit, as does a repo with no reflog or a git that does not
// answer within inflightGitTimeout: silence, never a guess.
func gitCommitLanded(dir string) bool {
	out, err := gitWithin(dir, "reflog", "-1", "--date=unix", "--format=%gd%x09%gs")
	if err != nil {
		return false
	}
	return recentCommitEntry(strings.TrimSpace(string(out)), time.Now().Add(-landedWindow))
}

// recentCommitEntry reports whether a reflog line, as `HEAD@{<unix
// seconds>}<tab><subject>`, records a commit no older than cutoff. git
// commit writes the subject as `commit: <message>`, or `commit (amend):`,
// `commit (initial):`, `commit (merge):` and `commit (cherry-pick):`.
func recentCommitEntry(line string, cutoff time.Time) bool {
	selector, subject, ok := strings.Cut(line, "\t")
	if !ok || !strings.HasPrefix(subject, "commit:") && !strings.HasPrefix(subject, "commit (") {
		return false
	}
	_, stamp, _ := strings.Cut(selector, "@{")
	secs, err := strconv.ParseInt(strings.TrimSuffix(stamp, "}"), 10, 64)
	return err == nil && !time.Unix(secs, 0).Before(cutoff)
}
