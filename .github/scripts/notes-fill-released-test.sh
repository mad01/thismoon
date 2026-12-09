#!/bin/bash
# Exercises notes-fill-released.sh in a scratch git repo that holds the repo's
# Makefile and docs/upgrade-notes, plus sample notes that still read
# unreleased. The tag "release" marks the commit a release is cut from; main
# then gains notes the release does not hold. Each case runs in a fresh clone,
# so the repo's own notes are never written. Needs git, jq and Go on PATH: the
# Makefile runs ralph's notes command through go run. Bash 3.2 compatible.
#
#   bash .github/scripts/notes-fill-released-test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
SCRIPT="$here/notes-fill-released.sh"

scratch=$(mktemp -d "${TMPDIR:-/tmp}/notes-fill-released-test.XXXXXX")
trap 'rm -r "$scratch"' EXIT

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

# git in a scratch repo: a fixed identity, and no hooks or signing from the
# machine's config.
sgit() {
  git -c user.name=test -c user.email=test@example.com \
    -c core.hooksPath=/dev/null -c commit.gpgsign=false "$@"
}

# sample_note <repo> <id> <components> <since>: a note in the form the repo's
# notes use.
sample_note() {
  cat > "$1/docs/upgrade-notes/$2.yaml" << NOTE
id: $2
date: 2026-12-01
components: [$3]
since: [$4]
title: a sample change for the fill test
change: |
  thismoon #1. A sample change.
run: |
  \`ralph up\`.
verify: |
  \`belt doctor\` passes.
NOTE
}

repo="$scratch/repo"
mkdir -p "$repo/docs"
cp "$root/Makefile" "$repo/"
cp -R "$root/docs/upgrade-notes" "$repo/docs/"
# A real note that still reads unreleased would be filled too and fail the
# counts below, so the copies get a version. Only the sample notes are open.
for note in "$repo"/docs/upgrade-notes/*.yaml; do
  sed '/^since:/s/ unreleased/ 0.0.0/g' "$note" > "$note.tmp"
  mv "$note.tmp" "$note"
done
sample_note "$repo" sample-belt belt "belt unreleased"
sample_note "$repo" sample-csl csl "csl unreleased"
sample_note "$repo" sample-both "belt, csl" "belt unreleased, csl unreleased"
sgit -C "$repo" init -q -b main
sgit -C "$repo" add -A
sgit -C "$repo" commit -q -m base
sgit -C "$repo" tag release

# After the release commit: a new note for each component, and a note that
# names csl only from now on.
sample_note "$repo" late-belt belt "belt unreleased"
sample_note "$repo" late-csl csl "csl unreleased"
sample_note "$repo" sample-belt "belt, csl" "belt unreleased, csl unreleased"
sgit -C "$repo" add -A
sgit -C "$repo" commit -q -m "after the release"

# run_case <name> <tags>: run the script with TAGS set in $dir, a clone of
# main. Sets $status to the script's exit code.
run_case() {
  dir="$scratch/$1"
  [ -d "$dir" ] || sgit clone -q "$repo" "$dir"
  status=0
  (cd "$dir" && TAGS="$2" RELEASE_REF=release bash "$SCRIPT") > "$scratch/$1.log" 2>&1 ||
    status=$?
}

expect_ok() {
  [ "$status" -eq 0 ] || fail "$1: exit $status: $(cat "$scratch/$1.log")"
}

expect_since() {
  local got
  got=$(grep '^since:' "$dir/docs/upgrade-notes/$1.yaml")
  [ "$got" = "since: [$2]" ] || fail "$3: $1 has '$got', want 'since: [$2]'"
}

# expect_changed <ids> <case>: exactly these notes differ from main, and no
# file was added or removed.
expect_changed() {
  local got
  got=$(git -C "$dir" status --porcelain --untracked-files=all |
    sed 's|^ M docs/upgrade-notes/\(.*\)\.yaml$|\1|' | sort | tr '\n' ' ')
  [ "$got" = "$1" ] || fail "$2: changed notes are '$got', want '$1'"
}

# One component released: the notes the release holds are filled. The other
# component stays unreleased, also inside a note that names both, and so do
# the notes added after the release commit.
run_case one '{"tools/belt":"belt/v2.21.0"}'
expect_ok one
expect_since sample-belt "belt 2.21.0, csl unreleased" one
expect_since sample-both "belt 2.21.0, csl unreleased" one
expect_since late-belt "belt unreleased" one
expect_changed "sample-belt sample-both " one

# Two components released in one run: each gets its own version. sample-belt
# named csl only after the release, so it keeps "csl unreleased".
run_case two '{"tools/belt":"belt/v2.21.0","services/csl":"csl/v1.3.0"}'
expect_ok two
expect_since sample-belt "belt 2.21.0, csl unreleased" two
expect_since sample-both "belt 2.21.0, csl 1.3.0" two
expect_since sample-csl "csl 1.3.0" two
expect_since late-belt "belt unreleased" two
expect_since late-csl "csl unreleased" two
expect_changed "sample-belt sample-both sample-csl " two

# A re-run after the fill landed on main finds nothing left to fill.
sgit -C "$dir" commit -q -am "fill"
run_case two '{"tools/belt":"belt/v2.21.0","services/csl":"csl/v1.3.0"}'
expect_ok two
expect_changed "" "two again"

# An earlier release's fill already on main, which the release commit lacks:
# the new fill keeps it.
dir="$scratch/earlier"
sgit clone -q "$repo" "$dir"
sample_note "$dir" sample-both "belt, csl" "belt 2.20.0, csl unreleased"
sgit -C "$dir" commit -q -am "earlier fill"
run_case earlier '{"services/csl":"csl/v1.3.0"}'
expect_ok earlier
expect_since sample-both "belt 2.20.0, csl 1.3.0" earlier
expect_changed "sample-both sample-csl " earlier

# A component no note names: a clean no-op.
run_case none '{"tools/opener":"opener/v0.4.0"}'
expect_ok none
expect_changed "" none

# No tags at all: nothing runs.
run_case empty '{}'
expect_ok empty
expect_changed "" empty

# A tag not in the form name/vX.Y.Z fails before any note is written, also
# when a good tag comes first.
run_case bad '{"tools/belt":"belt/v2.21.0","services/csl":"csl-1.3.0"}'
[ "$status" -ne 0 ] || fail "bad: exit 0, want a failure"
grep -q "csl-1.3.0" "$scratch/bad.log" || fail "bad: the error does not name the tag"
expect_changed "" bad

echo "PASS: notes-fill-released"
