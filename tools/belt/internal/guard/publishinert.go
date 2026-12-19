package guard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A git or gh command earlier in a publishing line counts as one that may
// write any file (publishLine.writersFor), unless it is one of the calls
// below, which write no work tree file of their own when run plainly. Each
// one vouches for itself only once the walk is done and a call's files are
// read (lineStep.vouch), since a git push asks git where it goes. The hooks
// a repo installs are trusted like the programs its config names
// (docs/adr/0015): they are the repo's own, set up before the line.

// gitInertSubs are the git subcommands that write no work tree file, each
// with a check of its own words (nil for none): add, status and diff write
// the index at most; log, show and rev-parse write nothing; commit writes
// into the git folder; push updates remote-tracking refs. fetch is not
// here: it may fetch submodules, each with hooks of its own.
var gitInertSubs = map[string]func(c gitInvocation) bool{
	"add":       addNeedsNoEditor,
	"status":    nil,
	"diff":      nil,
	"log":       nil,
	"show":      nil,
	"rev-parse": nil,
	"commit":    commitNeedsNoEditor,
	"push":      pushRunsNothing,
}

// addNeedsNoEditor reports whether a git add starts no editor or prompt
// (-e, -p, -i), whose program a variable of the session may name and whose
// answers may change any file. Its words are read as git's option parser
// reads them (readOptWord over addOptions), bundles and abbreviated long
// names included; a word git would refuse counts as one that may start
// one, since an older git may read it as one of them.
func addNeedsNoEditor(c gitInvocation) bool {
	for i := 0; i < len(c.args); i++ {
		word := c.args[i]
		switch {
		case word == "--" || word == "--end-of-options":
			return true
		case word == "-" || !strings.HasPrefix(word, "-"):
			continue
		}
		read, next, err := readOptWord(word, addOptions)
		if err != nil {
			return false
		}
		if next {
			i++
		}
		for _, o := range read {
			if !o.unset && (o.name == "edit" || o.name == "patch" || o.name == "interactive") {
				return false
			}
		}
	}
	return true
}

// addOptions are the options of `git add -h` (git 2.56).
var addOptions = []gitOpt{
	{long: "dry-run", short: 'n', negates: true},
	{long: "verbose", short: 'v', negates: true},
	{long: "interactive", short: 'i', negates: true},
	{long: "patch", short: 'p', negates: true},
	{long: "auto-advance", negates: true},
	{long: "unified", short: 'U', arg: argNeeded},
	{long: "inter-hunk-context", arg: argNeeded},
	{long: "edit", short: 'e', negates: true},
	{long: "force", short: 'f', negates: true},
	{long: "update", short: 'u', negates: true},
	{long: "renormalize", negates: true},
	{long: "resolved", negates: true},
	{long: "intent-to-add", short: 'N', negates: true},
	{long: "all", short: 'A', negates: true},
	{long: "ignore-removal", negates: true},
	{long: "refresh", negates: true},
	{long: "ignore-errors", negates: true},
	{long: "ignore-missing", negates: true},
	{long: "sparse", negates: true},
	{long: "chmod", arg: argNeeded, negates: true},
	{long: "pathspec-from-file", arg: argNeeded, negates: true},
	{long: "pathspec-file-nul", negates: true},
}

// commitNeedsNoEditor reports whether a git commit takes its message from
// its words (-m, -F, -C) and starts no editor or prompt (-e, -c,
// --interactive, -p), whose program a variable of the session may name.
func commitNeedsNoEditor(c gitInvocation) bool {
	given := false
	for _, o := range readCommitOptions(c.args) {
		switch o.name {
		case "message", "file", "reuse-message":
			given = true
		case "edit", "reedit-message", "interactive", "patch":
			return false
		}
	}
	return given
}

// pushRunsNothing reports whether a git push names no program for the far
// side to run (--receive-pack, --exec) and pushes no submodule, each with
// hooks of its own, by any prefix git takes for those options.
func pushRunsNothing(c gitInvocation) bool {
	for _, a := range c.args {
		if a == "--" {
			break
		}
		name, _, _ := strings.Cut(a, "=")
		if len(name) < 4 || !strings.HasPrefix(name, "--") {
			continue
		}
		for _, o := range []string{"--receive-pack", "--exec", "--recurse-submodules"} {
			if strings.HasPrefix(o, name) {
				return false
			}
		}
	}
	return true
}

