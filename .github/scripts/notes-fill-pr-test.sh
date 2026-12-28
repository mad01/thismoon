#!/bin/bash
# Exercises notes-fill-pr.sh: the open PR lookup, the release commit read from
# the tags, the page rebuild and the re-run. A scratch "origin" repo holds the
# repo's Makefile, docs/upgrade-notes and docs/UPGRADING.md, plus sample notes.
# Each case runs the script in a clone of it, with a fake gh on PATH that
# answers pr list from a file and logs every call, so nothing reaches GitHub.
# Needs git, jq and Go on PATH: the Makefile runs ralph's notes command through
# go run. Bash 3.2 compatible.
#
#   bash .github/scripts/notes-fill-pr-test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
SCRIPT="$here/notes-fill-pr.sh"
BRANCH=docs/upgrade-notes-fill
OWN='"isCrossRepository":false,"author":{"is_bot":true,"login":"app/test-app"}'

scratch=$(mktemp -d "${TMPDIR:-/tmp}/notes-fill-pr-test.XXXXXX")
trap 'rm -r "$scratch"' EXIT

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

# sgit: git with a fixed identity, and no hooks or signing from the machine's
# config.
sgit() {
  git -c user.name=test -c user.email=test@example.com \
    -c core.hooksPath=/dev/null -c commit.gpgsign=false "$@"
}

