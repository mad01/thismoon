package guard

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/mad01/thismoon/tools/belt/internal/cslindex"
)

// stopState is what git reads to tell that an operation is stopped: refs,
// which git reads for either ref backend, and folders in the work tree's git
// directory. A cherry-pick's --abort also ends a stopped revert and the other
// way round, and a range of picks or reverts may leave only the sequencer
// folder. A rebase stops in rebase-merge or rebase-apply, and an am in
// rebase-apply.
var stopState = map[string]struct{ refs, dirs []string }{
	"merge":       {refs: []string{"MERGE_HEAD"}},
	"cherry-pick": {refs: []string{"CHERRY_PICK_HEAD", "REVERT_HEAD"}, dirs: []string{"sequencer"}},
	"revert":      {refs: []string{"CHERRY_PICK_HEAD", "REVERT_HEAD"}, dirs: []string{"sequencer"}},
	"rebase":      {dirs: []string{"rebase-merge", "rebase-apply"}},
	"am":          {dirs: []string{"rebase-apply"}},
}

// plainSequencerEnd reports whether c plainly ends a stopped operation: one
// word, an --abort or --skip of sequencerDrops in any prefix of its name,
// with nothing the shell may still change and no word a command in front
// of git may add (fed). Any other form keeps the clean-tree rule.
func plainSequencerEnd(c gitInvocation, fed bool) bool {
	drops, ok := sequencerDrops[c.sub]
	if !ok || fed || len(c.args) != 1 {
		return false
	}
	name, long := strings.CutPrefix(c.args[0], "--")
	return long && name != "" && slices.ContainsFunc(drops, func(d string) bool {
		return strings.HasPrefix(d, name)
	})
}

// nothingStopped reports whether c ends an operation (sequencerDrops) that
// git reads as not stopped in the tree, in any form: git then refuses an
// --abort or --skip and changes nothing. Not when a command in front of git
// may hand it words (fed), nor when a step before it in the command may
// start one (unsure).
func (g *GitDiscard) nothingStopped(c gitInvocation, fed bool, unsure error) bool {
	if _, ok := sequencerDrops[c.sub]; !ok || fed || unsure != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), proofBudget)
	defer cancel()
	stopped, err := g.stopped(ctx, c.dir, c.sub)
	return err == nil && !stopped
}

// judgeEnd judges the plain end of a stopped operation (plainSequencerEnd).
// It passes when the end keeps the tree (endKeeps), unless a step may
// change the files that reads (filesShifted): which files are untracked or
// ignored, the index, or HEAD. Anything else is judged as judgeTree judges
// a discard, a stopped conflict included.
func (g *GitDiscard) judgeEnd(statuses context.Context, c gitInvocation, unsure error) error {
	if filesShifted(unsure) {
		return unsure
	}
	keeps := g.endKeeps(statuses, c)
	switch {
	case statuses.Err() != nil:
		return errStatusSlow
	case keeps:
		return nil
	}
	return g.proveUnless(c, unsure)
}

// endKeeps reports whether the end of a stopped operation drops nothing:
// no tracked file has a change, and no ignored file sits where the end
// writes. git 2.56 refuses each end when the commit it checks out holds an
// untracked file in the way, and keeps the file
// (TestGitDiscardStoppedEndRefuses). It overwrites an ignored file at such
// a path in the --abort of a cherry-pick, revert, rebase or am and in the
// --skip of the first three. An --abort writes only the paths of the
// commit it returns to that HEAD lacks (abortBrings), so an ignored file
// elsewhere keeps; a --skip goes on to steps belt does not read, so any
// ignored file counts. A merge returns to HEAD, whose every path a tree
// with no tracked change holds in its index, so no ignored file is in its
// way.
func (g *GitDiscard) endKeeps(statuses context.Context, c gitInvocation) bool {
	extra := "--ignored"
	if c.sub == "merge" {
		extra = "--untracked-files=no"
	}
	out, ok := g.status(statuses, c.dir, extra)
	if !ok {
		return false
	}
	var ignored []string
	for line := range strings.SplitSeq(out, "\n") {
		switch name, ok := strings.CutPrefix(line, "!! "); {
		case line == "" || strings.HasPrefix(line, "??"):
		case ok:
			ignored = append(ignored, name)
		default:
			return false
		}
	}
	if len(ignored) == 0 {
		return true
	}
	if !strings.HasPrefix("abort", strings.TrimPrefix(c.args[0], "--")) {
		return false
	}
	back, err := abortBrings(statuses, c.dir, c.sub)
	return err == nil && !overwritesIgnored(ignored, back)
}

