#!/bin/bash
# Exercises mcpb-pack.sh on every server.json in the repo, with a stand-in
# binary, so nothing is built and nothing reaches the registry. Checks the
# bundle's files, the manifest derived from server.json, and the release
# values filled into the published copy. Also holds each committed server.json
# to the registry limits a publish would fail on. Needs jq, zip, unzip and
# shasum on PATH. Bash 3.2 compatible.
#
#   bash .github/scripts/mcpb-pack-test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
SCRIPT="$here/mcpb-pack.sh"
MAX_DESCRIPTION=100

scratch=$(mktemp -d "${TMPDIR:-/tmp}/mcpb-pack-test.XXXXXX")
trap 'rm -r "$scratch"' EXIT

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

check_one() {
  local server_json=$1 component bin out bundle sha
  component=$(dirname "${server_json#"$root"/}")
  bin=$(basename "$(find "$root/$component/cmd" -mindepth 1 -maxdepth 1 -type d | head -1)")
  out="$scratch/$bin"
  mkdir -p "$out/bin"
  printf '#!/bin/sh\necho stand-in\n' > "$out/bin/$bin"

  [ "$(jq -r .name "$server_json")" = "io.github.mad01/$bin" ] \
    || fail "$component: name is not io.github.mad01/$bin"
  [ "$(jq -r .repository.subfolder "$server_json")" = "$component" ] \
    || fail "$component: repository.subfolder is not $component"
  [ "$(jq -r '.description | length' "$server_json")" -le "$MAX_DESCRIPTION" ] \
    || fail "$component: description is over $MAX_DESCRIPTION characters"
  [ "$(jq -r '.packages[0].registryType' "$server_json")" = mcpb ] \
    || fail "$component: packages[0].registryType is not mcpb"

  bash "$SCRIPT" "$server_json" "$out/bin/$bin" "$bin/v1.2.3" "$out/dist"

  bundle="$out/dist/${bin}_v1.2.3_darwin_arm64.mcpb"
  [ -f "$bundle" ] || fail "$component: no bundle at $bundle"
  mkdir "$out/unzipped"
  unzip -q "$bundle" -d "$out/unzipped"
  [ -x "$out/unzipped/server/$bin" ] || fail "$component: server/$bin is not executable in the bundle"
  jq -e --arg bin "$bin" '
    .manifest_version == "0.3" and .name == $bin and .version == "1.2.3"
    and .author.name == "mad01" and .server.type == "binary"
    and .server.entry_point == ("server/" + $bin)
    and (.server.mcp_config.command | endswith("/server/" + $bin))
    and (.server.mcp_config.args | length) > 0
    and .compatibility.platforms == ["darwin"]
  ' "$out/unzipped/manifest.json" > /dev/null || fail "$component: manifest.json is not as expected"
  [ "$(jq -r .description "$out/unzipped/manifest.json")" = "$(jq -r .description "$server_json")" ] \
    || fail "$component: manifest description differs from server.json"

  sha=$(shasum -a 256 "$bundle" | cut -d' ' -f1)
  jq -e --arg sha "$sha" --arg bin "$bin" '
    .version == "1.2.3" and .packages[0].version == "1.2.3"
    and .packages[0].fileSha256 == $sha
    and .packages[0].identifier ==
      ("https://github.com/mad01/thismoon/releases/download/mcpb-" + $bin + "-1.2.3/" + $bin + "_v1.2.3_darwin_arm64.mcpb")
  ' "$out/dist/server.json" > /dev/null || fail "$component: published server.json is not filled"
  # The registry refuses a bundle URL with more path parts than these, which
  # is what a slash in the tag adds.
  jq -e '.packages[0].identifier
    | test("^https://github\\.com/[^/]+/[^/]+/releases/download/[^/]+/[^/]+$")' \
    "$out/dist/server.json" > /dev/null \
    || fail "$component: the bundle URL is not owner/repo/releases/download/tag/file"
  [ "$(cat "$out/dist/bundle-tag")" = "mcpb-$bin-1.2.3" ] || fail "$component: bundle-tag is not mcpb-$bin-1.2.3"
  printf 'ok: %s\n' "$component"
}

count=0
for server_json in "$root"/services/*/server.json "$root"/tools/*/server.json; do
  [ -f "$server_json" ] || continue
  check_one "$server_json"
  count=$((count + 1))
done
[ "$count" -gt 0 ] || fail "no server.json found under services/ or tools/"

# A component whose CLI has an mcp subcommand ships an MCP server, so it has
# a server.json: without one its release publishes nothing to the registry.
for component in "$root"/services/*/ "$root"/tools/*/; do
  if grep -rEq --include='*.go' --exclude='*_test.go' 'Use:[[:space:]]+"mcp"' "$component"; then
    [ -f "${component}server.json" ] \
      || fail "${component#"$root"/} has an mcp subcommand and no server.json"
  fi
done
printf 'PASS: %d server.json\n' "$count"
