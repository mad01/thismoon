// Package docscope is the one rule for which files the docs sources in
// semantic.docs.sources cover: the markdown under a source's paths, in the
// main checkout of the source's repo. The docs index builds from it, and the
// lexical docs search turns it into a zoekt query (Query), so the two
// searches cover the same files. It needs no model and no index, and it
// imports neither search backend.
package docscope

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mad01/thismoon/services/csl/internal/grammar"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// markdownLang is the language tag a file needs to be in scope.
const markdownLang = "markdown"

// Source is a configured source resolved to its main checkout.
type Source struct {
	// Name is the repo as config lists it; it keys the docs index store.
	Name string
	// Repo is the main checkout the source resolved to.
	Repo finder.Repo
	// Paths are the clean repo-relative folders or files the source covers;
	// "." is the whole repo. Config load refuses a source without one.
	Paths []string
}

// Skip is a configured source that resolved to no single main checkout,
// with the reason.
type Skip struct {
	Name   string
	Reason string
}

// Resolve matches each configured source to exactly one main checkout among
// repos, by org/repo name, case-insensitively. A linked worktree never
// matches: its .git is a file. So a docs search reads the main index, and
// the CLI and the MCP tools refuse it with a worktree. A source with no
// match, or with more than one, comes back in the second return with the
// reason, so one missing checkout never stops the others.
func Resolve(sources []config.DocsSource, repos []finder.Repo) ([]Source, []Skip) {
	var resolved []Source
	var skipped []Skip
	for _, src := range sources {
		var matches []finder.Repo
		for _, r := range repos {
			if strings.EqualFold(r.Name, src.Repo) && isMainCheckout(r.Path) {
				matches = append(matches, r)
			}
		}
		switch len(matches) {
		case 0:
			skipped = append(skipped, Skip{
				Name:   src.Repo,
				Reason: "no main checkout under the configured dirs ('csl repo --list' names what csl sees)",
			})
		case 1:
			resolved = append(resolved, Source{Name: src.Repo, Repo: matches[0], Paths: src.Paths})
		default:
			paths := make([]string, len(matches))
			for i, m := range matches {
				paths[i] = m.Path
			}
			skipped = append(skipped, Skip{
				Name:   src.Repo,
				Reason: "more than one checkout: " + strings.Join(paths, ", "),
			})
		}
	}
	return resolved, skipped
}

// isMainCheckout reports whether dir holds a repo's own .git directory. A
// linked worktree carries a .git file pointing back at its main checkout.
func isMainCheckout(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil && info.IsDir()
}

// UnderPath reports whether the slash-separated repo-relative path rel is
// the clean path p or lies inside it: a folder holds itself and what is
// under it, a file matches itself only, and "." holds the whole repo.
// Matching is case-sensitive. It is the one rule for a source's paths at
// build time, for the docs search's path filter, and for Query.
func UnderPath(rel, p string) bool {
	return p == "." || rel == p || strings.HasPrefix(rel, p+"/")
}

// Contains reports whether the repo-relative path rel is markdown inside
// one of paths: a file grammar.LangForPath tags markdown, under one of them
// by UnderPath.
func Contains(rel string, paths []string) bool {
	if grammar.LangForPath(rel) != markdownLang {
		return false
	}
	slashed := filepath.ToSlash(rel)
	return slices.ContainsFunc(paths, func(p string) bool { return UnderPath(slashed, p) })
}
