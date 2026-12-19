package guard

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Text a call publishes may hold a $( ) or a backtick, whose output the
// shell puts there: in a message or body word, a herestring, or a heredoc
// the shell expands. The command text holds only the command, so belt reads
// what the command prints where it can tell (substReader.code) and denies
// where it cannot.

// substReader reads the text a call publishes in a word or a heredoc body
// as the shell renders it: literal parts as they are, a substitution as
// what its command prints where belt can tell (code), a variable by its
// value (variable). A cat of a file in a substitution becomes a ref, read
// later as a file the call names, with the text before and after it in the
// same word put back around it (fileRef.before, fileRef.after): names match
// as whole words, so a name split across the file and the word still
// matches. What belt cannot render denies.
type substReader struct {
	action, repo string
	cwd          string            // the shell's folder, where a substitution runs
	vars         map[string]string // the variables belt expands (shellVars)
	line         string            // the whole command, for lineSets
	bash32       bool              // the step is read as code for bash 3.2 alone
	// splits marks words the call gets as arguments, which the shell splits
	// into words and expands as patterns where a substitution stands outside
	// quotes. A herestring and a heredoc body are not split.
	splits bool
	// site is the call, for a read of the current branch (readsBranch), and
	// fix the way out its denies give, "" for the one for a body (refFix).
	site callSite
	fix  string
	pubs []publication
	refs []fileRef
	// said are the texts rendered with no file in them, and the text
	// between files: the command text holds X=inter and ${X}nalco apart.
	said []string
	// open is the text rendered since the start of the text or the last
	// file, and last the index in refs of that file, -1 for none. cuts
	// counts the files, so code can tell whether one came in its output.
	open strings.Builder
	last int
	cuts int
}

// newSubstReader starts the reader of the argument words of a call at
// site, published as action to repo.
func newSubstReader(site callSite, action, repo string) *substReader {
	return &substReader{
		action: action, repo: repo, cwd: site.step.cwd,
		vars: shellVars(site.step, site.env), line: site.line, bash32: site.step.bash32,
		splits: true, last: -1, site: site,
	}
}

// words renders each word as a text of its own.
func (r *substReader) words(ws []placedWord) {
	for _, w := range ws {
		r.word(w, 0)
		r.flush()
		r.last = -1
	}
}

// heredoc renders a heredoc body the shell expands as a text of its own.
func (r *substReader) heredoc(body string) {
	r.body(body, 0)
	r.flush()
	r.last = -1
}

// flush ends the open text: it is the text after the last file, and goes
// in said. It returns the text.
func (r *substReader) flush() string {
	text := r.open.String()
	r.open.Reset()
	if r.last >= 0 {
		r.refs[r.last].after = text
	}
	if text != "" {
		r.said = append(r.said, text)
	}
	return text
}

// all returns the publications the reader found, the rendered texts among
// them.
func (r *substReader) all() []publication {
	if len(r.said) == 0 {
		return r.pubs
	}
	return append(r.pubs, publication{
		action: r.action, repo: r.repo, where: "words as the shell passes them",
		text: strings.Join(r.said, "\n"),
	})
}

// word renders the parts of one word. An expansion with a body
// (${X:-...}, $((...)), <(...)) may run any command, so it denies; a
// special parameter ($1, $?) is empty or a number in the Bash tool, and
// renders as nothing.
func (r *substReader) word(w placedWord, depth int) {
	for _, p := range w.parts {
		switch p.kind {
		case partLit, partANSIC:
			r.open.WriteString(p.text)
		case partSubst:
			code := p.text
			if !strings.Contains(w.raw, "$("+p.text) {
				code = backtickCode(p.text, p.quoted)
			}
			r.code(code, depth, r.splits && !p.quoted)
		case partVar:
			r.variable(p.text)
		default:
			if p.body.to > p.body.from {
				r.deny(fileSubst, "an expansion in "+w.raw)
			}
		}
	}
}

