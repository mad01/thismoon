package config

import (
	"errors"
	"fmt"
	"strings"
)

var errUnclosedClass = errors.New("unclosed '['")

// charClasses are the [:name:] classes git's wildmatch knows.
var charClasses = map[string]bool{
	"alnum": true, "alpha": true, "blank": true, "cntrl": true,
	"digit": true, "graph": true, "lower": true, "print": true,
	"punct": true, "space": true, "upper": true, "xdigit": true,
}

// checkPathspecs checks the guard's file_patterns, which go to git as
// pathspecs. git takes a glob it cannot use without an error and matches no
// file with it, so the guard would skip the files the entry was meant to
// cover (tools/suspenders/docs/adr/0001). path.Match is no check here: its
// bracket rules differ from git's.
func checkPathspecs(patterns []string) error {
	for _, p := range patterns {
		if err := checkWildmatch(pathspecGlob(p)); err != nil {
			return fmt.Errorf("pathspec %q: %w", p, err)
		}
	}
	return nil
}

// pathspecGlob returns the part of a pathspec git matches as a glob: the
// text after a ":(...)" magic prefix, or "" when that prefix turns globbing
// off with literal. Short magic such as ":!" holds no glob syntax, and git
// itself fails on magic it does not know.
func pathspecGlob(p string) string {
	if !strings.HasPrefix(p, ":(") {
		return p
	}
	end := strings.IndexByte(p, ')')
	if end < 0 {
		return ""
	}
	for magic := range strings.SplitSeq(p[2:end], ",") {
		if magic == "literal" {
			return ""
		}
	}
	return p[end+1:]
}

// checkWildmatch reports a glob git's wildmatch gives up on: a '[' with no
// closing ']', an unknown [:class:], or a '\' with nothing after it.
func checkWildmatch(p string) error {
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '\\':
			i++
			if i == len(p) {
				return errors.New(`trailing '\'`)
			}
		case '[':
			end, err := classEnd(p, i)
			if err != nil {
				return err
			}
			i = end
		}
	}
	return nil
}

// classEnd returns the index of the ']' that closes the bracket expression
// opened at p[open]. It walks the class as wildmatch does: a leading '!' or
// '^' negates, the first member may be ']', '\' escapes, a '-' after a member
// makes a range, and "[:name:]" must name a known class.
func classEnd(p string, open int) (int, error) {
	i := open + 1
	if i < len(p) && (p[i] == '!' || p[i] == '^') {
		i++
	}
	canRange := false
	for first := true; ; first, i = false, i+1 {
		if i >= len(p) {
			return 0, errUnclosedClass
		}
		c := p[i]
		switch {
		case c == ']' && !first:
			return i, nil
		case c == '\\':
			i++
			canRange = true
		case c == '-' && canRange && i+1 < len(p) && p[i+1] != ']':
			i++
			if p[i] == '\\' {
				i++
			}
			canRange = false
		case c == '[' && i+1 < len(p) && p[i+1] == ':':
			end, err := namedClassEnd(p, i)
			if err != nil {
				return 0, err
			}
			// A '[' with no ":]" after it is a plain member.
			canRange = end < 0
			if end >= 0 {
				i = end
			}
		default:
			canRange = true
		}
	}
}

// namedClassEnd returns the index of the ']' that ends the "[:name:]" at
// p[at], or -1 when no ":]" follows, which makes the '[' a plain member.
func namedClassEnd(p string, at int) (int, error) {
	k := strings.IndexByte(p[at+2:], ']')
	if k < 0 {
		return 0, errUnclosedClass
	}
	end := at + 2 + k
	if k == 0 || p[end-1] != ':' {
		return -1, nil
	}
	if name := p[at+2 : end-1]; !charClasses[name] {
		return 0, fmt.Errorf("unknown class [:%s:]", name)
	}
	return end, nil
}
