package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// moveRule says when a plain move passes and the ways past it.
const moveRule = "It passes only when what it writes from tracks no path an ignored file " +
	"holds. Move the ignored file aside first; a checkout, switch or merge with " +
	"--no-overwrite-ignore stops at it instead."

// moveReason is what the model reads when a plain move may overwrite an
// ignored file, why naming the file or the reason belt cannot tell.
func moveReason(why error) string {
	return "this may overwrite an ignored file git status does not list: " + why.Error() + ". " +
		moveRule + " " + gitDiscardAsk
}

// errMoveSlow is the loss of a plain move whose reads did not finish within
// the check's budget.
var errMoveSlow = errors.New(
	"git did not answer in time, so belt cannot tell which ignored files it overwrites",
)

// plainMove is what a git call that writes the work tree from another
// commit without -f writes from (sources), and whether git takes a local
// branch of each word first (branchFirst, a checkout or switch). read is
// false when belt cannot read the words.
type plainMove struct {
	sources     []moveSource
	branchFirst bool
	read        bool
}

// moveSource is one tree a plain move writes the work tree from: rev as git
// reads it, and, when base is set, only at the paths base and rev differ
// in, as a cherry-pick or revert writes (changedOnly). name is what a
// denial calls it.
type moveSource struct {
	rev, base, name string
}

// wholeTree is the moveSource that writes all of rev's tree.
func wholeTree(rev string) moveSource {
	return moveSource{rev: rev, name: rev}
}

// sourcesOf returns the moveSources that write all of each word's tree,
// `-` read as @{-1}, and whether belt reads every word (plainRef).
func sourcesOf(words []string) ([]moveSource, bool) {
	out := make([]moveSource, 0, len(words))
	read := true
	for _, w := range words {
		w = previousWord(w)
		out = append(out, wholeTree(w))
		read = read && plainRef(w)
	}
	return out, read
}

// previousWord reads a move's `-` as @{-1}, what git moves back to.
func previousWord(word string) string {
	if word == "-" {
		return "@{-1}"
	}
	return word
}

// readPlainMove reads a checkout or switch to a branch or commit, a merge,
// a reset --keep, a pull, a rebase, a cherry-pick and a revert. git keeps
// local changes there and stops at an untracked file in the way, but
// overwrites an ignored file the source tracks (git 2.56). ok is false for
// any other call, for one that writes from HEAD alone (`checkout -b new`,
// `switch -c new`, a reset --keep with no commit), for one that goes on
// with or leaves a stopped operation (--continue, --quit), and for one
// that keeps ignored files (--no-overwrite-ignore). c is the checkout as
// sortCheckoutOperands sorted it, so a path checkout reads as one.
func readPlainMove(c gitInvocation) (plainMove, bool) {
	read, ok := plainMoveReaders[c.sub]
	if !ok {
		return plainMove{}, false
	}
	return read(c.args)
}

// plainMoveReaders are the readers of the subcommands a plain move may be,
// by subcommand (readPlainMove).
var plainMoveReaders = map[string]func(args []string) (plainMove, bool){
	"checkout": func(args []string) (plainMove, bool) {
		return readBranchMove(args, checkoutOptions)
	},
	"switch": func(args []string) (plainMove, bool) {
		return readBranchMove(args, switchOptions)
	},
	"merge":       readMerge,
	"reset":       readKeepReset,
	"pull":        readPullMove,
	"rebase":      readRebase,
	"cherry-pick": readPick(cherryPickOptions, false),
	"revert":      readPick(revertOptions, true),
}

// readBranchMove reads a checkout or switch with table: the first operand
// is what it writes from, `-` read as @{-1}. A path form (--, patch mode, a
// pathspec file) is no move.
func readBranchMove(args []string, table []gitOpt) (plainMove, bool) {
	w, err := readGitWords(args, table)
	switch {
	case err != nil:
		return plainMove{}, true
	case w.dashed || w.on("patch") || w.sets("pathspec-from-file"),
		keepsIgnored(w), len(w.operands) == 0:
		return plainMove{}, false
	}
	sources, read := sourcesOf(w.operands[:1])
	return plainMove{sources: sources, branchFirst: true, read: read}, true
}

