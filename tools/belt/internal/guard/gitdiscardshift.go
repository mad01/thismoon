package guard

import (
	"errors"
	"slices"
	"strings"
)

// shiftedFiles marks an unsure reason whose step may change the files the
// clean-tree passes read (shiftsFiles). Such a step voids those passes as
// well (judgeTree, judgeEnd): the tree belt reads is not the one the
// discard drops.
type shiftedFiles struct{ error }

// filesShifted reports whether unsure names a step that may change the
// files the clean-tree passes read.
func filesShifted(unsure error) bool {
	var s shiftedFiles
	return errors.As(unsure, &s)
}

// fileShifter says why the clean-tree passes cannot vouch for the discard
// at steps[i], or nil: a step before it, or beside it when the command can
// run two steps at once, may change the files they read (shiftsFiles), as
// `git stash pop && git rebase --abort` brings back a stash entry, drops
// the entry and then throws the work away, and `git checkout HEAD~3 --
// .gitignore && git rebase --abort` makes an untracked file git would keep
// an ignored one the end overwrites.
func fileShifter(steps []walkStep, i int, beside bool) error {
	for j, o := range steps {
		if j != i && (j < i || beside) && shiftsFiles(o) {
			return shiftedFiles{sameCommandStep(o)}
		}
	}
	return nil
}

// errOwnSettings is the reason the discard's own settings void the
// clean-tree passes (ownShifter).
var errOwnSettings = shiftedFiles{notListed(
	"a -c option, a variable git reads, or sudo or env in front of git " +
		"may change which files it sees as untracked or ignored",
)}

// ownShifter says why the clean-tree passes cannot vouch for the discard c
// at step s itself, or nil: belt's status runs without the settings the
// call runs with, so it may sort untracked and ignored files the other
// way. That is a -c or --config-env key outside viewKeepingSections, a git
// config variable exported before it (walkStep.configEnv), a word in front
// of git that runs it with another config (overridesConfig: sudo, `env
// -i`), and an assignment there of a variable git reads (gitReadsVariable).
// `git -c core.excludesFile=/dev/null clean -fd` and `HOME=/x git clean
// -fd` delete a file only the global excludes file ignores. A wrapper that
// only hands git words, such as xargs, keeps the passes. The proof refuses
// all of these as well (proofBlocker, prove).
func ownShifter(s walkStep, c gitInvocation) error {
	pre, _ := beforeGit(s.tokens)
	switch {
	case s.configEnv || overridesConfig(pre),
		slices.ContainsFunc(pre, assignsGitVariable),
		c.configured && len(c.config) == 0,
		slices.ContainsFunc(c.config, func(w string) bool { return !keepsView(wordSetting(w)) }):
		return errOwnSettings
	}
	return nil
}

// assignsGitVariable reports whether a word in front of git assigns a
// variable git reads (gitReadsVariable), quoted or not, as env takes it.
func assignsGitVariable(tok string) bool {
	w := unquoteWord(tok)
	return strings.Contains(w, "=") && gitReadsVariable(assignedName(w))
}

// viewKeepingSections are the setting sections that change no file git
// lists as changed, untracked or ignored and no file it writes: aliases
// (git runs no alias in place of a builtin, and a call whose subcommand
// belt cannot see reads ignored files too), colors, advice, pagers and who
// commits.
var viewKeepingSections = wordSet("alias color advice pager user")

// keepsView reports whether a setting a call runs with keeps the files git
// sees: a key in viewKeepingSections or core.pager, and no key the shell
// may still rewrite.
func keepsView(s callSetting) bool {
	section, _, _ := strings.Cut(s.key, ".")
	return !s.anyKey && (viewKeepingSections[section] || s.key == "core.pager")
}

// filesKept are the git subcommands that change no work tree file, no
// index entry and no ignore rule: they write refs, objects and the
// remotes' config alone.
var filesKept = wordSet("fetch branch tag remote")

