package guard

import (
	"slices"
	"strings"
)

// ghValueFlags are the flags that take a value, per gh command that
// publishes ("group sub", and "api" for the api group), as each one's
// --help lists them under FLAGS and INHERITED FLAGS (gh 2.106). Every other
// flag is a switch. readGhArgs reads a call's words with them, so the value
// of one is never read as an operand, nor an operand as a value.
var ghValueFlags = map[string]map[string]bool{
	"pr create": wordSet("-R --repo -a --assignee --attach -B --base -b --body -F --body-file " +
		"-H --head -l --label -m --milestone -p --project --recover -r --reviewer -T --template -t --title"),
	"pr edit": wordSet(
		"-R --repo --add-assignee --add-label --add-project --add-reviewer --attach " +
			"-B --base -b --body -F --body-file -m --milestone --remove-assignee --remove-label " +
			"--remove-project --remove-reviewer -t --title",
	),
	"pr comment": wordSet("-R --repo --attach -b --body -F --body-file"),
	"pr review":  wordSet("-R --repo -b --body -F --body-file"),
	"pr merge": wordSet("-R --repo -A --author-email -b --body -F --body-file " +
		"--match-head-commit -t --subject"),
	"pr revert": wordSet("-R --repo -b --body -F --body-file -t --title"),
	"pr close":  wordSet("-R --repo -c --comment"),
	"pr reopen": wordSet("-R --repo -c --comment"),
	"issue create": wordSet("-R --repo -a --assignee --attach --blocked-by --blocking -b --body " +
		"-F --body-file -l --label -m --milestone --parent -p --project --recover -T --template " +
		"-t --title --type"),
	"issue edit": wordSet("-R --repo --add-assignee --add-blocked-by --add-blocking --add-label " +
		"--add-project --add-sub-issue --attach -b --body -F --body-file -m --milestone --parent " +
		"--remove-assignee --remove-blocked-by --remove-blocking --remove-label --remove-project " +
		"--remove-sub-issue -t --title --type"),
	"issue comment": wordSet("-R --repo --attach -b --body -F --body-file"),
	"issue close":   wordSet("-R --repo -c --comment --duplicate-of -r --reason"),
	"issue reopen":  wordSet("-R --repo -c --comment"),
	"issue develop": wordSet("-R --repo -b --base --branch-repo -n --name --worktree"),
	"issue artifact create": wordSet(
		"-R --repo --attach -b --body -F --body-file --name --type",
	),
	"issue artifact edit": wordSet(
		"-R --repo --attach -b --body -F --body-file --name --restore-version",
	),
	"discussion create": wordSet("-R --repo -b --body -F --body-file -c --category " +
		"-l --label -t --title"),
	"discussion edit": wordSet("-R --repo --add-label -b --body -F --body-file " +
		"-c --category --remove-label -t --title"),
	"discussion comment": wordSet("-R --repo -b --body -F --body-file"),
	"agent-task create":  wordSet("-R --repo -b --base -a --custom-agent -F --from-file"),
	"workflow run":       wordSet("-R --repo -F --field -f --raw-field -r --ref"),
	"release create": wordSet("-R --repo --discussion-category -n --notes -F --notes-file " +
		"--notes-start-tag --target -t --title"),
	"release edit": wordSet("-R --repo --discussion-category -n --notes -F --notes-file --tag " +
		"--target -t --title"),
	"release upload": wordSet("-R --repo"),
	"gist create":    wordSet("-d --desc -f --filename"),
	"gist edit":      wordSet("-a --add -d --desc -f --filename -r --remove"),
	"gist rename":    wordSet(""),
	"repo create": wordSet(
		"-d --description -g --gitignore -h --homepage -l --license -r --remote " +
			"-s --source -t --team -p --template",
	),
	"repo edit": wordSet(
		"--add-topic --default-branch -d --description -h --homepage --remove-topic " +
			"--squash-merge-commit-message --visibility",
	),
	"repo rename":  wordSet("-R --repo"),
	"label create": wordSet("-R --repo -c --color -d --description"),
	"label edit":   wordSet("-R --repo -c --color -d --description -n --name"),
	"api": wordSet("--cache -F --field -H --header --hostname --input -q --jq -X --method " +
		"-p --preview -f --raw-field -t --template"),
}