// readMerge reads a merge: it writes from each commit it names, `-` read as
// @{-1}, and from the upstream when it names none.
func readMerge(args []string) (plainMove, bool) {
	w, err := readGitWords(args, mergeOptions)
	switch {
	case err != nil:
		return plainMove{}, true
	case w.on("abort") || w.on("quit") || w.on("continue") || keepsIgnored(w):
		return plainMove{}, false
	}
	words := slices.Concat(w.operands, w.paths)
	if len(words) == 0 {
		words = []string{"@{upstream}"}
	}
	sources, read := sourcesOf(words)
	return plainMove{sources: sources, read: read}, true
}

// readPullMove reads a pull, which merges or rebases onto what it fetches. The
// fetch runs first, so belt reads the source as the last fetch left it:
// the branch's upstream (@{upstream}) when the pull names no refspec, the
// local ref a refspec names from `.`, and refs/remotes/<remote>/<branch>
// for a branch from a named remote (pullSource). A commit the fetch brings
// is not seen. A source belt cannot name before the fetch (a URL or a
// path, a glob, a refspec with no source side) is not read.
func readPullMove(args []string) (plainMove, bool) {
	w, err := readGitWords(args, pullOptions)
	if err != nil {
		return plainMove{}, true
	}
	operands := slices.Concat(w.operands, w.paths)
	if len(operands) == 0 || len(operands) == 1 && remoteWord(operands[0]) {
		return plainMove{sources: []moveSource{wholeTree("@{upstream}")}, read: true}, true
	}
	m := plainMove{read: len(operands) > 1}
	for _, spec := range operands[1:] {
		rev, ok := pullSource(operands[0], spec)
		m.sources = append(m.sources, wholeTree(rev))
		m.read = m.read && ok
	}
	return m, true
}

// pullSource returns the ref a pull from remote with the refspec spec
// merges, as the last fetch left it (readPullMove), and whether belt can name
// it: the source side of the refspec, a local ref for `.`, and for a named
// remote its remote-tracking branch, or the ref itself outside refs/heads/.
func pullSource(remote, spec string) (string, bool) {
	src, _, _ := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
	switch {
	case !plainRef(src):
		return "", false
	case remote == ".":
		return src, true
	case !remoteWord(remote):
		return "", false
	case strings.HasPrefix(src, "refs/") && !strings.HasPrefix(src, "refs/heads/"):
		return src, true
	}
	return "refs/remotes/" + remote + "/" + strings.TrimPrefix(src, "refs/heads/"), true
}

// remoteWord reports whether a pull's first operand names a remote, not a
// URL or a path.
func remoteWord(word string) bool {
	return plainRef(word) && !strings.Contains(word, "/") && !strings.HasPrefix(word, ".")
}

// rebaseGoesOn are the rebase options that go on with, leave or show a
// stopped rebase and start none; --skip and --abort end it, which
// sequencerDiscards judges.
var rebaseGoesOn = []string{"continue", "skip", "abort", "quit", "edit-todo", "show-current-patch"}

// readRebase reads a rebase, which switches to the commit it rebases onto
// and replays the branch's commits there: it writes from --onto, or else
// from the upstream it names, @{upstream} when it names none, and first
// from the branch a second operand names, which it switches to. With
// --root the one operand is that branch, and a rebase with neither --onto
// nor a branch writes no other tree.
func readRebase(args []string) (plainMove, bool) {
	w, err := readGitWords(args, rebaseOptions)
	switch {
	case err != nil:
		return plainMove{}, true
	case slices.ContainsFunc(rebaseGoesOn, w.on):
		return plainMove{}, false
	}
	operands := slices.Concat(w.operands, w.paths)
	var words []string
	if o, ok := w.last("onto"); ok && !o.unset {
		words = append(words, o.value)
	}
	switch {
	case w.on("root"):
		words = append(words, operands...)
	case len(operands) == 0 && len(words) == 0:
		words = append(words, "@{upstream}")
	case len(operands) > 0 && len(words) == 0:
		words = append(words, operands...)
	case len(operands) > 1:
		words = append(words, operands[1:]...)
	}
	if len(words) == 0 {
		return plainMove{}, false
	}
	sources, read := sourcesOf(words)
	return plainMove{sources: sources, read: read}, true
}

