package guard

import (
	"slices"
	"strings"
)

// A ref name or a gh word may hold a read of the current branch
// ("$(git branch --show-current)") or a variable the line sets to one. belt
// reads it by running the read itself before the line runs, so the branch it
// finds is the one the call gets only where no other command of the line
// may move the branch or the shell's folder first, or while the read runs.

// currentBranchArgs returns the git arguments of a substitution's code when
// it is a whole currentBranchCommands read.
func currentBranchArgs(code string) ([]string, bool) {
	words := strings.Fields(code)
	if !currentBranchCommands[strings.Join(words, " ")] {
		return nil, false
	}
	return words[1:], true
}

// currentBranch runs the git read args in the shell's folder of the call at
// s and returns the branch it prints. ok is false where that may not be the
// branch the call gets: the walk does not know the folder, the line may set
// a variable git reads or run a command again or beside the others
// (publishLine.loose), a command before the call may move the branch
// (keepsBranch), or git prints nothing. A call a pipe or a & runs beside the
// commands after it keeps unsure, to deny once the walk shows one of those
// may move the branch (publishLine.unsureBranchReads).
func (s callSite) currentBranch(args []string, unsure publication) (string, bool) {
	l := s.walked
	if l == nil || l.loose || l.toolEnv || s.step.cwd == "" || !s.step.cwdSure ||
		slices.ContainsFunc(l.steps[:s.index], movesBranch) {
		return "", false
	}
	branch := l.git(s.step.cwd, args...)
	if branch == "" {
		return "", false
	}
	if s.step.after == jointPipe || s.step.after == jointBg {
		l.besides = append(l.besides, besideRead{at: s.index, pub: unsure})
	}
	return branch, true
}

// currentBranchVar reads a variable the line sets to the current branch in
// the one shape branchVars vouches for: the line moves the shell nowhere, so
// the read ran in the call's folder, and with no command before the call
// that may move the branch (currentBranch) it found the branch belt finds.
func (s callSite) currentBranchVar(name string, unsure publication) (string, bool) {
	if s.walked == nil || !s.walked.branchVar(name, s.line) {
		return "", false
	}
	return s.currentBranch([]string{"branch", "--show-current"}, unsure)
}

// keepsBranch reports whether a step leaves the current branch and the
// shell's folder as a later read of the branch finds them: text no shell
// runs, assignments alone of no variable git reads (at, runAt, past the
// tokens), or a step keepsHead vouches for. A cd the walk follows is no
// step: the steps after it carry its folder.
func keepsBranch(s walkStep, at int) bool {
	switch {
	case s.prose:
		return true
	case s.unread || s.defines || s.opaque.what != "":
		return false
	case at >= len(s.tokens):
		return len(s.targets) == 0 && !stepSetsToolEnv(s, at)
	}
	c, isGit := segmentGitCommand(s.tokens, s.dir)
	return keepsHead(s, c, isGit)
}

// movesBranch reports whether a step of the line may move the branch.
func movesBranch(st lineStep) bool {
	return !st.keepsBranch
}

// besideRead is a read of the current branch in a call (at, its step) a pipe
// or a & runs beside the commands after it, with the publication that denies
// it when one of those may move the branch.
type besideRead struct {
	at  int
	pub publication
}

// unsureBranchReads returns the publications of the reads in besides that
// a command after them may race.
func (l *publishLine) unsureBranchReads() []publication {
	var pubs []publication
	for _, b := range l.besides {
		if slices.ContainsFunc(l.steps[b.at+1:], movesBranch) {
			pubs = append(pubs, b.pub)
		}
	}
	return pubs
}

// branchVar reports whether the command sets name to the current branch in
// the one shape branchVars vouches for, with its pushes read once per line.
func (l *publishLine) branchVar(name, command string) bool {
	if l.branchVars == nil {
		var pushes []gitPush
		for _, c := range gitCommandsAt(command, "", "push") {
			pushes = append(pushes, parsePushArgs(c))
		}
		l.branchVars = map[string]bool{}
		for v := range branchVars(command, pushes) {
			l.branchVars[v] = true
		}
	}
	return l.branchVars[name]
}
