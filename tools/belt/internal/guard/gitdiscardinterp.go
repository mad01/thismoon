package guard

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// scriptGitHint is added to a git-discard denial for a script in another
// language that names git next to a subcommand this guard judges
// (readScriptGit), with the way past it.
const scriptGitHint = "belt does not follow a script in another language, so one that names " +
	"git next to a subcommand that can discard or move work is judged as that git call: it " +
	"passes only on a clean tree, in a directory belt can name. Run each git command as a " +
	"shell command of its own, where belt reads it."

// scriptGit is what the words of a script in another language say about
// the git calls it may run (readScriptGit).
type scriptGit struct {
	// sub is the first workSubcommands word the script names as the
	// subcommand of a git call.
	sub string
	// moved says it names a way to run git in another directory or with
	// other settings: scriptMovesGit, or a -C or -c among a call's global
	// options.
	moved bool
	// drops says it may delete stash entries: reflog or update-ref, or a
	// stash drop or clear (scriptDrops).
	drops bool
	// ignored says it names a subcommand that may delete or overwrite an
	// ignored file (touchesIgnored).
	ignored bool
}

// scriptWindow is how many words before a git word readScriptGit reads for
// a subcommand when the call takes its words from a list built before it
// (spreadsWords). It is the window mentionsPush reads after git for a push.
const scriptWindow = pushWindow

// readScriptGit reads the scripts a step runs in a language that is no
// shell (scriptTexts) by their words, since belt cannot follow the
// language: ok when a word that names git (scriptGitWord, also as a part of
// an attribute chain such as sh.git.reset) has a workSubcommands word as
// its subcommand, read past git's global options (readCall). Such a script
// may run that git command, so it is judged as a git call whose subcommand
// belt cannot see. One that names git with only other subcommands (log,
// status, rev-parse, a stash list or show, a worktree list) passes on any
// tree, and so does one that names no git and a script file belt does not
// read. Text no shell runs runs no script.
func readScriptGit(s walkStep) (scriptGit, bool) {
	if s.prose {
		return scriptGit{}, false
	}
	text := scriptTexts(s)
	tokens := scriptTokens(text)
	var call scriptGit
	for k, t := range tokens {
		parts := scriptParts(t.text)
		for p, part := range parts {
			if !scriptGitWord(strings.TrimPrefix(part, "~")) {
				continue
			}
			rest := parts[p+1:]
			spread := len(rest) == 0 && spreadsWords(text, tokens, k)
			if spread {
				call.readBefore(text[:t.at])
			}
			call.readCall(callWords(text, tokens, k, rest, spread))
		}
	}
	call.moved = call.moved || scriptMovesGit.MatchString(text)
	return call, call.sub != ""
}

// readCall reads one git call from next, its words after git, as git reads
// them: its global options, a -C or -c among them noted as moved and the
// value of one that takes it skipped, then the subcommand, the first word
// that is no option, and the first word after it that is no option, which
// says what a stash or a worktree call does.
func (c *scriptGit) readCall(next func() (string, bool)) {
	sub := ""
	for sub == "" {
		w, ok := next()
		switch {
		case !ok:
			return
		case !strings.HasPrefix(w, "-"):
			sub = scriptParts(w)[0]
		case w == "-C" || w == "-c":
			c.moved = true
			next()
		case gitValueFlags[w] || w == "--git-dir" || w == "--work-tree":
			next()
		}
	}
	action := ""
	for w, ok := next(); ok; w, ok = next() {
		if !strings.HasPrefix(w, "-") {
			action = scriptParts(w)[0]
			break
		}
	}
	c.note(sub, action)
}

// readBefore reads the last scriptWindow words of text, which comes before
// a git call that takes its words from a list built there (spreadsWords),
// for the subcommands it may run.
func (c *scriptGit) readBefore(text string) {
	words := scriptWords(text)
	words = words[max(0, len(words)-scriptWindow):]
	for i, w := range words {
		action := ""
		if k := slices.IndexFunc(words[i+1:], func(w string) bool {
			return !strings.HasPrefix(w, "-")
		}); k >= 0 {
			action = words[i+1+k]
		}
		c.note(w, action)
	}
}