// shiftsFiles reports whether a step may change what the clean-tree passes
// read: work no commit, ref or stash entry holds once it ran, the work
// tree, the index, HEAD, or the ignore rules that sort untracked files
// from ignored ones. That is any step that may change the tree
// (mayChangeTree) but a plainly run filesKept call, a git config call that
// keeps those (configKeepsFiles) and a bare assignment of a variable git
// does not read (gitReadsVariable). A stash pop or branch drops the entry
// it brings back, a checkout or restore of a .gitignore or a config
// core.excludesFile turns an untracked file into an ignored one or back,
// a read-tree or reset puts paths in the index a later rm or reset
// deletes, and any other command may move a file in. A fetch that runs a
// program of its own (--upload-pack), may move the checked-out branch
// (--update-head-ok) or holds a word belt cannot read counts too.
func shiftsFiles(s walkStep) bool {
	if !mayChangeTree(s) {
		return false
	}
	if s.unread || s.defines || s.configEnv || writesThrough(s) {
		return true
	}
	c, ok := segmentGitCommand(s.tokens, s.dir)
	if !ok {
		return !onlyAssignments(s.tokens) ||
			slices.ContainsFunc(
				s.tokens,
				func(t string) bool { return gitReadsVariable(assignedName(t)) },
			)
	}
	pre, _ := beforeGit(s.tokens)
	switch {
	case len(pre) > 0 || c.configured:
		return true
	case c.sub == "config":
		return !configKeepsFiles(c.args)
	case !filesKept[c.sub]:
		return true
	case c.sub != "fetch":
		return false
	}
	w, err := readGitWords(c.args, fetchOptions)
	return err != nil || w.sets("upload-pack") || w.on("update-head-ok")
}

// onlyAssignments reports whether every token is an assignment the shell
// makes, so the step runs no command.
func onlyAssignments(tokens []string) bool {
	return len(tokens) > 0 && !slices.ContainsFunc(tokens, func(t string) bool {
		return !assignmentWord.MatchString(t)
	})
}

// assignedName returns the name an assignmentWord assigns, without its
// subscript.
func assignedName(tok string) string {
	end := strings.IndexAny(tok, "[+=")
	if end < 0 {
		return tok
	}
	return tok[:end]
}

// gitReadsVariable reports whether git, or what starts it, may read the
// variable name once an assignment changes it: one that names git's config
// (gitConfigEnv: HOME names the global excludes file), any GIT_ variable
// (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE and the rest), PATH, which picks
// the git that runs, and the loader's LD_ and DYLD_ ones.
func gitReadsVariable(name string) bool {
	return gitConfigEnv(name) || name == "PATH" ||
		strings.HasPrefix(name, "GIT_") ||
		strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_")
}

// configKeepsFiles reports whether a git config call with these words
// changes no setting that may change which files are untracked or ignored,
// the index or the work tree: a read as written (gitConfigReads, or a lone
// key), or a set, unset or section removal of user settings alone
// (user.name and the like), with no --file, which may write any file, a
// .gitignore included. An edit, a section rename and a word the shell may
// still rewrite may set anything.
func configKeepsFiles(args []string) bool {
	op, names, unread := readConfigClear(args)
	if op == "" && gitConfigReads(args, names) {
		return true
	}
	if unread || slices.ContainsFunc(args, namesConfigFile) {
		return false
	}
	switch op {
	case "":
		if !gitConfigWrites(args) {
			return true
		}
		s, ok := readConfigSet(args)
		return ok && userSetting(args[s.key])
	case "unset":
		return len(names) > 0 && userSetting(names[0])
	case "section":
		renames := slices.ContainsFunc(args, func(a string) bool {
			w := unquoteWord(a)
			return w == "--rename-section" || w == "rename-section"
		})
		return !renames && len(names) > 0 && userSetting(names[0])
	}
	return false
}

// namesConfigFile reports whether a git config word picks the file it
// writes: --file in any prefix git takes for it, with or without its
// value, or a cluster of short options that holds -f.
func namesConfigFile(word string) bool {
	w := unquoteWord(word)
	if long, ok := strings.CutPrefix(w, "--"); ok {
		name, _, _ := strings.Cut(long, "=")
		return name != "" && strings.HasPrefix("file", name)
	}
	return strings.HasPrefix(w, "-") && strings.Contains(w[1:], "f")
}

// userSetting reports whether a config word names a key or the section of
// git's user settings, which say who commits and change no file.
func userSetting(word string) bool {
	if mayExpand(word) {
		return false
	}
	key := strings.ToLower(unquoteWord(word))
	return key == "user" || strings.HasPrefix(key, "user.")
}
