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
  \`events doctor\` passes.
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
sample_note "$repo" sample-events events "events unreleased"
sample_note "$repo" sample-present present "present unreleased"
sample_note "$repo" sample-both "events, present" "events unreleased, present unreleased"
sgit -C "$repo" init -q -b main
sgit -C "$repo" add -A
sgit -C "$repo" commit -q -m base
sgit -C "$repo" tag release

# After the release commit: a new note for each component, and a note that
# names present only from now on.
sample_note "$repo" late-events events "events unreleased"
sample_note "$repo" late-present present "present unreleased"
sample_note "$repo" sample-events "events, present" "events unreleased, present unreleased"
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
run_case one '{"services/events":"events/v2.21.0"}'
expect_ok one
expect_since sample-events "events 2.21.0, present unreleased" one
expect_since sample-both "events 2.21.0, present unreleased" one
expect_since late-events "events unreleased" one
expect_changed "sample-both sample-events " one

# Two components released in one run: each gets its own version. sample-events
# named present only after the release, so it keeps "present unreleased".
run_case two '{"services/events":"events/v2.21.0","services/present":"present/v1.3.0"}'
expect_ok two
expect_since sample-events "events 2.21.0, present unreleased" two
expect_since sample-both "events 2.21.0, present 1.3.0" two
expect_since sample-present "present 1.3.0" two
expect_since late-events "events unreleased" two
expect_since late-present "present unreleased" two
expect_changed "sample-both sample-events sample-present " two

# A re-run after the fill landed on main finds nothing left to fill.
sgit -C "$dir" commit -q -am "fill"
run_case two '{"services/events":"events/v2.21.0","services/present":"present/v1.3.0"}'
expect_ok two
expect_changed "" "two again"

# An earlier release's fill already on main, which the release commit lacks:
# the new fill keeps it.
dir="$scratch/earlier"
sgit clone -q "$repo" "$dir"
sample_note "$dir" sample-both "events, present" "events 2.20.0, present unreleased"
sgit -C "$dir" commit -q -am "earlier fill"
run_case earlier '{"services/present":"present/v1.3.0"}'
expect_ok earlier
expect_since sample-both "events 2.20.0, present 1.3.0" earlier
expect_changed "sample-both sample-present " earlier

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
run_case bad '{"services/events":"events/v2.21.0","services/present":"present-1.3.0"}'
[ "$status" -ne 0 ] || fail "bad: exit 0, want a failure"
grep -q "present-1.3.0" "$scratch/bad.log" || fail "bad: the error does not name the tag"
expect_changed "" bad

echo "PASS: notes-fill-released"