// note notes a git call with the subcommand sub, whose first operand is
// action, when sub is a workSubcommands word and the call does more than
// list (listsOnly).
func (c *scriptGit) note(sub, action string) {
	if !workSubcommands[sub] || listsOnly(sub, action) {
		return
	}
	c.sub = cmp.Or(c.sub, sub)
	c.ignored = c.ignored || touchesIgnored(sub)
	c.drops = c.drops || scriptDrops(sub, action)
}

// listsOnly reports whether a call of sub whose first operand is action
// only prints: a stash list or show, a worktree list.
func listsOnly(sub, action string) bool {
	return sub == "stash" && (action == "list" || action == "show") ||
		sub == "worktree" && action == "list"
}

// scriptDrops reports whether a call of sub whose first operand is action
// may delete stash entries: reflog or update-ref, whose deletes may reach
// refs/stash (stashDrops), or a stash drop or clear (stashCommandDrops).
func scriptDrops(sub, action string) bool {
	switch sub {
	case "reflog", "update-ref":
		return true
	case "stash":
		return action == "drop" || action == "clear"
	}
	return false
}

// scriptToken is a run of a script's text that holds no space, quote,
// bracket, comma or other mark that ends an argument in code (scriptToken
// pattern), with the offsets in the text where it starts and ends: a word
// of a shell string, a string of a list, a value such as
// user.email=ci@example.com, or an attribute chain such as sh.git.reset.
type scriptToken struct {
	text    string
	at, end int
}

// scriptTokenPattern matches a scriptToken. A colon stands in one only
// between other token characters (`HEAD:main`, `https://x`), so the key of
// an object (`args:`) ends at it.
var scriptTokenPattern = regexp.MustCompile(
	`[\p{L}\p{N}_\-/.=@~^%]+(?::[\p{L}\p{N}_\-/.=@~^%]+)*`,
)

// scriptTokens splits a script into scriptTokens.
func scriptTokens(text string) []scriptToken {
	spans := scriptTokenPattern.FindAllStringIndex(text, -1)
	out := make([]scriptToken, len(spans))
	for i, s := range spans {
		out[i] = scriptToken{text: text[s[0]:s[1]], at: s[0], end: s[1]}
	}
	return out
}

// scriptParts splits a token that is no option at its dots and equals
// signs, the parts of an attribute chain (sh.git.reset) or an assignment
// (cmd=git); an option (`--git-dir=x`) stays whole. A token with no part
// left is its own one part.
func scriptParts(token string) []string {
	if strings.HasPrefix(token, "-") {
		return []string{token}
	}
	parts := strings.FieldsFunc(token, func(r rune) bool { return r == '.' || r == '=' })
	if len(parts) == 0 {
		return []string{token}
	}
	return parts
}

// callWords returns, one at a time, the words of the git call whose git
// word stands in tokens[k]: rest, the parts of that token after git
// (`git.reset`), then the tokens after it, past the key of an object
// (`{args: [...]}`), up to a mark that ends the call (endsCall). spread
// says the call takes its words from a list (spreadsWords), whose mark
// right after git ends nothing.
func callWords(
	text string,
	tokens []scriptToken,
	k int,
	rest []string,
	spread bool,
) func() (string, bool) {
	j := k
	return func() (string, bool) {
		if len(rest) > 0 {
			w := rest[0]
			rest = rest[1:]
			return w, true
		}
		for j+1 < len(tokens) {
			j++
			if endsCall(text[tokens[j-1].end:tokens[j].at]) && (j > k+1 || !spread) {
				return "", false
			}
			if !objectKey(text, tokens, j) {
				return tokens[j].text, true
			}
		}
		return "", false
	}
}

// endsCall reports whether the text between two tokens of a script ends
// the call the first is part of: a closing parenthesis or brace, a
// semicolon, or a closing bracket that no + follows, which adds a list.
func endsCall(gap string) bool {
	return strings.ContainsAny(gap, ");}") ||
		strings.Contains(gap, "]") && !strings.Contains(gap, "+")
}

// objectKey reports whether tokens[j] is the key of an object or a
// keyword: a colon follows it, past any quote.
func objectKey(text string, tokens []scriptToken, j int) bool {
	end := len(text)
	if j+1 < len(tokens) {
		end = tokens[j+1].at
	}
	return strings.HasPrefix(strings.TrimLeft(text[tokens[j].end:end], "\"'` \t"), ":")
}

