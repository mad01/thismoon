#!/bin/bash
# Lands a release's upgrade note changes as a docs: PR that merges itself: it
# fills the released versions into the notes, rebuilds docs/UPGRADING.md,
# opens or updates the PR on BRANCH, and turns on auto-merge. The release
# workflow's upgrade-notes job runs it from the repo root, on a checkout with
# full history and a git identity set.
#
#   TAGS='{"services/events":"events/v2.21.0"}' BRANCH=docs/upgrade-notes-fill \
#     TITLE='docs: ...' SLUG=<app slug> GITHUB_REPOSITORY=<owner>/<repo> \
#     .github/scripts/notes-fill-pr.sh
#
# The release commit is the one the tags in TAGS point at, not the commit that
# started the run: the workflow's concurrency group can drop that run, and a
# later run then cuts the tags. Every tag must point at the same commit.
#
# The open PR is the one on BRANCH that is not from a fork and that the App's
# bot (SLUG) opened. Its fills come along as a staged patch, and only that PR
# or one this run opens gets auto-merge. The page is rebuilt on every run, so
# a note that is never filled ("main only") still reaches it. A run that
# changes neither the notes nor the page opens no PR, and closes the bot's
# open one. Bash 3.2 compatible.
set -euo pipefail

: "${TAGS:?TAGS must hold the plan job map of released path to tag}"
: "${BRANCH:?BRANCH must name the branch the PR comes from}"
: "${TITLE:?TITLE must hold the commit and PR title}"
: "${SLUG:?SLUG must name the GitHub App whose bot opens the PR}"
: "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repo as owner/repo}"
NOTES_DIR=docs/upgrade-notes
PAGE=docs/UPGRADING.md
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# own_pr: the number of the open PR on BRANCH that the App's bot opened from
# this repo, or nothing. gh names an App's bot "app/<slug>". A fork PR can use
# the same branch name, so the branch alone proves nothing. An open PR from
# this repo's BRANCH that someone else opened fails the run before any write:
# the push would overwrite that PR's branch, and GitHub allows one open PR
# for each head branch.
own_pr() {
  local prs foreign
  prs=$(gh pr list --repo "$GITHUB_REPOSITORY" --head "$BRANCH" --state open \
    --json number,isCrossRepository,author)
  foreign=$(jq -r --arg login "app/$SLUG" \
    'map(select(.isCrossRepository == false and .author.login != $login))[0].number // empty' <<< "$prs")
  if [ -n "$foreign" ]; then
    echo "::error::PR #$foreign comes from $BRANCH, but the App's bot did not open it; close it or move it to another branch, then re-run this job" >&2
    return 1
  fi
  jq -r --arg login "app/$SLUG" \
    'map(select(.isCrossRepository == false and .author.login == $login))[0].number // empty' <<< "$prs"
}

# release_ref <tags>: set RELEASE_REF to the commit every tag points at. A tag
# missing here is fetched from origin first.
release_ref() {
  local tag commit
  RELEASE_REF=""
  while IFS= read -r tag; do
    [ -n "$tag" ] || continue
    if ! git rev-parse --quiet --verify "refs/tags/$tag" > /dev/null &&
      ! git fetch --quiet origin "refs/tags/$tag:refs/tags/$tag"; then
      echo "::error::release tag '$tag' is not on origin" >&2
      return 1
    fi
    commit=$(git rev-list -n 1 "refs/tags/$tag")
    if [ -z "$RELEASE_REF" ]; then
      RELEASE_REF=$commit
    elif [ "$commit" != "$RELEASE_REF" ]; then
      echo "::error::the release tags point at different commits: $tag is at $commit, not $RELEASE_REF" >&2
      return 1
    fi
  done <<< "$1"
  if [ -z "$RELEASE_REF" ]; then
    echo "::error::TAGS holds no release tag" >&2
    return 1
  fi
}

# apply_open_pr <pr> <head>: stage the note changes the open PR holds at the
# commit <head>.
apply_open_pr() {
  if git diff --quiet "origin/main...$2" -- "$NOTES_DIR"; then
    return 0
  fi
  if ! git diff --binary "origin/main...$2" -- "$NOTES_DIR" | git apply --3way; then
    echo "::error::the fills of open PR #$1 conflict with main; resolve them on $BRANCH, then re-run this job" >&2
    return 1
  fi
}

# All work runs from main, so bash has read the whole script before git
# switch rewrites the checkout.
main() {
  local tags pr head=""
  tags=$(jq -r 'to_entries[].value' <<< "$TAGS")
  release_ref "$tags"
  echo "release commit: $RELEASE_REF"
  pr=$(own_pr)

  # The branch starts from main as it is now, so the PR stays one commit on
  # main and a re-run after it merged finds nothing left to land.
  git switch --quiet -C "$BRANCH" origin/main
  if [ -n "$pr" ]; then
    git fetch --quiet origin "$BRANCH"
    head=$(git rev-parse FETCH_HEAD)
    apply_open_pr "$pr" "$head"
  fi
  RELEASE_REF="$RELEASE_REF" "$here/notes-fill-released.sh"
  make notes-generate
  git add -A -- "$NOTES_DIR" "$PAGE"

  if git diff --cached --quiet origin/main -- "$NOTES_DIR" "$PAGE"; then
    echo "the notes and the page match main; nothing to land"
    # Main got there another way, by hand for one; the open PR is now stale.
    if [ -n "$pr" ]; then
      gh pr close "$pr" --repo "$GITHUB_REPOSITORY" \
        --comment "Main already holds these notes and this page."
    fi
    return 0
  fi
  if [ -n "$head" ] && git diff --cached --quiet "$head" -- "$NOTES_DIR" "$PAGE"; then
    echo "open PR #$pr already holds these notes and this page"
  else
    git commit --quiet -m "$TITLE"
    # The branch belongs to this job and is rebuilt on main every run.
    git push --quiet --force origin "$BRANCH"
    # The open PR may have merged since the first lookup; then open a new one.
    pr=$(own_pr)
  fi
  if [ -z "$pr" ]; then
    pr=$(gh pr create --repo "$GITHUB_REPOSITORY" --base main --head "$BRANCH" \
      --title "$TITLE" \
      --body "Fills the versions a release cut into the upgrade notes and rebuilds docs/UPGRADING.md from the notes. Opened by the release workflow (${RUN_URL:-no run URL}); it merges itself once ci-ok passes.")
  fi
  # A PR that merges between the lookup and this call fails it; a re-run
  # then opens a new PR.
  gh pr merge "$pr" --auto --squash --repo "$GITHUB_REPOSITORY"
}

main