// readPick returns the reader of a cherry-pick (revert false) or a revert
// with table. Each commit it names writes the paths that commit changes, a
// cherry-pick the commit's side of them and a revert its parent's (-m
// names which, 1 when it names none); a range A..B writes the paths its
// ends differ in, from B for a cherry-pick and from A for a revert.
// --continue, --skip, --abort and --quit start none; --skip and --abort end
// a stopped one, which sequencerDiscards judges. A form belt cannot read
// (A...B, ^A) is not read, and a call that names no commit writes nothing.
func readPick(table []gitOpt, revert bool) func(args []string) (plainMove, bool) {
	return func(args []string) (plainMove, bool) {
		w, err := readGitWords(args, table)
		switch {
		case err != nil:
			return plainMove{}, true
		case slices.ContainsFunc([]string{"continue", "skip", "abort", "quit"}, w.on):
			return plainMove{}, false
		}
		parent := "1"
		if o, ok := w.last("mainline"); ok && !o.unset {
			parent = o.value
		}
		words := slices.Concat(w.operands, w.paths)
		m := plainMove{read: true}
		for _, word := range words {
			src, ok := pickSource(previousWord(word), parent, revert)
			m.sources = append(m.sources, src)
			m.read = m.read && ok
		}
		return m, len(words) > 0
	}
}

// pickSource returns what a cherry-pick (revert false) or a revert of word
// writes, with parent the -m parent number, and whether belt reads it
// (readPick).
func pickSource(word, parent string, revert bool) (moveSource, bool) {
	from, to, isRange := strings.Cut(word, "..")
	switch {
	case strings.Contains(word, "...") || strings.HasPrefix(word, "^"):
		return moveSource{}, false
	case !isRange:
		from, to = word+"^"+parent, word
	}
	from, to = cmp.Or(from, "HEAD"), cmp.Or(to, "HEAD")
	read := plainRef(from) && plainRef(to)
	if revert {
		return moveSource{rev: from, base: to, name: "the revert of " + word}, read
	}
	return moveSource{rev: to, base: from, name: word}, read
}

// resetModes are the options that pick a reset's mode; git keeps the last.
var resetModes = wordSet("soft mixed hard merge keep")

// readKeepReset reads a reset whose last mode is --keep and that names a
// commit to write from.
func readKeepReset(args []string) (plainMove, bool) {
	w, err := readGitWords(args, resetOptions)
	if err != nil {
		return plainMove{}, false // a discard already (resetDiscards)
	}
	mode := ""
	for _, o := range w.opts {
		if resetModes[o.name] {
			mode = o.name
		}
	}
	if mode != "keep" || len(w.operands) == 0 {
		return plainMove{}, false
	}
	sources, read := sourcesOf(w.operands[:1])
	return plainMove{sources: sources, read: read}, true
}

// keepsIgnored reports whether the last --overwrite-ignore read is its --no-
// form, with which git stops at an ignored file in the way.
func keepsIgnored(w gitWords) bool {
	o, ok := w.last("overwrite-ignore")
	return ok && o.unset
}

// checkMove decides a plain move (readPlainMove): it passes unless it may
// overwrite an ignored file (moved), and in an exempt repo; soft mode
// warns. unsure, when it says a step or the call's own settings may change
// the files (filesShifted), makes moved take every path the ignore rules
// ignore, not only the files in the way now. statuses bounds its git calls.
func (g *GitDiscard) checkMove(statuses context.Context, c gitInvocation, unsure error) *Denial {
	why := errors.New("belt cannot tell which repository it runs in")
	if c.dir != "" {
		if g.exempt(c) {
			return nil
		}
		if why = g.moved(statuses, c, filesShifted(unsure)); why == nil {
			return nil
		}
		if statuses.Err() != nil {
			why = errMoveSlow
		}
	}
	if g.warnSoft(c, "may overwrite an ignored file") {
		return nil
	}
	return Reasonf(GitDiscardID, "%s", moveReason(why))
}

