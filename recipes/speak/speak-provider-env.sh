#!/bin/sh
# Sourced (not run) by speak-env.sh and speak-serve.sh.
#
# speak reads provider keys only from the environment. So ask speak which
# variables the active provider reads (`speak config env`: names only,
# nothing for the local engine) and pull exactly those from the secrets file;
# recipes/lib/provider-env.sh says why. Sets SPEAK_BIN for the caller's exec.
#
# The provider is resolved from the environment and the config file, so pick
# it with SPEAK_PROVIDER or the file's provider line, not a --provider flag
# after the subcommand: the env query below would not see the flag.
SPEAK_BIN="${SPEAK_BIN:-$HOME/code/bin/speak}"

# $0 is the launcher that sourced this file, which sits beside it.
# shellcheck source=../lib/provider-env.sh
. "$(dirname "$(realpath "$0")")/../lib/provider-env.sh"
# speak prints one variable name per line: the split is the point.
# shellcheck disable=SC2046
export_provider_env $("$SPEAK_BIN" config env 2> /dev/null || true)
