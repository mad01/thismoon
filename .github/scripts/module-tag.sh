#!/bin/bash
# Prints the module tag that is due at a commit, or nothing when none is. The
# module tag, vX.Y.Z with no prefix, is the version of the Go module
# github.com/mad01/thismoon for the repos that import its packages
# (docs/adr/0065). Run it in a checkout with every tag fetched.
#
#   .github/scripts/module-tag.sh                 # the tag due at HEAD
#   .github/scripts/module-tag.sh <commit>        # the tag due at that commit
#   ALLOW_FIRST=1 .github/scripts/module-tag.sh   # also the first tag
#
# It writes no tag: the module-tag workflow cuts what this prints. The
# reason for the answer goes to stderr.
#
# A tag is due when a file another module compiles differs between the last
# module tag and the commit. A feat commit or a breaking change among the
# commits that touched those files moves the minor version, anything else the
# patch version. The major version never moves here. With no module tag yet,
# the first one is printed only under ALLOW_FIRST=1, so a person starts the
# line.
#
# Only a tag on the commit's own history counts, and a module tag on the
# commit or on a later one means there is nothing to do, so a late or repeated
# run is safe. A tag in another form (present/v1.2.3, mcpb-deps-1.0.0) is not
# a module tag. Bash 3.2 compatible.
set -euo pipefail

FIRST_TAG=v0.1.0
at=$(git rev-parse --verify "${1:-HEAD}^{commit}")

# What another module compiles when it imports this one: the shared packages
# without their tests and docs, webkit's Go files and the dist/ it embeds, and
# go.mod, which every importer reads. go.sum is left out: only the importer's
# own go.sum counts.
IMPORTABLE=(
  kit
  buildinfo
  'webkit/*.go'
  webkit/dist
  go.mod
  ':(exclude)*_test.go'
  ':(exclude)*.md'
)

note() {
  echo "module-tag: $*" >&2
}

# highest: the highest vX.Y.Z of the tag names on stdin, or nothing.
highest() {
  { grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' || true; } |
    sed 's/^v//' | sort -t. -k1,1n -k2,2n -k3,3n | tail -1 | sed 's/^/v/'
}

if [ -z "$(git tag --list 'v[0-9]*' | highest)" ]; then
  if [ "${ALLOW_FIRST:-}" = 1 ]; then
    note "no module tag yet: the first is $FIRST_TAG"
    echo "$FIRST_TAG"
  else
    note "no module tag yet: a manual run of the workflow cuts $FIRST_TAG"
  fi
  exit 0
fi

ahead=$(git tag --contains "$at" --list 'v[0-9]*' | highest)
if [ -n "$ahead" ]; then
  note "$ahead is on this commit or a later one: nothing to tag"
  exit 0
fi

last=$(git tag --merged "$at" --list 'v[0-9]*' | highest)
if [ -z "$last" ]; then
  echo "::error::module tags exist, but none is on the history of $at" >&2
  exit 1
fi

if [ -z "$(git diff --name-only "$last" "$at" -- "${IMPORTABLE[@]}")" ]; then
  note "no importable file differs from $last: nothing to tag"
  exit 0
fi

IFS=. read -r major minor patch <<< "${last#v}"
minor_bump='^(feat(\([^)]*\))?:|[a-z]+(\([^)]*\))?!:|BREAKING[ -]CHANGE:)'
# Read into a variable first: grep -q on a pipe can end git log early, and
# pipefail would then report a match as a failure.
messages=$(git log --format='%s%n%b' "$last..$at" -- "${IMPORTABLE[@]}")
if grep -qE "$minor_bump" <<< "$messages"; then
  next="v${major}.$((minor + 1)).0"
else
  next="v${major}.${minor}.$((patch + 1))"
fi

# A tag by that name off this history (a hand-cut one on a branch) needs a
# person: the workflow would fail on it anyway, with a worse message.
if git rev-parse --quiet --verify "refs/tags/$next" > /dev/null; then
  echo "::error::$next follows $last, but a tag by that name exists elsewhere" >&2
  exit 1
fi

note "importable files differ from $last: the next is $next"
echo "$next"