# sample_note <repo> <id> <since>: an events note in the form the repo's notes use.
sample_note() {
  cat > "$1/docs/upgrade-notes/$2.yaml" << NOTE
id: $2
date: 2026-12-01
components: [events]
since: [$3]
title: a sample change for the fill PR test
change: |
  thismoon #1. A sample change.
run: |
  \`ralph up\`.
verify: |
  \`events doctor\` passes.
NOTE
}

# The fake gh: "pr list" prints list.<n> for the n-th call, or list; "pr
# create" prints a PR URL; every call is logged.
mkdir "$scratch/bin"
cat > "$scratch/bin/gh" << 'GH'
#!/bin/bash
set -euo pipefail
echo "$*" >> "$FAKE_GH/log"
case "$1 $2" in
  "pr list")
    n=$(grep -c '^pr list' "$FAKE_GH/log")
    if [ -f "$FAKE_GH/list.$n" ]; then cat "$FAKE_GH/list.$n"; else cat "$FAKE_GH/list"; fi
    ;;
  "pr create") echo "https://github.com/o/r/pull/99" ;;
  "pr merge" | "pr close") ;;
  *) echo "fake gh: unexpected call: $*" >&2; exit 1 ;;
esac
GH
chmod +x "$scratch/bin/gh"

# The release commit holds sample-events; main then gains late-events. The tags
# of the release point at the release commit, present/v1.3.0 at main.
origin="$scratch/origin"
mkdir -p "$origin/docs"
cp "$root/Makefile" "$origin/"
cp -R "$root/docs/upgrade-notes" "$origin/docs/"
cp "$root/docs/UPGRADING.md" "$origin/docs/"
sample_note "$origin" sample-events "events unreleased"
sgit -C "$origin" init -q -b main
sgit -C "$origin" config core.hooksPath /dev/null
sgit -C "$origin" add -A
sgit -C "$origin" commit -q -m release
sgit -C "$origin" tag events/v2.21.0
sgit -C "$origin" tag opener/v0.4.0
sample_note "$origin" late-events "events unreleased"
sgit -C "$origin" add -A
sgit -C "$origin" commit -q -m "after the release"
sgit -C "$origin" tag present/v1.3.0

calls=0

# setup <name> <pr list json>: $dir is a clone of origin (kept when the case
# name repeats) and $gh the fake gh's folder, with pr list answering the json.
setup() {
  dir="$scratch/$1"
  if [ ! -d "$dir" ]; then
    sgit clone -q "$origin" "$dir"
    git -C "$dir" config user.name test
    git -C "$dir" config user.email test@example.com
    git -C "$dir" config core.hooksPath /dev/null
    git -C "$dir" config commit.gpgsign false
  fi
  calls=$((calls + 1))
  gh="$scratch/gh-$1-$calls"
  mkdir "$gh"
  : > "$gh/log"
  printf '%s\n' "$2" > "$gh/list"
}

# run_case <name> <tags>: run the script in $dir. RELEASE_REF names main, to
# show the script reads the release commit from the tags instead. Sets
# $status to the script's exit code.
run_case() {
  status=0
  (cd "$dir" && PATH="$scratch/bin:$PATH" FAKE_GH="$gh" TAGS="$2" \
    BRANCH="$BRANCH" TITLE="docs: test" SLUG=test-app GITHUB_REPOSITORY=o/r \
    RELEASE_REF=main bash "$SCRIPT") > "$scratch/$1.log" 2>&1 || status=$?
}

expect_ok() {
  [ "$status" -eq 0 ] || fail "$1: exit $status: $(cat "$scratch/$1.log")"
}

# expect_gh <case> <yes|no> <call>: the fake gh got the call, or did not.
expect_gh() {
  if grep -qF -- "$3" "$gh/log"; then
    [ "$2" = yes ] || fail "$1: gh got '$3', want no such call; log: $(cat "$gh/log")"
  else
    [ "$2" = no ] || fail "$1: gh did not get '$3'; log: $(cat "$gh/log")"
  fi
}

# expect_since <case> <id> <since>: the note on origin's BRANCH reads this.
expect_since() {
  local got
  got=$(git -C "$origin" show "$BRANCH:docs/upgrade-notes/$2.yaml" | grep '^since:')
  [ "$got" = "since: [$3]" ] || fail "$1: $2 has '$got', want 'since: [$3]'"
}

branch_head() {
  git -C "$origin" rev-parse --quiet --verify "refs/heads/$BRANCH" || true
}

# A PR by someone else from this repo's branch: the run fails before any
# write and names the PR, since the push would overwrite that PR's branch.
# The branch exists on origin from here on, as it would with such a PR open.
sgit -C "$origin" branch "$BRANCH" main
before=$(branch_head)
setup foreign "[{\"number\":8,\"isCrossRepository\":false,\"author\":{\"is_bot\":false,\"login\":\"someone\"}}]"
run_case foreign '{"services/events":"events/v2.21.0"}'
[ "$status" -ne 0 ] || fail "foreign: exit 0, want a failure"
grep -q "PR #8" "$scratch/foreign.log" || fail "foreign: the error does not name the PR"
[ "$(branch_head)" = "$before" ] || fail "foreign: the branch was pushed"
expect_gh foreign no "pr create"
expect_gh foreign no "pr merge"
[ -z "$(git -C "$dir" status --porcelain)" ] || fail "foreign: the clone was changed"

# A fork PR uses the branch name: it is ignored, and the PR this run opens is
# the one that gets auto-merge. The tag is not in the clone, so the script
# fetches it. The release commit comes from the tag: late-events was merged
# after it and stays unreleased.
setup first "[{\"number\":7,\"isCrossRepository\":true,\"author\":{\"is_bot\":true,\"login\":\"app/test-app\"}}]"
git -C "$dir" tag -d events/v2.21.0 > /dev/null
run_case first '{"services/events":"events/v2.21.0"}'
expect_ok first
expect_since first sample-events "events 2.21.0"
expect_since first late-events "events unreleased"
expect_gh first yes "pr create"
expect_gh first yes "pr merge https://github.com/o/r/pull/99 --auto --squash"
expect_gh first no "pr merge 7"
git -C "$origin" diff --quiet main "$BRANCH" -- docs/UPGRADING.md &&
  fail "first: the page was not rebuilt"

# A re-run with our PR open and nothing new: no push, no new PR, and the open
# PR still gets auto-merge, in case the first run failed before that call.
before=$(branch_head)
setup first "[{\"number\":42,$OWN}]"
run_case first '{"services/events":"events/v2.21.0"}'
expect_ok first
[ "$(branch_head)" = "$before" ] || fail "re-run: the branch was pushed again"
expect_gh re-run no "pr create"
expect_gh re-run yes "pr merge 42 --auto --squash"

# A release that fills nothing, while main's page misses notes: the PR
# rebuilds the page alone.
setup stale "[]"
run_case stale '{"tools/opener":"opener/v0.4.0"}'
expect_ok stale
changed=$(git -C "$origin" diff --name-only main "$BRANCH" | tr '\n' ' ')
[ "$changed" = "docs/UPGRADING.md " ] || fail "stale: the PR changes '$changed', want the page alone"
expect_gh stale yes "pr create"
expect_gh stale yes "pr merge https://github.com/o/r/pull/99 --auto --squash"

# That PR merged: the same release again changes neither the notes nor the
# page, so no PR opens.
sgit -C "$origin" merge -q --ff-only "$BRANCH"
before=$(branch_head)
setup current "[]"
run_case current '{"tools/opener":"opener/v0.4.0"}'
expect_ok current
[ "$(branch_head)" = "$before" ] || fail "current: the branch was pushed"
expect_gh current no "pr create"
expect_gh current no "pr merge"

# Main already holds the notes and the page while our PR is still open, as
# after a fill landed by hand: the stale PR is closed, not merged.
setup closed "[{\"number\":42,$OWN}]"
run_case closed '{"tools/opener":"opener/v0.4.0"}'
expect_ok closed
[ "$(branch_head)" = "$before" ] || fail "closed: the branch was pushed"
expect_gh closed yes "pr close 42"
expect_gh closed no "pr merge"

# Our PR merges after the first lookup: the push recreates the branch, the
# second lookup finds no open PR, and a new one opens.
setup race "[{\"number\":42,$OWN}]"
printf '[]\n' > "$gh/list.2"
run_case race '{"services/events":"events/v2.21.0"}'
expect_ok race
expect_since race sample-events "events 2.21.0"
expect_gh race yes "pr create"
expect_gh race yes "pr merge https://github.com/o/r/pull/99 --auto --squash"
expect_gh race no "pr merge 42"

# Tags at different commits, or a tag origin lacks: fail before any note is
# written or gh is called.
setup split "[]"
run_case split '{"services/events":"events/v2.21.0","services/present":"present/v1.3.0"}'
[ "$status" -ne 0 ] || fail "split: exit 0, want a failure"
grep -q "different commits" "$scratch/split.log" || fail "split: the error does not say why"
setup missing "[]"
run_case missing '{"services/events":"events/v9.9.9"}'
[ "$status" -ne 0 ] || fail "missing: exit 0, want a failure"
grep -q "events/v9.9.9" "$scratch/missing.log" || fail "missing: the error does not name the tag"
expect_gh missing no "pr"
[ -z "$(git -C "$dir" status --porcelain)" ] || fail "missing: the clone was changed"

echo "PASS: notes-fill-pr"