// spreadsWords reports whether the git call at tokens[k] takes its words
// from a list built before it: `["git", *args]` or `["git"] + args`.
func spreadsWords(text string, tokens []scriptToken, k int) bool {
	end := len(text)
	if k+1 < len(tokens) {
		end = tokens[k+1].at
	}
	gap := text[tokens[k].end:end]
	return strings.Contains(gap, "*") || strings.Contains(gap, "]") && strings.Contains(gap, "+")
}

// touchesIgnored reports whether a subcommand may delete or overwrite an
// ignored file in some form: one whose clean tree is read with --ignored
// (statusExtra), one that writes the work tree from a tree (writeSource),
// and a plain move (plainMoveReaders).
func touchesIgnored(sub string) bool {
	c := gitInvocation{sub: sub}
	_, _, read := writeSource(c, true)
	return len(statusExtra(c, true)) > 0 || !read || plainMoveReaders[sub] != nil
}

// scriptGitHinted is d, a denial for a script readScriptGit read, with the
// subcommand it names and scriptGitHint added.
func scriptGitHinted(d *Denial, sub string) *Denial {
	if d == nil {
		return nil
	}
	return &Denial{
		Guard:  d.Guard,
		Reason: d.Reason + " The script names git with `" + sub + "`: " + scriptGitHint,
	}
}

// readsPythonHeredoc reports whether a step runs Python that reads a
// heredoc, whose denial also names the heredoc form belt proves runs no
// git (interpHinted).
func readsPythonHeredoc(s walkStep) bool {
	at := scriptRunAt(s.tokens)
	return s.docText != "" && at < len(s.tokens) && interpreterLang(s.tokens[at]) == "python"
}

// interpSettings says why the clean-tree pass cannot vouch for a script
// readScriptGit reads, or nil: git there runs with the settings of the
// interpreter's command, so a git config variable exported before it, sudo
// or env in front of it, or an assignment there of a variable git reads
// voids the pass, as for git itself (ownShifter).
func interpSettings(s walkStep) error {
	pre := s.tokens[:runAt(s.tokens)]
	if s.configEnv || overridesConfig(pre) || slices.ContainsFunc(pre, assignsGitVariable) {
		return errOwnSettings
	}
	return nil
}

