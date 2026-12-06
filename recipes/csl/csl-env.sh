#!/bin/sh
# csl-env.sh: run csl with the provider variables the csl_ask worker reads.
#
#   csl-env.sh mcp                     (an MCP client's csl server)
#
# csl_ask hands its corpus to a hosted model through kit/llm, which picks the
# provider from the environment. So pull exactly the variables kit/llm reads
# (llm.ProviderEnv) from the secrets file, export them, and exec csl;
# recipes/lib/provider-env.sh says why. The claude CLI backend reads none of
# them: it needs only claude on PATH. A test in services/csl keeps the list
# below in step with llm.ProviderEnv.
set -eu

# shellcheck source=../lib/provider-env.sh
. "$(dirname "$(realpath "$0")")/../lib/provider-env.sh"
export_provider_env LITELLM_BASE_URL LITELLM_API_KEY OPENROUTER_API_KEY

exec "${CSL_BIN:-$HOME/code/bin/csl}" "$@"
