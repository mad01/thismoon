package guard

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// printfText returns what a printf of literal words prints, for a call
// that publishes it: the format with its escapes read and its conversions
// filled from the arguments, the format used again while arguments are
// left, as bash, zsh and /usr/bin/printf do. ok is false for any other
// command and wherever those printfs may print different text or belt
// cannot tell the text: a word that is not literal ($'...' counts as
// literal), an option (-v), a * width, a conversion other than %s, %b, %c,
// %d, %i and %%, an octal escape that starts with \0 in the format or with
// any digit in a %b argument, \c in the format, an integer it cannot read,
// or text past maxPrintfText.
func printfText(words []placedWord) (string, bool) {
	if len(words) < 2 {
		return "", false
	}
	if name, ok := words[0].literal(); !ok || filepath.Base(name) != "printf" {
		return "", false
	}
	args := make([]string, 0, len(words)-1)
	for _, w := range words[1:] {
		v, ok := w.literalANSIC()
		if !ok {
			return "", false
		}
		args = append(args, v)
	}
	if args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") && args[0] != "-" {
		return "", false
	}
	p := printfRun{args: args[1:]}
	for {
		used := p.used
		if !p.format(args[0]) {
			return "", false
		}
		if p.stopped || p.used >= len(p.args) || p.used == used {
			return p.out.String(), true
		}
	}
}

// maxPrintfText bounds the text printfText renders, and maxPrintfWidth a
// width or a precision in its format.
const (
	maxPrintfText  = 1 << 20
	maxPrintfWidth = 4096
)

// printfRun is one printf's rendering: its arguments, how many the format
// used so far, the text, and whether a \c in a %b argument stopped it.
type printfRun struct {
	args    []string
	used    int
	out     strings.Builder
	stopped bool
}

// format renders the format once. ok is false where printfText gives up.
func (p *printfRun) format(f string) bool {
	for i := 0; i < len(f) && !p.stopped; i++ {
		switch f[i] {
		case '\\':
			n, ok := p.escape(f[i+1:], false)
			if !ok {
				return false
			}
			i += n
		case '%':
			n, ok := p.conversion(f[i+1:])
			if !ok {
				return false
			}
			i += n
		default:
			p.out.WriteByte(f[i])
		}
		if p.out.Len() > maxPrintfText {
			return false
		}
	}
	return true
}

// escape writes the escape whose text after the backslash starts rest, and
// returns how many bytes of rest it took. arg marks a %b argument, where
// \c stops all output and an octal escape is \0 with up to three digits;
// in the format an octal escape is one to three digits.
func (p *printfRun) escape(rest string, arg bool) (int, bool) {
	if rest == "" {
		p.out.WriteByte('\\')
		return 0, true
	}
	if c, ok := simpleEscapes[rest[0]]; ok {
		p.out.WriteByte(c)
		return 1, true
	}
	switch c := rest[0]; {
	case c == 'c':
		p.stopped = arg
		return 1, arg
	case c == '0' && !arg, c >= '1' && c <= '7' && arg:
		return 0, false
	case c >= '0' && c <= '7':
		from := 0
		if arg {
			from = 1
		}
		n := from + digitRun(rest[from:], 3, 8)
		v, _ := strconv.ParseUint("0"+rest[from:n], 8, 16)
		p.out.WriteByte(byte(v))
		return n, true
	case c == 'x' || c == 'u' || c == 'U':
		size := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
		n := digitRun(rest[1:], size, 16)
		if n == 0 {
			return 0, false
		}
		v, _ := strconv.ParseUint(rest[1:1+n], 16, 32)
		if c == 'x' {
			p.out.WriteByte(byte(v))
		} else {
			p.out.WriteRune(rune(v))
		}
		return 1 + n, true
	}
	p.out.WriteByte('\\')
	return 0, true
}

// simpleEscapes are the one-letter escapes every printf reads alike.
var simpleEscapes = map[byte]byte{
	'\\': '\\', 'a': '\a', 'b': '\b', 'e': 0x1b, 'E': 0x1b, 'f': '\f',
	'n': '\n', 'r': '\r', 't': '\t', 'v': '\v', '"': '"', '\'': '\'',
}

// digitRun returns how many of the first max bytes of s are digits in base.
func digitRun(s string, max, base int) int {
	n := 0
	for n < len(s) && n < max {
		if _, err := strconv.ParseUint(s[n:n+1], base, 8); err != nil {
			break
		}
		n++
	}
	return n
}

