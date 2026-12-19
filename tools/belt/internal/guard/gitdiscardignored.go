package guard

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// ignoredRule says when a discard on a tree git status reads as clean
// passes while ignored files stand in it.
const ignoredRule = "On a clean tree it passes only when what it writes from tracks no path " +
	"an ignored file holds."

// ignoredLoss is why a discard on a tree git status reads as clean may lose
// an ignored file; gitDiscardReason ends it with ignoredRule.
type ignoredLoss struct{ reason string }

func (e ignoredLoss) Error() string { return e.reason }

// ignoredOverwrites returns the first ignored file a discard on a tree git
// status reads as clean overwrites, nil for none. git status lists no
// ignored file, yet a reset, read-tree, checkout or restore that writes
// from a tree tracking a path an ignored file holds overwrites that file,
// and so does a forced checkout or switch to it (git 2.56); an unforced
// one is a plain move (moveOverwrites). The paths at
// stake are those the tree has and the index lacks: on a clean tree, a
// file there (inTheWay) is ignored, unless the index tracks it as a parent
// the tree turns into a directory. The tree is read as the command finds
// it, so a step before it that moves the ref (a fetch) is not seen. A
// checkout or switch reads its source as git does (checkoutSources): a
// local branch before a tag of the same name, and for a move a
// remote-tracking branch git creates the branch from. A source belt cannot
// read (writeSource) passes only when no ignored file stands in the tree at
// all.
func ignoredOverwrites(ctx context.Context, c gitInvocation, fed bool) error {
	src, paths, ok := writeSource(c, fed)
	switch {
	case !ok:
		return anyIgnored(ctx, c.dir, "belt cannot tell what it writes from")
	case src == "" || src == "HEAD" || src == "@":
		return nil // the index or HEAD, which track no ignored file on a clean tree
	}
	srcs := []string{src}
	if c.sub == "checkout" || c.sub == "switch" {
		var err error
		if srcs, err = checkoutSources(ctx, c.dir, src, len(paths) == 0); err != nil {
			return anyIgnored(ctx, c.dir, "belt could not read "+src)
		}
	}
	top, err := runProofGit(ctx, c.dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return anyIgnored(ctx, c.dir, "belt could not find the top of the work tree")
	}
	for _, s := range srcs {
		if err := ignoredFrom(ctx, c.dir, strings.TrimSpace(string(top)), s, paths); err != nil {
			return err
		}
	}
	return nil
}

// ignoredFrom returns the first ignored file writing paths (none for
// every one) of the tree src over the clean work tree at top, run from dir,
// overwrites.
func ignoredFrom(ctx context.Context, dir, top, src string, paths []string) error {
	args := append(
		[]string{"diff-index", "--cached", "--name-status", "-z", "--no-renames", src, "--"},
		paths...)
	out, err := runProofGit(ctx, dir, args...)
	if err != nil {
		return anyIgnored(ctx, dir, "belt could not read "+src)
	}
	added, tracked := treeOnly(out)
	for _, p := range inTheWay(top, added) {
		if !tracked[p] {
			return ignoredLoss{fmt.Sprintf("git writes %s over the ignored file `%s`", src, p)}
		}
	}
	return nil
}

// treeOnly reads the output of `git diff-index --cached -z --name-status
// <tree>`: the paths the tree has and the index lacks (D), and the paths
// the index has and the tree lacks (A).
func treeOnly(out []byte) (added []string, tracked map[string]bool) {
	fields := nulFields(out)
	tracked = map[string]bool{}
	for i := 0; i+1 < len(fields); i += 2 {
		switch fields[i] {
		case "D":
			added = append(added, fields[i+1])
		case "A":
			tracked[fields[i+1]] = true
		}
	}
	return added, tracked
}

// anyIgnored is the loss of a discard whose source belt cannot read, for
// why: nil when git status lists no ignored file in the tree at dir.
func anyIgnored(ctx context.Context, dir, why string) error {
	out, ok := gitStatusPorcelain(ctx, dir, "--ignored")
	if ok && out == "" {
		return nil
	}
	return ignoredLoss{why + ", and ignored files it may overwrite stand in the tree"}
}

// writeSource returns the tree a discard writes the worktree from, with
// the paths it writes (none for every one): a reset's target, a
// read-tree's tree, a checkout or restore's source (readDiscardSpec), a
// forced checkout or switch's target (switchSource). src is "" for one that
// writes from the index or from no tree. ok is false when belt cannot read
// it: words a command in front of git may hand over (fed), a form neither
// reader takes, a ref the shell may still rewrite (plainRef).
func writeSource(c gitInvocation, fed bool) (src string, paths []string, ok bool) {
	if !slices.Contains([]string{"reset", "read-tree", "checkout", "restore", "switch"}, c.sub) {
		return "", nil, true
	}
	if fed {
		return "", nil, false
	}
	spec, err := readDiscardSpec(c)
	switch {
	case err != nil && (c.sub == "checkout" || c.sub == "switch"):
		return switchSource(c)
	case err != nil:
		return "", nil, false
	case spec.kind == pathRestore:
		return spec.source, spec.pathspecs, spec.source == "" || plainRef(spec.source)
	case spec.kind == hardReset || spec.kind == mergeReset || spec.kind == treeRead:
		return spec.source, nil, plainRef(spec.source)
	}
	return "", nil, false
}

// switchSource returns the branch or commit a forced checkout or switch
// moves to, read as the move parsers read it (readMoveArgs): HEAD when it
// names none (`checkout -f`, `switch -f -c new`), the index for a checkout
// of paths after -- alone, the first word otherwise, with `-` read as
// @{-1}, the branch git moves back to. A word the parsers do not know,
// patch mode, and a switch with -- are not read.
func switchSource(c gitInvocation) (string, []string, bool) {
	flags := checkoutFlags
	if c.sub == "switch" {
		flags = switchFlags
	}
	m := readMoveArgs(c.args, flags)
	switch {
	case m.unknown || m.paths || (m.dashdash && c.sub == "switch"):
		return "", nil, false
	case len(m.positional) == 0 && m.dashdash:
		return "", nil, true
	case len(m.positional) == 0:
		return "HEAD", nil, true
	case m.positional[0] == "-":
		return "@{-1}", nil, true
	}
	return m.positional[0], nil, plainRef(m.positional[0])
}
