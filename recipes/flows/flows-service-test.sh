#!/bin/bash
# Runs the flows registration hook from recipe.toml against a scratch HOME
# with a stand-in t-man that records its argv and registers nothing. With no
# ~/.config/flows/unsandboxed the program must be srt-run with the flows
# settings; with the file it must be flows itself; both keep the same name,
# PATH, ledger and serve flags. Bash 3.2 compatible.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
RECIPE="$ROOT/recipes/flows/recipe.toml"

scratch=$(mktemp -d "${TMPDIR:-/tmp}/flows-service-test.XXXXXX")
trap 'rm -r "$scratch"' EXIT

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

# The hook is one TOML basic string on the line after `commands = [` in
# [hooks.builds.flows_service]; its only escapes are \".
hook=$(awk '
  /^\[hooks\.builds\.flows_service\]/ { in_hook = 1; next }
  /^\[/ { in_hook = 0 }
  in_hook && /^commands = \[/ { getline; print; exit }
' "$RECIPE" | sed -e 's/^ *"//' -e 's/",$//' -e 's/\\"/"/g')
case $hook in
  'if command -v t-man >/dev/null;'*) ;;
  *) fail "could not read the flows_service command from recipe.toml: $hook" ;;
esac

# A stand-in t-man that records one argument per line.
mkdir -p "$scratch/stub"
cat > "$scratch/stub/t-man" << 'STANDIN'
#!/bin/sh
printf '%s\n' "$@" > "$HOME/t-man.args"
STANDIN
chmod +x "$scratch/stub/t-man"

# run_hook <home> <path>: run the hook the way ralph does, under /bin/sh with
# a clean environment. Prints its stdout.
run_hook() {
  env -i HOME="$1" PATH="$2" /bin/sh -c "$hook"
}

# expect_args <home> <program...>: the recorded argv is the fixed flags, then
# --, then the program words, then the serve command.
expect_args() {
  local home=$1 want got
  shift
  want=$(printf '%s\n' add --name flows \
    --path "$home/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" \
    --extra-log "sandbox=$home/.local/share/speak/logs/sandbox-denials.log" \
    -- "$@" serve --port 7434 \
    --state-dir "$home/.local/state/flows" --config "$home/.config/flows")
  got=$(cat "$home/t-man.args")
  [ "$got" = "$want" ] || fail "t-man got:
$got
want:
$want"
}

home="$scratch/home"
mkdir -p "$home"
# Inside srt, env puts serve's PATH back in place of the one srt-run builds.
sandboxed=("$home/code/bin/srt-run" "$home/.config/srt/flows.json" /usr/bin/env
  "PATH=$home/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
  "$home/code/bin/flows")

# Default: serve runs under srt-run with the flows settings.
out=$(run_hook "$home" "$scratch/stub:/usr/bin:/bin")
[ -z "$out" ] || fail "sandboxed registration printed: $out"
expect_args "$home" "${sandboxed[@]}"

# The marker turns the sandbox off and says so.
mkdir -p "$home/.config/flows"
: > "$home/.config/flows/unsandboxed"
out=$(run_hook "$home" "$scratch/stub:/usr/bin:/bin")
case $out in
  *'outside the sandbox'*) ;;
  *) fail "unsandboxed registration did not say so: $out" ;;
esac
expect_args "$home" "$home/code/bin/flows"
! grep -q srt-run "$home/t-man.args" || fail "unsandboxed registration still names srt-run"

# Removing the marker turns the sandbox back on.
rm "$home/.config/flows/unsandboxed"
run_hook "$home" "$scratch/stub:/usr/bin:/bin" > /dev/null
expect_args "$home" "${sandboxed[@]}"

# Without t-man the hook registers nothing, says how, and succeeds.
rm "$home/t-man.args"
out=$(run_hook "$home" "/usr/bin:/bin")
case $out in
  'flows: skip service'*) ;;
  *) fail "no-t-man run printed: $out" ;;
esac
[ ! -e "$home/t-man.args" ] || fail "no-t-man run called t-man"

printf 'PASS: flows registration with and without the sandbox\n'
