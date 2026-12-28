#!/bin/bash
# Writes the versions a release cut into the upgrade notes: in every note the
# release holds whose since list reads "<component> unreleased", that item
# becomes "<component> X.Y.Z". Run it from the repo root, on the tree the
# filled notes should land on (main as it is now).
#
#   TAGS='{"services/events":"events/v2.21.0"}' RELEASE_REF=<sha> \
#     .github/scripts/notes-fill-released.sh
#
# TAGS is the plan job's map of released path to tag; each tag names its
# component and version. RELEASE_REF is the commit the release was cut from.
# A note holds the release when it already read "<component> unreleased" at
# RELEASE_REF. A note merged later, or one that named the component later,
# keeps "unreleased" for the next release, even though main has it now.
#
# Each fill runs the Makefile's notes-fill target. A tag whose component no
# note names changes nothing. A tag that is not in the form name/vX.Y.Z fails
# the run before any note is written. Bash 3.2 compatible.
set -euo pipefail

: "${TAGS:?TAGS must hold the plan job map of released path to tag}"
: "${RELEASE_REF:?RELEASE_REF must name the commit the release was cut from}"
NOTES_DIR=${NOTES_DIR:-docs/upgrade-notes}

tags=$(jq -r 'to_entries[].value' <<< "$TAGS")

# Check every tag before the first fill, so a bad tag leaves the notes alone.
components=()
versions=()
while IFS= read -r tag; do
  [ -n "$tag" ] || continue
  if [[ ! "$tag" =~ ^([A-Za-z0-9._-]+)/v([0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
    echo "::error::release tag '$tag' is not in the form name/vX.Y.Z" >&2
    exit 1
  fi
  components+=("${BASH_REMATCH[1]}")
  versions+=("${BASH_REMATCH[2]}")
done <<< "$tags"

if [ "${#components[@]}" -eq 0 ]; then
  echo "no release tags in TAGS; nothing to fill"
  exit 0
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/notes-fill-released.XXXXXX")
trap 'rm -r "$work"' EXIT

# The notes as they were at the release commit.
mkdir "$work/release"
git archive "$RELEASE_REF" "$NOTES_DIR" | tar -x -C "$work/release"

# changed_notes <before> <after>: the name of each note file that differs.
changed_notes() {
  { diff -rq "$1" "$2" || [ $? -eq 1 ]; } |
    sed -n 's|^Files .*/\([^/]*\) and .* differ$|\1|p'
}

# fill <component> <version>: fill the notes the release holds, and only
# those.
fill() {
  local at_release="$work/$1-release" now="$work/$1-now" held name
  cp -R "$work/release/$NOTES_DIR" "$at_release"
  make notes-fill NOTES_DIR="$at_release" COMPONENT="$1" VERSION="$2"
  held=$(changed_notes "$work/release/$NOTES_DIR" "$at_release")
  if [ -z "$held" ]; then
    echo "$1 $2: no note read '$1 unreleased' at the release commit"
    return
  fi

  cp -R "$NOTES_DIR" "$now"
  make notes-fill NOTES_DIR="$NOTES_DIR" COMPONENT="$1" VERSION="$2"
  changed_notes "$now" "$NOTES_DIR" | while IFS= read -r name; do
    if ! grep -qxF "$name" <<< "$held"; then
      cp "$now/$name" "$NOTES_DIR/$name"
      echo "$1 $2: $name keeps '$1 unreleased', added after the release commit"
    fi
  done
}

for i in "${!components[@]}"; do
  fill "${components[$i]}" "${versions[$i]}"
done