// scriptTexts returns, joined by newlines, the text of the scripts a step
// runs in a language that is no shell: each one the walk found
// (walkStep.scripts: an inline -c or -e script, a heredoc, a here-string or
// a pipe an interpreter reads, a file the command wrote and runs), and for
// a command whose name runsScript names, its words after the name that are
// no option of its own (an inline script, an awk program, the arguments a
// script may hand git), the heredocs it reads on any descriptor (`python3
// /dev/fd/3 3<<'EOF'`), its here-strings, and the text of the commands in
// front of it when echo, printf or cat pipes into it. Each text is read
// once, so the window around a git word never reaches a copy of its own
// script. A command of a heredoc body an interpreter reads (walkStep.interp)
// is part of that script, which its interpreter's step reads whole.
func scriptTexts(s walkStep) string {
	var texts []string
	add := func(text string) {
		if text = strings.TrimSpace(text); text != "" && !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	for _, f := range s.scripts {
		add(f.text)
	}
	at := scriptRunAt(s.tokens)
	if s.interp || at >= len(s.tokens) || !runsScript(s.tokens[at]) {
		return strings.Join(texts, "\n")
	}
	runner := filepath.Base(unquoteWord(s.tokens[at]))
	for _, t := range runnerCode(s.tokens[at+1:], runner) {
		add(unquoteWord(t))
	}
	add(s.docText)
	for k, r := range s.redirs {
		if r.op == "<<<" && k < len(s.targetWords) {
			add(unquoteWord(s.targetWords[k].raw))
		}
	}
	if len(s.feeder) > 0 && scriptPrinters[filepath.Base(unquoteWord(s.feeder[0].raw))] {
		add(s.pipeText)
	}
	return strings.Join(texts, "\n")
}

// runnerCode returns the words of a code runner's arguments that hold code:
// the word after an option that takes code (codeFlag: -c, -e, -r, --eval
// and the like) or after deno's eval, an option word with more glued to it
// (`-e'…'`), and awk's program, its first operand when no -f names a file.
// A script file to run and the arguments it gets hold none
// (`python3 -m pytest -k "git and checkout"`).
func runnerCode(args []string, runner string) []string {
	var out []string
	awk := awkNames[runner]
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case awk && a == "-f":
			return out
		case awk && (a == "-F" || a == "-v"):
			i++
		case codeFlag.MatchString(a) || a == "eval":
			if i+1 < len(args) {
				out = append(out, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 2:
			out = append(out, a)
		case awk && !strings.HasPrefix(a, "-"):
			return append(out, a)
		}
	}
	return out
}

var (
	// awkNames are the common builds of awk, whose program is its first
	// operand.
	awkNames = wordSet("awk gawk mawk nawk")
	// codeFlag matches an option a code runner takes code with: a short
	// option or cluster ending in c, e, E or r (python -c, perl -ne, php
	// -r), node's -p, and the long and PowerShell forms.
	codeFlag = regexp.MustCompile(
		`^-[A-Za-z0-9]*[ceEr]$|^-p$|^--(?:eval|print|command|exec|expr)$|^-(?:Command|command)$`,
	)
)

// scriptPrinters are the commands whose output is text the command line
// shows: what they pipe into a program that runs code may be its script.
var scriptPrinters = wordSet("echo printf cat")

// scriptLanguages are the programs that run code from a word, a heredoc, a
// pipe or a file descriptor besides the interpreters scriptRunner names
// (Python, Perl, Ruby, Node, osascript, Deno, Bun): awk in its four common
// builds, expect, R, Julia, PowerShell, Elixir and the TypeScript runners.
// versionedLanguage adds PHP, Lua, LuaJIT and Tcl, and a versioned name of
// those or of Perl and Ruby (php8.3, lua5.4, ruby3.3).
var (
	scriptLanguages = wordSet(
		"awk gawk mawk nawk expect Rscript julia pwsh powershell elixir tsx ts-node",
	)
	versionedLanguage = regexp.MustCompile(`^(?:php|lua|luajit|tclsh|perl|ruby)[0-9.]*$`)
)

// runsScript reports whether a command name runs code in a language that is
// no shell: an interpreter scriptRunner names that is no shell, or one of
// scriptLanguages or versionedLanguage. Any other program's words are data
// to belt, as cat's and gh's are.
func runsScript(word string) bool {
	name := filepath.Base(unquoteWord(word))
	if _, ok := scriptRunner(name); ok {
		return !shellInterpreters[name]
	}
	return scriptLanguages[name] || versionedLanguage.MatchString(name)
}

// codeLaunchers are the launchers scriptRunAt reads past besides uv run,
// each with the word after its name that makes it one ("" for none): npx
// and bunx run a package's binary, pnpm exec one of the project's, poetry
// run and pipenv run a command in a project's environment, and xargs the
// command after its options.
var codeLaunchers = map[string]string{
	"npx": "", "bunx": "", "xargs": "", "gxargs": "",
	"pnpm": "exec", "poetry": "run", "pipenv": "run",
}

// scriptRunAt returns the index of the word a command runs as its name, as
// runCommandAt does, and past a codeLaunchers launcher: the first word after
// it that names a program that runs code (runsScript), so a launcher's own
// options and their values need no table. A launcher that starts no such
// program keeps its own index.
func scriptRunAt(tokens []string) int {
	i := runCommandAt(tokens)
	if i >= len(tokens) {
		return i
	}
	sub, launcher := codeLaunchers[filepath.Base(tokens[i])]
	if !launcher || sub != "" && (i+1 >= len(tokens) || tokens[i+1] != sub) {
		return i
	}
	if k := slices.IndexFunc(tokens[i+1:], runsScript); k >= 0 {
		return i + 1 + k
	}
	return i
}

// scriptWords splits a script into the words readScriptGit reads: runs of
// letters, digits and _-/, so `["git", "stash"]`, "git stash" and the
// attribute chain git.reset read the same.
func scriptWords(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_-/", r)
	})
}

// scriptMovesGit matches a script that names a way to run git in another
// directory or with other settings than the command's own: a cd, pushd or
// chdir, a cwd argument, git's --git-dir, --work-tree or --config-env, and
// any GIT_ variable. A -C or -c right after git counts too (scriptGit.read).
var scriptMovesGit = regexp.MustCompile(
	`\bf?chdir\b|\bcwd\b|\bcd\b|\bpushd\b|\bGIT_\w+|--git-dir|--work-tree|--config-env`,
)