// code renders what a substitution's command prints as the shell gives it
// (shellOutput): a printf of literal words what printfText reads, an echo
// of literal words its words, a read of the current branch the branch
// (readsBranch), a plain cat of one literal file (or $(< file)) that file,
// and a plain cat of a heredoc its body, which a quoted delimiter keeps as
// written and an unquoted one expands (body). Any other command denies.
// split marks a substitution the shell splits into words (splitOutput).
func (r *substReader) code(code string, depth int, split bool) {
	cmds, ok := readShell(code)
	if !ok || len(cmds) != 1 || len(cmds[0].subshells) > 0 || depth > maxShellNesting {
		r.deny(fileSubst, code)
		return
	}
	start, cuts := r.open.Len(), r.cuts
	c := cmds[0]
	switch text, ok := printfText(c.words); {
	case len(c.targets) == 0 && ok:
		r.open.WriteString(text)
	case len(c.targets) == 0 && plainEcho(c.words):
		r.open.WriteString(echoText(c.words))
	case r.readsBranch(code):
	case !r.cat(code, c, depth):
		r.deny(fileSubst, code)
		return
	}
	if r.cuts != cuts {
		start = 0
	}
	text := r.open.String()
	out := shellOutput(text[start:])
	r.open.Reset()
	r.open.WriteString(text[:start] + out)
	if split {
		r.splitOutput(code, c, cuts, out)
	}
}

// splitOutput checks the output of a substitution outside quotes in a word
// the call gets, which the shell splits into words and expands as a
// pattern: the call would get other words than the one belt reads. Output
// belt holds denies when it holds white space or a glob character
// (splitsWords); the file of a plain cat is checked once it is read
// (fileRef.split); a heredoc that prints a file denies.
func (r *substReader) splitOutput(code string, c shellCmd, cuts int, out string) {
	switch {
	case r.cuts == cuts:
		if splitsWords(out) {
			r.deny(fileSplit, code)
		}
	case r.cuts == cuts+1 && len(c.docs) == 0:
		r.refs[r.last].split = true
	default:
		r.deny(fileSplit, code)
	}
}

// shellOutput is a command's output as a substitution gives it: its NUL
// bytes dropped, as bash drops them, and then its last newlines.
func shellOutput(text string) string {
	return strings.TrimRight(strings.ReplaceAll(text, "\x00", ""), "\n")
}

// splitsWords reports whether text, outside quotes, would be split into
// more words or read as a pattern: it holds white space (the shell's
// default IFS) or a glob character.
func splitsWords(text string) bool {
	return strings.ContainsAny(text, " \t\n*?[")
}

// echoText is what a plain echo (plainEcho) prints, less its last newline:
// its words after the leading -n, -e and -E options, one space between.
func echoText(words []placedWord) string {
	var out []string
	options := true
	for _, w := range words[1:] {
		v, _ := w.literal()
		if options && len(v) > 1 && strings.Trim(v, "-neE") == "" && v[0] == '-' &&
			!strings.Contains(v[1:], "-") {
			continue
		}
		options = false
		out = append(out, v)
	}
	return strings.Join(out, " ")
}

// cat renders a plain cat: of one literal file operand with no
// redirection, of one heredoc with no operand, or $(< file). ok is false
// for anything else.
func (r *substReader) cat(code string, c shellCmd, depth int) bool {
	var operands []placedWord
	switch {
	case len(c.words) == 0:
	case isCat(c.words[0]):
		operands = c.words[1:]
	default:
		return false
	}
	if len(operands) > 0 && operandText(operands[0]) == "--" {
		operands = operands[1:]
	}
	switch {
	case len(c.targets) == 0 && len(operands) == 1:
		return r.file(operands[0])
	case len(c.targets) != 1 || len(operands) > 0 || c.numbered:
		return false
	}
	switch c.redirs[0].op {
	case "<":
		return r.file(c.targets[0])
	case "<<", "<<-":
		if len(c.docs) != 1 {
			return false
		}
		body := code[c.docs[0].body.from:c.docs[0].body.to]
		if c.docs[0].quoted {
			r.open.WriteString(body)
		} else {
			r.body(body, depth+1)
		}
		return true
	}
	return false
}

// isCat reports whether a word names cat plainly.
func isCat(w placedWord) bool {
	name, ok := w.literal()
	return ok && filepath.Base(name) == "cat"
}

// operandText is a word's literal text, "" when it has none.
func operandText(w placedWord) string {
	v, _ := w.literal()
	return v
}

// file adds the file a word names as a ref, with the open text as the text
// before it. ok is false for an option or a -, which change what cat
// prints, and for a pattern, whose files cat prints joined. A file after
// another in the same text joins it (fileRef.joins): the files of one text
// are read as one, so a name may start in one file and end in the next.
func (r *substReader) file(w placedWord) bool {
	sw := placedSource(w, r.vars)
	if strings.HasPrefix(sw.text, "-") || sw.pattern != "" || sw.odd {
		return false
	}
	joins := r.last >= 0
	before := r.flush()
	r.refs = append(r.refs, fileRef{
		text: sw.text, word: sw, where: "file a substitution prints", dir: r.cwd,
		inShell: true, before: before, joins: joins,
	})
	r.last = len(r.refs) - 1
	r.cuts++
	return true
}