// ghFileFlags are the flags whose value names a file a gh call reads text
// from: --recover is the JSON input `pr create` and `issue create` saved
// from a failed run, title and body included. For a command ghValueFlags
// does not list, they and -R/--repo are the flags read as taking a value.
var ghFileFlags = []string{"--body-file", "-F", "--notes-file", "--input", "--recover"}

var ghOtherValueFlags = wordSet("-R --repo " + strings.Join(ghFileFlags, " "))

// ghArgs is a gh call's words as gh's flag library reads them: each value
// a flag is given, under the flag as written, the switches given without
// one, and the operands, the group and subcommand first, each with the
// index of the word that holds it (operandAt), so a reader can look at how
// the word was written.
type ghArgs struct {
	values    []ghFlagValue
	switches  []string
	operands  []string
	operandAt []int
}

// flags returns every flag the call is given, as written (-d, --clone):
// the switches and the flags given a value, an =value on a switch
// included.
func (a ghArgs) flags() []string {
	out := slices.Clone(a.switches)
	for _, v := range a.values {
		out = append(out, v.flag)
	}
	return out
}

// ghFlagValue is the value one flag of a gh call is given, and the index of
// the word that holds it: the flag's own word for a stuck value (-Fn.md,
// --body-file=n.md), else the next.
type ghFlagValue struct {
	flag, value string
	at          int
}

// operand adds the operand at index i of args.
func (a *ghArgs) operand(args []string, i int) {
	a.operands = append(a.operands, args[i])
	a.operandAt = append(a.operandAt, i)
}

// readArgs reads the call's words with the value flags of its command
// (ghValueFlags).
func (c ghInvocation) readArgs() ghArgs {
	key := c.group + " " + c.sub
	if c.group == "api" {
		key = "api"
	}
	takes, ok := ghValueFlags[key]
	if !ok {
		takes = ghOtherValueFlags
	}
	return readGhArgs(c.args, takes)
}

// readGhArgs reads args, every word after gh, as gh's flag library (pflag)
// reads them, given the flags that take a value (takes). A long flag takes
// the text after its =, or the next word when it takes a value. In a
// bundle of short flags (-dF), a letter with = and more after it takes
// what follows the = (-F=n.md), and otherwise the first letter that takes
// a value takes the rest of the bundle (-Fn.md), or the next word when it
// is the bundle's last (-dF n.md). -- ends the flags, and a lone - is an
// operand.
func readGhArgs(args []string, takes map[string]bool) ghArgs {
	var a ghArgs
	for i := 0; i < len(args); i++ {
		word := args[i]
		switch {
		case word == "--":
			for i++; i < len(args); i++ {
				a.operand(args, i)
			}
			return a
		case strings.HasPrefix(word, "--"):
			name, value, eq := strings.Cut(word, "=")
			switch {
			case eq:
				a.values = append(a.values, ghFlagValue{name, value, i})
			case takes[name] && i+1 < len(args):
				i++
				a.values = append(a.values, ghFlagValue{name, args[i], i})
			case !takes[name]:
				a.switches = append(a.switches, name)
			}
		case strings.HasPrefix(word, "-") && word != "-":
			switches, flag, value, next, ok := ghShortValue(word, takes)
			a.switches = append(a.switches, switches...)
			if next {
				if i+1 >= len(args) {
					continue
				}
				i++
				value = args[i]
			}
			if ok {
				a.values = append(a.values, ghFlagValue{flag, value, i})
			}
		default:
			a.operand(args, i)
		}
	}
	return a
}

// ghShortValue reads one bundle of short flags for readGhArgs: the
// switches in front of the flag in it that is given a value, that flag and
// its value, or next when the value is the next word. ok is false for a
// bundle of switches alone, which are all in switches then.
func ghShortValue(
	bundle string,
	takes map[string]bool,
) (switches []string, flag, value string, next, ok bool) {
	for j := 1; j < len(bundle); j++ {
		flag, rest := "-"+bundle[j:j+1], bundle[j+1:]
		switch {
		case len(rest) > 1 && rest[0] == '=':
			return switches, flag, rest[1:], false, true
		case !takes[flag]:
			switches = append(switches, flag)
			continue
		case rest != "":
			return switches, flag, rest, false, true
		}
		return switches, flag, "", true, true
	}
	return switches, "", "", false, false
}

// valuesOf returns every value any of the flags is given, in order.
func (a ghArgs) valuesOf(flags ...string) []string {
	var values []string
	for _, v := range a.values {
		if slices.Contains(flags, v.flag) {
			values = append(values, v.value)
		}
	}
	return values
}
