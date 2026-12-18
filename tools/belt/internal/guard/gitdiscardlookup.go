package guard

// lookupCommands print where the shell finds each name they are given and
// run none of them: `which git`, `type -a git`, zsh's `whence` and `where`.
var lookupCommands = wordSet("which type whence where")

// looksUp reports whether a step runs a lookupCommands command as its bare
// first word, so git in it is a name to look up, not a command.
func looksUp(s walkStep) bool {
	return !s.prose && !s.unread && len(s.tokens) > 0 && lookupCommands[s.tokens[0]]
}

// printsOnly reports whether what a lookupCommands call in text prints can
// run nowhere: every command in it is simple (no pipe, heredoc, subshell or
// group, and no redirection but a lookup's quietRedirects) and one that
// runs no text (printsNothingElse). A substitution may stand only in an
// argument of a lookup or a readOnlyCommands command, with text that
// prints only too. Anything else may hand the printed path to a command
// (`$(which git) stash clear`, `which git | xargs ...`, `which git > x.sh`),
// so a lookup there keeps the reading fedOperands gives it. Text deeper
// than maxShellNesting is not read.
func printsOnly(text string, depth int) bool {
	cmds, ok := readShell(text)
	if !ok || depth > maxShellNesting {
		return false
	}
	for _, c := range cmds {
		if !printsNothingElse(text, c, depth) {
			return false
		}
	}
	return true
}

// printsNothingElse reports whether one command of text, at depth, only
// prints: a lookup, a readOnlyCommand, `command -v` or `-V`, git (whose own
// steps the guard judges), cd or pwd, with nothing in front of it, standing
// alone in its pipeline, with no heredoc or subshell, no redirection but a
// lookup's quietRedirects, and substitutions only as printsOnly allows.
func printsNothingElse(text string, c shellCmd, depth int) bool {
	tokens := c.tokens()
	if len(tokens) == 0 || len(c.subshells) > 0 || len(c.docs) > 0 ||
		c.before == jointPipe || c.after == jointPipe {
		return false
	}
	lookup := lookupCommands[tokens[0]]
	if len(c.targets) > 0 && (!lookup || !quietRedirects(c)) {
		return false
	}
	printer := lookup || readOnlyCommand(tokens)
	switch {
	case printer, tokens[0] == "git", tokens[0] == "cd", tokens[0] == "pwd":
	case tokens[0] == "command" && len(tokens) > 1 && (tokens[1] == "-v" || tokens[1] == "-V"):
	default:
		return false
	}
	for k, w := range c.words {
		pieces := w.pieces()
		if len(pieces) > 0 && (k == 0 || !printer) {
			return false
		}
		for _, p := range pieces {
			if !printsOnly(p.code(text), depth+1) {
				return false
			}
		}
	}
	return true
}

// nullWrites are the redirections that send output to their target: >,
// >> and >| for one descriptor, &> and &>> for stdout and stderr both.
var nullWrites = wordSet("> >> >| &> &>>")

// quietRedirects reports whether every redirection of c sends output to
// the literal /dev/null (nullWrites) or copies stderr onto stdout (2>&1) or
// stdout onto stderr (1>&2, >&2), so what c prints reaches no file and no
// command. A file, a variable, a process substitution, a >& to a word and
// any input redirection do not count.
func quietRedirects(c shellCmd) bool {
	if len(c.redirs) != len(c.targets) {
		return false
	}
	for i, r := range c.redirs {
		target, ok := c.targets[i].literal()
		switch {
		case !ok:
			return false
		case nullWrites[r.op] && target == "/dev/null":
		case r.op == ">&" && r.fd == "2" && target == "1":
		case r.op == ">&" && (r.fd == "" || r.fd == "1") && target == "2":
		default:
			return false
		}
	}
	return true
}