// body renders a heredoc body the shell expands: a backslash before $, `
// or \ quotes it, a $( ) or a backtick is a substitution (code), $NAME and
// ${NAME} are variables, and a special parameter renders as nothing. Any
// other ${ } or a $( ) that does not close denies. Backslash-newlines are
// dropped first (joinedBody).
func (r *substReader) body(text string, depth int) {
	joined := joinedBody(text)
	for i := 0; i < len(joined); i++ {
		c := joined[i]
		switch {
		case c == '\\' && i+1 < len(joined) && strings.IndexByte("$`\\", joined[i+1]) >= 0:
			r.open.WriteByte(joined[i+1])
			i++
		case c == '`':
			end := backtickEnd(joined, i+1)
			r.code(backtickCode(joined[i+1:end], false), depth, false)
			i = end
		case c != '$' || i+1 >= len(joined):
			r.open.WriteByte(c)
		case joined[i+1] == '(':
			end, ok := matchParen(joined, i+1)
			if !ok {
				r.deny(fileSubst, joined[i+2:])
				return
			}
			r.code(joined[i+2:end], depth, false)
			i = end
		case joined[i+1] == '{':
			end := strings.IndexByte(joined[i:], '}')
			if end < 0 || !isShellName(joined[i+2:i+end]) {
				r.deny(fileSubst, "an expansion in a heredoc")
				return
			}
			r.variable(joined[i+2 : i+end])
			i += end
		case isNameStart(joined[i+1]):
			name := leadingName(joined[i+1:])
			r.variable(name)
			i += len(name)
		case strings.IndexByte("0123456789@*#?-$!", joined[i+1]) >= 0:
			i++
		default:
			r.open.WriteByte(c)
		}
	}
}

// variable renders a variable: one the line sets to the current branch
// (callSite.currentBranchVar) has the branch, any other one the line sets
// denies, since its value may be any command's output; any other has the
// value belt expands (shellVars), else the one in belt's own environment,
// which the shell that runs the line inherits.
func (r *substReader) variable(name string) {
	if lineSets(r.line, name) {
		branch, ok := r.site.currentBranchVar(name, r.unread(fileVarSet, "$"+name))
		if !ok {
			r.deny(fileVarSet, "$"+name)
			return
		}
		r.open.WriteString(branch)
		return
	}
	if v, ok := r.vars[name]; ok {
		r.open.WriteString(v)
		return
	}
	r.open.WriteString(os.Getenv(name))
}

// lineSets reports whether a command names the variable name anywhere but
// in a plain reference ($NAME, ${NAME}): an assignment, a read, a for, an
// export or an unset that may give it a value.
func lineSets(line, name string) bool {
	ref := regexp.MustCompile(
		`\$` + regexp.QuoteMeta(name) + `\b|\$\{` + regexp.QuoteMeta(name) + `\}`,
	)
	return mentionsName(ref.ReplaceAllString(line, ""), wordSet(name))
}

// deny records text the call publishes that belt cannot read.
func (r *substReader) deny(read fileRead, detail string) {
	r.pubs = append(r.pubs, r.unread(read, detail))
}

// readsBranch renders a substitution whose code is a whole read of the
// current branch (currentBranchArgs) as the branch belt reads
// (callSite.currentBranch). ok is false for other code, and for a read
// belt cannot be sure of.
func (r *substReader) readsBranch(code string) bool {
	args, ok := currentBranchArgs(code)
	if !ok {
		return false
	}
	branch, ok := r.site.currentBranch(args, r.unread(fileSubst, code))
	if ok {
		r.open.WriteString(branch)
	}
	return ok
}

// unread is the publication of text the call publishes that belt cannot
// read, for deny.
func (r *substReader) unread(read fileRead, detail string) publication {
	where := "output of $(" + brief(detail) + ")"
	switch {
	case read == fileVarSet:
		where = "value of " + detail
	case strings.HasPrefix(detail, "an expansion"):
		where = detail
	}
	return publication{
		action: r.action, repo: r.repo, where: where, unread: true, read: read, detail: detail,
		bash32: r.bash32, fix: r.fix,
	}
}

// brief is a command's text on one line, cut to 60 bytes, for a reason.
func brief(code string) string {
	s := strings.Join(strings.Fields(code), " ")
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}