// moveOverwrites returns the first ignored file a plain move c overwrites,
// nil for none. Each word it writes from is resolved as the subcommand
// resolves it (checkoutSources for a checkout or switch, rev-parse's order
// for the rest), and the paths at stake are those that tree has and the
// index lacks (ignoredUnder). wide says a step before it, or its own
// settings, may change the files, so a path the ignore rules ignore counts
// whether a file stands there now or not. A source belt cannot read passes
// only when no ignored file stands in the tree at all.
func moveOverwrites(ctx context.Context, c gitInvocation, wide bool) error {
	m, _ := readPlainMove(c)
	if !m.read {
		return anyIgnoredFile(ctx, c.dir, "belt cannot tell what it writes from")
	}
	top, err := runProofGit(ctx, c.dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return anyIgnoredFile(ctx, c.dir, "belt could not find the top of the work tree")
	}
	root := strings.TrimSpace(string(top))
	for _, src := range m.sources {
		srcs := []moveSource{src}
		if m.branchFirst {
			revs, err := checkoutSources(ctx, c.dir, src.rev, true)
			if err != nil {
				return anyIgnoredFile(ctx, c.dir, "belt could not read "+src.name)
			}
			srcs = srcs[:0]
			for _, rev := range revs {
				srcs = append(srcs, moveSource{rev: rev, name: src.name})
			}
		}
		for _, s := range srcs {
			if err := ignoredUnder(ctx, c.dir, root, s, wide); err != nil {
				return err
			}
		}
	}
	return nil
}

// ignoredUnder returns the loss of writing the tree src into the work tree
// at top, run from dir: an ignored file at a path src has and the index
// lacks, or at a parent such a path needs as a directory (inTheWay). With
// wide, any such path the ignore rules ignore counts, file or not.
func ignoredUnder(ctx context.Context, dir, top string, src moveSource, wide bool) error {
	out, err := runProofGit(ctx, dir,
		"diff-index", "--cached", "--name-status", "-z", "--no-renames", src.rev, "--")
	if err != nil {
		return anyIgnoredFile(ctx, dir, "belt could not read "+src.name)
	}
	added, tracked := treeOnly(out)
	if added, err = changedOnly(ctx, dir, src, added); err != nil {
		return anyIgnoredFile(ctx, dir, "belt could not read what "+src.name+" changes")
	}
	var there []string
	for _, p := range inTheWay(top, added) {
		if !tracked[p] {
			there = append(there, p)
		}
	}
	paths := there
	if wide {
		paths = appendNew(slices.Clone(there), added)
	}
	hit, err := ignoredAmong(ctx, top, paths)
	switch {
	case err != nil:
		return ignoredLoss{"belt could not read which files the ignore rules ignore"}
	case hit == "":
		return nil
	case slices.Contains(there, hit):
		return ignoredLoss{fmt.Sprintf("git writes %s over the ignored file `%s`", src.name, hit)}
	}
	return ignoredLoss{fmt.Sprintf(
		"git writes %s at `%s`, which the ignore rules ignore, and a step before it "+
			"or a setting of its own may put an ignored file there", src.name, hit)}
}

// changedOnly keeps the paths of a source that writes only where its base
// and rev differ (a cherry-pick or revert) to those paths; a source with no
// base writes all of paths.
func changedOnly(
	ctx context.Context,
	dir string,
	src moveSource,
	paths []string,
) ([]string, error) {
	if src.base == "" || len(paths) == 0 {
		return paths, nil
	}
	out, err := runProofGit(ctx, dir,
		"diff-tree", "-r", "--name-only", "-z", "--no-renames", src.base, src.rev, "--")
	if err != nil {
		return nil, err
	}
	changed := nulFields(out)
	return slices.DeleteFunc(paths, func(p string) bool {
		return !slices.Contains(changed, p)
	}), nil
}

