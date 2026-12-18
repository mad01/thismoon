#!/bin/bash
# Writes llms-full.txt: every doc llms.txt links as a file in this repo, whole
# and in the order of llms.txt, so an agent reads the docs in one fetch.
# llms.txt is the one list; this script adds no file of its own.
#
# Left out: a link to a folder, and the two docs in SKIP.
# docs/UPGRADING.md is rebuilt by a pull request the release opens, which
# would leave this file stale on main. tools/suspenders/README.md shows
# example keys that the secret scan allows in that one file only.
#
#   bash .github/scripts/llms-full.sh    (or: make llms-full)
#
# Bash 3.2 compatible.
set -euo pipefail

RAW=https://raw.githubusercontent.com/mad01/thismoon/main
SKIP=(docs/UPGRADING.md tools/suspenders/README.md)
OUT=llms-full.txt

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"

paths=$(grep '^- \[' llms.txt | grep -o "](${RAW}/[^)]*)" | sed "s|^](${RAW}/||; s|)\$||" | grep -vxF "$(printf '%s\n' "${SKIP[@]}")")

# shellcheck disable=SC2016 # the backticks are markdown, not a command
{
  printf '# thismoon: full docs\n\n'
  printf '> Every doc that [llms.txt](%s/llms.txt) links, whole and in one file.' "$RAW"
  printf ' Written by `make llms-full`; edit the source doc, not this file.\n\n'
  printf 'Each doc sits in a `<document>` element that names its path in the repo.'
  printf ' Not in this file: the architecture decision records under docs/adr, %s and %s.\n' "${SKIP[@]}"
  for path in $paths; do
    [ -f "$path" ] || { echo "llms-full: llms.txt links $path, which is not a file" >&2; exit 1; }
    printf '\n<document path="%s">\n' "$path"
    cat "$path"
    # A doc that ends without a newline must not run into the closing tag.
    [ -z "$(tail -c 1 "$path")" ] || printf '\n'
    printf '</document>\n'
  done
} > "$OUT.tmp"
mv "$OUT.tmp" "$OUT"