// unreadSubst is the publication of a call the walk read the token way
// whose words hold a substitution or an expansion: belt cannot tell what
// it publishes. The fail-closed walk (walkStep.unread) drops the quotes,
// backticks and parentheses that would show one, so there any substitution
// in the line counts. A step from a $(cat <<'EOF' ... EOF) message bash 3.2
// may end early says so (walkStep.bash32).
func unreadSubst(action, repo string, tokens []string, s walkStep, line string) []publication {
	if !slices.ContainsFunc(tokens, hasSubst) && (!s.unread || !hasSubst(line)) {
		return nil
	}
	return []publication{{
		action: action, repo: repo, where: "text of a substitution", unread: true,
		read: fileSubst, bash32: s.bash32,
	}}
}

// hasSubst reports whether text holds a $( ), a backtick or a ${ }.
func hasSubst(text string) bool {
	return strings.Contains(text, "$(") || strings.Contains(text, "`") ||
		strings.Contains(text, "${")
}

// refFix is the way out of a deny on a ref name belt cannot read
// (refWordPublications): a body file cannot give a branch its name.
const refFix = "Write the branch name out in the call, or push the current branch as HEAD " +
	"(git push -u origin HEAD), or let the user run it with ! <command> in the prompt."

// substReason is the deny reason for text a substitution or a variable
// gives the call that belt cannot read (fileSubst, fileVarSet), or that
// the shell splits into other words (fileSplit). A ref name gives its own
// way out (publication.fix).
func substReason(p *publication) string {
	way := cmp.Or(p.fix, "Write the text out in the call (a quoted heredoc, "+
		"--body-file - <<'EOF'), or put it in a file and name the file (--body-file notes.md), "+
		"or let the user run it with ! <command> in the prompt.")
	switch {
	case p.bash32:
		return fmt.Sprintf("%s would publish the %s, which belt cannot read. %s",
			p.action, p.where, bash32Hint)
	case p.read == fileSplit:
		return fmt.Sprintf("%s would get the %s outside quotes, and it holds white space "+
			"or a glob character, so the shell splits it into other words than the one belt "+
			"reads. %s", p.action, p.where, cmp.Or(p.fix, "Quote the substitution "+
			"(\"$(cat notes.md)\") so it reaches the call as one word, "+
			"or let the user run it with ! <command> in the prompt."))
	case p.read == fileVarSet:
		return fmt.Sprintf("%s would publish the %s, a variable this Bash call sets, "+
			"and belt cannot tell its value. %s", p.action, p.where, way)
	}
	return fmt.Sprintf("%s would publish the %s, and belt reads only the output of a plain cat "+
		"of files or of a heredoc, of a printf or an echo of literal words, and of a read of "+
		"the current branch (git branch --show-current) that no other command of the line "+
		"may change. %s", p.action, p.where, way)
}

// ghPublishedWords are the words of a gh call that hold text it publishes:
// all but the repo a -R or --repo names, which picks the target, and the
// words that name a file it reads (files), which it reads apart.
func ghPublishedWords(words []placedWord, files []fileRef) []placedWord {
	named := map[int]bool{}
	for _, f := range files {
		if f.ghArg > 0 {
			named[f.ghArg-1] = true
		}
	}
	var out []placedWord
	for i := 0; i < len(words); i++ {
		t, _ := words[i].literal()
		switch {
		case named[i]:
		case t == "-R" || t == "--repo":
			i++
		case strings.HasPrefix(t, "--repo=") || strings.HasPrefix(t, "-R") && len(t) > 2:
		default:
			out = append(out, words[i])
		}
	}
	return out
}

// apiReads reports whether a gh api call is a GET, which publishes
// nothing: gh sends GET unless -X or --method names another method or,
// with no method named, a field or --input is given, which makes it a
// POST. A graphql call is a POST.
func (c ghInvocation) apiReads() bool {
	if c.group != "api" {
		return false
	}
	a := c.readArgs()
	if len(a.operands) < 2 || a.operands[1] == "graphql" {
		return false
	}
	if methods := a.valuesOf("-X", "--method"); len(methods) > 0 {
		return strings.EqualFold(methods[len(methods)-1], "GET")
	}
	return len(a.valuesOf("-f", "--raw-field", "-F", "--field", "--input")) == 0
}

// withANSIC returns text with each $'...' string in it read as the shell
// passes it (ansiCText) added after it: the command text holds
// $'\x69...', where the call gets the name the escapes spell.
func withANSIC(text string) string {
	if !strings.Contains(text, "$'") {
		return text
	}
	return text + "\n" + ansiCText(text)
}