// conversion writes the conversion whose text after the % starts rest, and
// returns how many bytes of rest it took.
func (p *printfRun) conversion(rest string) (int, bool) {
	i := 0
	for i < len(rest) && strings.IndexByte("-+ #0", rest[i]) >= 0 {
		i++
	}
	flags := rest[:i]
	width := digitRun(rest[i:], len(rest), 10)
	widthText := rest[i : i+width]
	i += width
	precText, hasPrec := "", false
	if i < len(rest) && rest[i] == '.' {
		n := digitRun(rest[i+1:], len(rest), 10)
		precText, hasPrec = rest[i+1:i+1+n], true
		i += 1 + n
	}
	if i >= len(rest) || tooWide(widthText) || tooWide(precText) {
		return 0, false
	}
	spec := "%" + flags + widthText
	if hasPrec {
		spec += "." + precText
		if precText == "" {
			spec += "0"
		}
	}
	switch rest[i] {
	case '%':
		p.out.WriteByte('%')
	case 's', 'b', 'c':
		if strings.Trim(flags, "-") != "" || !p.text(rest[i], spec, "%"+flags+widthText+"s") {
			return 0, false
		}
	case 'd', 'i':
		v, ok := printfInteger(p.next())
		if !ok {
			return 0, false
		}
		fmt.Fprintf(&p.out, spec+"d", v)
	default:
		return 0, false
	}
	return i + 1, true
}

// tooWide reports whether a width or precision passes maxPrintfWidth.
func tooWide(digits string) bool {
	n, err := strconv.Atoi(digits)
	return digits != "" && (err != nil || n > maxPrintfWidth)
}

// next returns the next argument, "" once they are used up.
func (p *printfRun) next() string {
	if p.used >= len(p.args) {
		p.used++
		return ""
	}
	p.used++
	return p.args[p.used-1]
}

// text writes the next argument for a %s, %b or %c conversion: padded or
// cut as spec says, %c's first character padded as pad says. A cut of text
// that is not ASCII is refused, since printf cuts bytes where fmt cuts
// characters.
func (p *printfRun) text(conv byte, spec, pad string) bool {
	arg := p.next()
	switch conv {
	case 'c':
		if arg != "" {
			_, n := utf8.DecodeRuneInString(arg)
			arg = arg[:n]
		}
		fmt.Fprintf(&p.out, pad, arg)
		return true
	case 'b':
		var ok bool
		if arg, ok = p.argEscapes(arg); !ok {
			return false
		}
	}
	if strings.Contains(spec, ".") && !isASCII(arg) {
		return false
	}
	fmt.Fprintf(&p.out, spec+"s", arg)
	return true
}

// isASCII reports whether s holds ASCII bytes alone.
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// argEscapes returns a %b argument with its escapes read. A \c in it stops
// all output after it.
func (p *printfRun) argEscapes(arg string) (string, bool) {
	sub := printfRun{}
	for i := 0; i < len(arg) && !sub.stopped; i++ {
		if arg[i] != '\\' {
			sub.out.WriteByte(arg[i])
			continue
		}
		n, ok := sub.escape(arg[i+1:], true)
		if !ok {
			return "", false
		}
		i += n
	}
	p.stopped = sub.stopped
	return sub.out.String(), true
}

// printfInteger reads an argument of %d as printf does: empty is 0, a
// leading ' or " gives the next character's value, and otherwise a decimal,
// 0x hex or 0 octal number with an optional sign. Go's other number forms
// (an _, 0b, 0o) are refused.
func printfInteger(arg string) (int64, bool) {
	switch {
	case arg == "":
		return 0, true
	case arg[0] == '\'' || arg[0] == '"':
		if len(arg) == 1 {
			return 0, true
		}
		r, _ := utf8.DecodeRuneInString(arg[1:])
		return int64(r), true
	}
	digits := strings.TrimLeft(arg, "+-")
	if strings.Contains(arg, "_") || strings.HasPrefix(digits, "0b") ||
		strings.HasPrefix(digits, "0B") || strings.HasPrefix(digits, "0o") ||
		strings.HasPrefix(digits, "0O") {
		return 0, false
	}
	v, err := strconv.ParseInt(arg, 0, 64)
	return v, err == nil
}