// gitGlobalsPlain reports whether the words in front of a git subcommand
// are only -C with its folder and --no-pager (or -P), which change nothing
// git runs.
func gitGlobalsPlain(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "-C":
			i++
		case "--no-pager", "-P":
		default:
			return !strings.HasPrefix(a, "-")
		}
	}
	return true
}

// toolVouch returns how a step that runs git or gh at index at of its
// words vouches that it writes no work tree file once the line is walked,
// nil when it cannot: a step from the token walk, with a function, an
// opaque text or a script in it, or a word in front of the command (an
// assignment, sudo, env) that may change what it runs.
func toolVouch(s walkStep, at int, words []sourceWord) func(*publishLine) bool {
	if s.prose || s.unread || s.words == nil || s.defines || s.opaque.what != "" ||
		len(s.scripts) > 0 || at >= len(s.tokens) || s.configEnv {
		return nil
	}
	for _, t := range s.tokens[:at] {
		if !shellReserved[t] {
			return nil
		}
	}
	switch s.tokens[at] {
	case "git":
		return gitVouch(s, s.tokens[at+1:])
	case "gh":
		return ghVouch(words[at+1:])
	}
	return nil
}

// gitVouch is toolVouch for a git call with the words args: a gitInertSubs
// subcommand with plain global options, no --output a diff or log writes
// to, words its check passes, in a line that sets no git setting and no
// variable git reads (publishLine.toolEnv, gitTouched). A push needs a
// network remote too, since one on disk runs hooks of its own and may
// update a work tree (networkPush).
func gitVouch(s walkStep, args []string) func(*publishLine) bool {
	c, ok := parseGitCmd(args, s.dir)
	words, inert := gitInertSubs[c.sub]
	switch {
	case !ok || !inert || c.configured || c.dir == "" || !gitGlobalsPlain(args),
		slices.ContainsFunc(c.args, outputOption),
		words != nil && !words(c):
		return nil
	}
	return func(l *publishLine) bool {
		if l.toolEnv || l.gitTouched {
			return false
		}
		return c.sub != "push" || l.networkPush(c)
	}
}

