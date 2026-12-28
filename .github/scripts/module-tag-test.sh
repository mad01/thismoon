#!/bin/bash
# Exercises module-tag.sh in a scratch git repo: which changes make a module
# tag due, which version follows, and which tags it reads. No tag leaves the
# scratch repo. Needs git on PATH. Bash 3.2 compatible.
#
#   bash .github/scripts/module-tag-test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$here/module-tag.sh"

scratch=$(mktemp -d "${TMPDIR:-/tmp}/module-tag-test.XXXXXX")
trap 'rm -r "$scratch"' EXIT

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

# git in the scratch repo: a fixed identity, and no hooks or signing from the
# machine's config.
repo="$scratch/repo"
sgit() {
  git -C "$repo" -c user.name=test -c user.email=test@example.com \
    -c core.hooksPath=/dev/null -c commit.gpgsign=false "$@"
}

# commit <message> <path>...: add a line to each path and commit them.
commit() {
  local message=$1 path
  shift
  for path in "$@"; do
    mkdir -p "$repo/$(dirname "$path")"
    echo "$message" >> "$repo/$path"
  done
  sgit add -A
  sgit commit -q -m "$message"
}

# expect <case> <want> [ALLOW_FIRST] [commit]: the script prints want at the
# commit, HEAD when none is given; an empty want means it prints nothing.
expect() {
  local got
  got=$(cd "$repo" && ALLOW_FIRST="${3:-}" bash "$SCRIPT" ${4:+"$4"} 2> "$scratch/stderr") ||
    fail "$1: exit $?: $(cat "$scratch/stderr")"
  [ "$got" = "$2" ] || fail "$1: got '$got', want '$2': $(cat "$scratch/stderr")"
}

# expect_error <case>: the script fails and prints no tag.
expect_error() {
  local got status=0
  got=$(cd "$repo" && bash "$SCRIPT" 2> "$scratch/stderr") || status=$?
  [ "$status" -ne 0 ] || fail "$1: exit 0, want a failure"
  [ -z "$got" ] || fail "$1: printed '$got' on a failure"
}

mkdir "$repo"
sgit init -q -b main
commit "chore: base" kit/a/a.go buildinfo/buildinfo.go webkit/embed.go \
  webkit/dist/app.js go.mod services/present/main.go

# No module tag yet: only a run that allows the first tag starts the line, and
# a component tag or a bundle tag is not a module tag.
sgit tag present/v9.9.9
sgit tag mcpb-present-9.9.9
expect "no tag, push" ""
expect "no tag, manual run" v0.1.0 1
sgit tag v0.1.0
expect "HEAD is tagged" ""
expect "HEAD is tagged, manual run" "" 1

# Files no importer compiles make no tag due.
commit "feat(present): a service change" services/present/main.go
commit "docs: a guide" docs/GUIDE.md README.md
commit "test(kit): a test" kit/a/a_test.go
commit "docs(kit): a package doc" kit/a/README.md
commit "fix(deps-dev): the webkit toolchain" webkit/package.json webkit/src/app.ts
commit "fix(deps): sums only" go.sum
expect "nothing importable changed" ""

# A fix moves the patch version, and the tag then holds the commits before it.
commit "fix(kit): a fix" kit/a/a.go
expect "fix" v0.1.1
sgit tag v0.1.1
expect "fix, tagged" ""

# A run for an older commit, after a later one got its tag, does nothing.
expect "a commit behind the last tag" "" "" HEAD~1

# A feat moves the minor version; so does a breaking change, never the major.
commit "feat(buildinfo): a field" buildinfo/buildinfo.go
expect "feat" v0.2.0
sgit tag v0.2.0
commit "refactor(kit)!: a renamed function" kit/a/a.go
expect "breaking change, bang" v0.3.0
sgit tag v0.3.0
commit "fix(kit): a removed option

BREAKING CHANGE: the option is gone" kit/a/a.go
expect "breaking change, footer" v0.4.0
sgit tag v0.4.0

# The commit type counts only for commits that touched importable files.
commit "feat(present): a page" services/present/main.go
commit "chore(webkit): rebuild dist" webkit/dist/app.js
expect "feat elsewhere, chore here" v0.4.1
sgit tag v0.4.1
commit "fix(deps): bump a module" go.mod go.sum
expect "go.mod" v0.4.2

# Versions sort by number: v0.10.0 is above v0.9.0.
sgit tag v0.9.0
sgit tag v0.10.0
commit "fix(webkit): a theme" webkit/themes.go
expect "numeric order" v0.10.1

# A change that was taken back leaves nothing to tag.
sgit tag v0.10.1
commit "fix(kit): a fix" kit/b/b.go
sgit revert --no-edit HEAD > /dev/null
expect "change and revert" ""

# The next tag already cut by hand on a branch needs a person.
sgit checkout -q -b side
commit "chore: a commit main never gets" side.txt
sgit tag v0.10.2
sgit checkout -q main
commit "fix(kit): another fix" kit/a/a.go
expect_error "next tag exists elsewhere"

echo "module-tag-test: ok"