// abortBrings lists the paths the --abort of the operation sub stopped at
// dir writes that HEAD lacks: the files of the commit it returns to
// (abortReturn) that HEAD does not track, read tree to tree with renames
// off, so a moved file counts at its old path.
func abortBrings(ctx context.Context, dir, sub string) ([]string, error) {
	ret, err := abortReturn(ctx, dir, sub)
	if err != nil {
		return nil, err
	}
	out, err := runProofGit(ctx, dir,
		"diff-tree", "-r", "-z", "--name-only", "--no-renames", "--diff-filter=A", "HEAD", ret)
	if err != nil {
		return nil, err
	}
	return nulFields(out), nil
}

// abortReturn names the commit the --abort of the operation sub stopped at
// dir returns the tree to, as git 2.56 reads it (TestGitDiscardAbortReturn):
// a rebase the orig-head file of its state folder, rebase-apply first, an
// am the ORIG_HEAD ref as it stands, a range of picks or reverts the head
// file of the sequencer folder, and a single pick or revert HEAD itself.
func abortReturn(ctx context.Context, dir, sub string) (string, error) {
	var files []string
	switch sub {
	case "am":
		return "ORIG_HEAD", nil
	case "rebase":
		files = []string{"rebase-apply/orig-head", "rebase-merge/orig-head"}
	case "cherry-pick", "revert":
		files = []string{"sequencer/head"}
	default:
		return "", fmt.Errorf("no --abort return for %s", sub)
	}
	args := []string{"rev-parse", "--path-format=absolute"}
	for _, f := range files {
		args = append(args, "--git-path", f)
	}
	out, err := runProofGit(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	for file := range strings.SplitSeq(strings.TrimSuffix(string(out), "\n"), "\n") {
		if !present(file) {
			continue
		}
		text, ok := cslindex.SmallFile(file)
		oid := strings.TrimSpace(text)
		if !ok || !objectName(oid) {
			return "", fmt.Errorf("belt cannot read the commit in %s", file)
		}
		return oid, nil
	}
	if sub == "rebase" {
		return "", errors.New("a stopped rebase has no orig-head file")
	}
	return "HEAD", nil
}

// objectName reports whether s is a full object id, SHA-1 or SHA-256.
func objectName(s string) bool {
	return (len(s) == 40 || len(s) == 64) &&
		!strings.ContainsFunc(s, func(r rune) bool { return !isHexDigit(r) })
}

// overwritesIgnored reports whether an ignored path git status lists (a
// folder ends in /) sits where an --abort writes the paths back: at one of
// them, at a folder on the way to one, or under one. Paths compare without
// case, as a case-insensitive file system finds them, and a quoted path
// belt cannot unquote counts.
func overwritesIgnored(ignored, back []string) bool {
	files, dirs := map[string]bool{}, map[string]bool{}
	for _, p := range back {
		p = strings.ToLower(p)
		files[p] = true
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	for _, p := range ignored {
		if strings.HasPrefix(p, `"`) {
			unquoted, err := strconv.Unquote(p)
			if err != nil {
				return true
			}
			p = unquoted
		}
		p = strings.ToLower(strings.TrimSuffix(p, "/"))
		if files[p] || dirs[p] {
			return true
		}
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			if files[d] {
				return true
			}
		}
	}
	return false
}

// stoppedOperation reports whether the work tree at dir holds the state git
// reads to tell that sub is stopped (stopState), as git finds it from dir.
// err is set when git could not tell.
func stoppedOperation(ctx context.Context, dir, sub string) (bool, error) {
	st := stopState[sub]
	if len(st.dirs) > 0 {
		args := []string{"rev-parse", "--path-format=absolute"}
		for _, d := range st.dirs {
			args = append(args, "--git-path", d)
		}
		out, err := runProofGit(ctx, dir, args...)
		if err != nil {
			return false, err
		}
		paths := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(paths) != len(st.dirs) {
			return false, fmt.Errorf("git rev-parse --git-path printed %q", out)
		}
		if slices.ContainsFunc(paths, present) {
			return true, nil
		}
	}
	for _, ref := range st.refs {
		_, code, err := runProofGitCode(ctx, dir, nil, "rev-parse", "-q", "--verify", ref)
		switch {
		case err != nil:
			return false, err
		case code == 0:
			return true, nil
		case code != 1:
			return false, fmt.Errorf("git rev-parse --verify %s exited %d", ref, code)
		}
	}
	return false, nil
}