// networkPush reports whether a push goes to a remote over the network,
// whose hooks run on another machine: its remote word, or the remote a
// bare push uses (pushDefault), names a push URL networkURL reads as one
// (filediscardtrust.go).
// A local path or a file:// URL is a repo on this machine whose
// receive-side hooks run here, and may update a work tree.
func (l *publishLine) networkPush(c gitInvocation) bool {
	if l.git == nil {
		return false
	}
	remote := parsePushArgs(c).remote
	if remote == "" {
		remote = "origin"
		upstream := l.git(c.dir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{push}")
		if r, _, ok := strings.Cut(upstream, "/"); ok && r != "" {
			remote = r
		}
	}
	url := l.git(c.dir, "remote", "get-url", "--push", remote)
	if url == "" {
		url = remote
	}
	return networkURL(url)
}

// ghInertGroups are the gh command groups whose subcommands write no local
// file, each with the subcommands that do (they check out, clone, download
// or delete a local branch), or, for repo and config, the only ones that do
// not (keep). Any other group (auth, alias, extension, codespace,
// attestation, browse, an alias or an extension's name) may write any file.
var ghInertGroups = map[string]struct{ except, keep []string }{
	"pr":      {except: []string{"checkout", "merge"}},
	"issue":   {except: []string{"develop"}},
	"release": {except: []string{"download"}},
	"run":     {except: []string{"download"}},
	"gist":    {except: []string{"clone", "edit"}},
	"repo": {
		keep: []string{"view", "list", "edit", "delete", "archive", "unarchive", "create"},
	},
	"config":     {keep: []string{"get", "list"}},
	"api":        {},
	"label":      {},
	"search":     {},
	"secret":     {},
	"variable":   {},
	"cache":      {},
	"workflow":   {},
	"ruleset":    {},
	"org":        {},
	"status":     {},
	"project":    {},
	"discussion": {},
	"agent-task": {},
	"gpg-key":    {},
	"ssh-key":    {},
}

// ghWritingFlags are the gh flags that write a local file or start another
// program in any command: an output file or folder, a clone, the
// delete-branch of pr close, the source and push of repo create, an
// editor, a browser.
var ghWritingFlags = wordSet(
	"-O --output -D --dir --clone --delete-branch --source --push -e --editor -w --web",
)

// ghCommandWritingFlags are the short gh flags that write in one command
// only, and mean other things elsewhere: pr close -d (--delete-branch),
// repo create -c (--clone) and -s (--source).
var ghCommandWritingFlags = map[string]map[string]bool{
	"pr close":    wordSet("-d"),
	"repo create": wordSet("-c -s"),
}

// ghVouch is toolVouch for a gh call with the words args (as the call gets
// them): a subcommand ghInertGroups lists as inert, given no flag of
// ghWritingFlags or ghCommandWritingFlags in any form gh's flag library
// reads (ghArgs.flags), in a line that sets no variable gh or git reads.
func ghVouch(args []sourceWord) func(*publishLine) bool {
	c, ok := parseGh(wordTexts(args))
	g, known := ghInertGroups[c.group]
	switch {
	case !ok || !known || slices.ContainsFunc(args, func(w sourceWord) bool { return !w.known }),
		slices.Contains(g.except, c.sub),
		g.keep != nil && !slices.Contains(g.keep, c.sub):
		return nil
	}
	own := ghCommandWritingFlags[c.group+" "+c.sub]
	for _, f := range c.readArgs().flags() {
		if ghWritingFlags[f] || own[f] {
			return nil
		}
	}
	return func(l *publishLine) bool { return !l.toolEnv }
}

// toolEnvNames are the variables git and gh read to pick a program to run
// or a file to read their settings from, beyond the GIT_ and GH_ ones; zsh
// ties path to PATH.
var toolEnvNames = wordSet(
	"EDITOR VISUAL PAGER BROWSER PATH path HOME XDG_CONFIG_HOME XDG_CONFIG_DIRS " +
		"ZDOTDIR BASH_ENV ENV SSH_ASKPASS",
)

// toolEnvName reports whether name is a variable git or gh reads
// (toolEnvNames, or one led by GIT_ or GH_).
func toolEnvName(name string) bool {
	return toolEnvNames[name] || strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "GH_")
}

// varSetters are the commands that set a variable their words name.
var varSetters = wordSet(
	"export unset declare typeset local readonly read getopts mapfile readarray " +
		"printf for select let integer float vared",
)

// stepSetsToolEnv reports whether a step may give a toolEnvName variable a
// value for the commands after it: an assignment with no command, or a
// word naming one in a command that sets the variables its words name
// (export GIT_EDITOR=x, read EDITOR, for PATH in). An assignment in front
// of a command reaches that command alone, which toolVouch refuses.
func stepSetsToolEnv(s walkStep, at int) bool {
	setter := at >= len(s.tokens) || slices.ContainsFunc(s.tokens, func(t string) bool {
		return varSetters[filepath.Base(t)]
	})
	if !setter {
		return false
	}
	return slices.ContainsFunc(s.tokens, func(t string) bool {
		return toolEnvName(leadingName(strings.TrimLeft(t, "-")))
	})
}

// leadingName returns the shell name a word starts with, "" for none.
func leadingName(word string) string {
	i := 0
	for i < len(word) && isNameByte(word[i]) {
		i++
	}
	return word[:i]
}

// defaultAssign matches a ${NAME:=value} or ${NAME=value} expansion, which
// assigns NAME in the shell from inside any word.
var defaultAssign = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*):?=`)

// assignsToolEnv reports whether a command holds a defaultAssign of a
// toolEnvName variable.
func assignsToolEnv(command string) bool {
	for _, m := range defaultAssign.FindAllStringSubmatch(command, -1) {
		if toolEnvName(m[1]) {
			return true
		}
	}
	return false
}

// underGitFolder reports whether a clean path has a .git folder on the
// way, where a git command writes (the index, COMMIT_EDITMSG, a ref), by
// any name that folds to it (foldPath): .GIT is the same folder on macOS.
func underGitFolder(p string) bool {
	return slices.Contains(
		strings.Split(foldPath(filepath.Dir(p)), string(filepath.Separator)),
		".git",
	)
}
