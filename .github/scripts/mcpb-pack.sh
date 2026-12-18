#!/bin/bash
# Packs one component's MCP server for the MCP registry. The component's
# server.json is the one source: the bundle manifest is derived from it, and
# the copy written to the out directory carries the release's version, bundle
# URL and bundle hash, which the committed file leaves as zeros.
#
# Writes three files to <out-dir>:
#   <bin>_<version>_darwin_arm64.mcpb   a zip of manifest.json and server/<bin>
#   server.json                         the manifest to publish
#   bundle-tag                          the tag of the release that holds the bundle
#
# The bundle gets a release of its own, tagged mcpb-<bin>-<X.Y.Z>. The
# registry takes a bundle URL only in the form
# /owner/repo/releases/download/<tag>/<file> with no slash in the tag, and a
# component's own tag is <component>/vX.Y.Z.
#
#   mcpb-pack.sh <server.json> <binary> <tag> <out-dir>
#
# <tag> is the release tag, such as clipboard/v0.2.1. Needs jq, zip and shasum
# on PATH. Bash 3.2 compatible.
set -euo pipefail

REPO_URL=https://github.com/mad01/thismoon
MANIFEST_VERSION=0.3

if [ "$#" -ne 4 ]; then
  echo "usage: mcpb-pack.sh <server.json> <binary> <tag> <out-dir>" >&2
  exit 2
fi
server_json=$1
binary=$2
tag=$3
out=$4

bin=$(basename "$binary")
version=${tag##*/}
semver=${version#v}
bundle="${bin}_${version}_darwin_arm64.mcpb"
bundle_tag="mcpb-${bin}-${semver}"

stage=$(mktemp -d "${TMPDIR:-/tmp}/mcpb-pack.XXXXXX")
trap 'rm -r "$stage"' EXIT

mkdir -p "$stage/server" "$out"
cp "$binary" "$stage/server/$bin"
chmod 0755 "$stage/server/$bin"

# shellcheck disable=SC2016 # ${__dirname} is for the client to expand, not the shell
jq --arg bin "$bin" --arg version "$semver" --arg manifest "$MANIFEST_VERSION" '{
  manifest_version: $manifest,
  name: $bin,
  version: $version,
  description: .description,
  author: {name: "mad01"},
  server: {
    type: "binary",
    entry_point: ("server/" + $bin),
    mcp_config: {
      command: ("${__dirname}/server/" + $bin),
      args: [.packages[0].packageArguments[]? | select(.type == "positional") | .value],
      env: {}
    }
  },
  compatibility: {platforms: ["darwin"]}
}' "$server_json" > "$stage/manifest.json"

out_abs=$(cd "$out" && pwd)
(cd "$stage" && zip -q -r -X "$out_abs/$bundle" manifest.json server)

sha=$(shasum -a 256 "$out_abs/$bundle" | cut -d' ' -f1)
jq --arg version "$semver" --arg sha "$sha" \
  --arg url "$REPO_URL/releases/download/$bundle_tag/$bundle" '
  .version = $version
  | .packages[0].version = $version
  | .packages[0].identifier = $url
  | .packages[0].fileSha256 = $sha
' "$server_json" > "$out_abs/server.json"
printf '%s\n' "$bundle_tag" > "$out_abs/bundle-tag"