// ignoredAmong returns the first of paths, relative to top, that the ignore
// rules ignore (git check-ignore), "" for none. check-ignore refuses
// --literal-pathspecs and matches each path as the string it is, so it runs
// without it; a path git reads as pathspec magic fails the read.
func ignoredAmong(ctx context.Context, top string, paths []string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	e := gitExec{dir: top, env: proofGitEnv, stdin: []byte(strings.Join(paths, "\x00") + "\x00")}
	out, _, err := execGit(ctx, e, "check-ignore", "-z", "--stdin")
	switch {
	case exitedWith(err, 1):
		return "", nil
	case err != nil:
		return "", err
	}
	if hits := nulFields(out); len(hits) > 0 {
		return hits[0], nil
	}
	return "", errors.New("git check-ignore listed no path")
}

// anyIgnoredFile is the loss of a plain move whose source belt cannot read,
// for why: nil when git status lists no ignored file in the tree at dir.
func anyIgnoredFile(ctx context.Context, dir, why string) error {
	out, ok := gitStatusPorcelain(ctx, dir, "--ignored")
	if ok && !strings.HasPrefix(out, "!! ") && !strings.Contains(out, "\n!! ") {
		return nil
	}
	return ignoredLoss{why + ", and ignored files it may overwrite stand in the tree"}
}

// checkoutSources returns the trees a checkout or switch to word writes the
// work tree from, resolved as git resolves the word. A word that is a whole
// branch name (check-ref-format --branch, which reads @{-N} as the branch
// it names) is a local branch of that name first, so a tag of the same name
// loses; then the word as rev-parse reads it; then, when guess, each
// remote-tracking branch of that name, one of which git creates the branch
// from. A word with a suffix (`x~0`, `x^0`, `x^{commit}`, `x@{1}`) is no
// branch name, so it resolves in rev-parse's order alone, a tag of that
// name before the branch, as git checkout and switch resolve it. None when
// the word names nothing git can write from, as git then fails. err is set
// when git did not answer.
func checkoutSources(ctx context.Context, dir, word string, guess bool) ([]string, error) {
	out, status, err := runProofGitCode(ctx, dir, nil, "check-ref-format", "--branch", word)
	if err != nil {
		return nil, err
	}
	name, whole := strings.TrimSpace(string(out)), status == 0
	if whole {
		branch := "refs/heads/" + name
		if ok, err := revExists(ctx, dir, branch); err != nil || ok {
			return []string{branch}, err
		}
	}
	if ok, err := revExists(ctx, dir, word+"^{tree}"); err != nil || ok {
		return []string{word}, err
	}
	if !guess || !whole {
		return nil, nil
	}
	return gitRemoteTracking(ctx, dir, name)
}

// revExists reports whether rev names an object in the repository at dir
// (rev-parse --verify); err is set when git did not run to its end.
func revExists(ctx context.Context, dir, rev string) (bool, error) {
	_, status, err := runProofGitCode(ctx, dir, nil,
		"rev-parse", "--verify", "--quiet", "--end-of-options", rev)
	return err == nil && status == 0, err
}

// gitRemoteTracking returns the remote-tracking branches named name in the
// repository at dir, refs/remotes/<remote>/<name> for any remote: the
// branches git's --guess may create a local one from.
func gitRemoteTracking(ctx context.Context, dir, name string) ([]string, error) {
	out, err := runProofGit(ctx, dir, "for-each-ref", "--format=%(refname)", "refs/remotes/")
	if err != nil {
		return nil, err
	}
	var hits []string
	for ref := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if rest, ok := strings.CutPrefix(ref, "refs/remotes/"); ok &&
			strings.HasSuffix(rest, "/"+name) {
			hits = append(hits, ref)
		}
	}
	return hits, nil
}

// guessesBranch reports whether git reads a checkout's one operand first,
// which names no tree-ish, as a branch to create from a remote-tracking one
// (git's --guess): no -b, -B, --orphan or --no-guess, no patch mode, no
// file of that name in dir, and a remote-tracking branch of that name
// (remotes). A failed lookup keeps the path reading.
func (g *GitDiscard) guessesBranch(ctx context.Context, dir, first string, w gitWords) bool {
	o, set := w.last("guess")
	switch {
	case set && o.unset, w.sets("b"), w.sets("B"), w.sets("orphan"), w.on("patch"):
		return false
	}
	if _, err := os.Lstat(filepath.Join(dir, first)); err == nil {
		return false
	}
	hits, err := g.remotes(ctx, dir, first)
	return err == nil && len(hits) > 0
}
