#!/bin/bash
# Runs the flows hooks from recipe.toml against a scratch HOME with a
# stand-in t-man that records its argv and registers nothing. The
# registration must start flows serve itself, outside srt, with serve's PATH
# and the denial ledger; serve refuses to start under srt-run. The old
# settings link must go only while it points at the recipe's old file. The
# recipe keeps no marker file logic and links no srt settings. Bash 3.2
# compatible.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
RECIPE="$ROOT/recipes/flows/recipe.toml"

scratch=$(mktemp -d "${TMPDIR:-/tmp}/flows-service-test.XXXXXX")
trap 'rm -r "$scratch"' EXIT

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

# hook_command <name>: the one TOML basic string on the line after
# `commands = [` in [hooks.builds.<name>]; its only escapes are \".
hook_command() {
  awk -v section="[hooks.builds.$1]" '
    $0 == section { in_hook = 1; next }
    /^\[/ { in_hook = 0 }
    in_hook && /^commands = \[/ { getline; print; exit }
  ' "$RECIPE" | sed -e 's/^ *"//' -e 's/",$//' -e 's/\\"/"/g'
}

register=$(hook_command flows_service)
case $register in
  'if command -v t-man >/dev/null;'*) ;;
  *) fail "could not read the flows_service command from recipe.toml: $register" ;;
esac
old_link=$(hook_command flows_old_settings_link)
# The literal text the recipe carries; $HOME expands when the hook runs.
# shellcheck disable=SC2016
case $old_link in
  'link=$HOME/.config/srt/flows.json;'*) ;;
  *) fail "could not read the flows_old_settings_link command from recipe.toml: $old_link" ;;
esac

# serve must not run under srt, so the registration names no srt-run, and the
# marker that once switched between the two forms is gone from the recipe.
case $register in
  *srt-run*) fail "the registration names srt-run: $register" ;;
esac
! grep -q unsandboxed "$RECIPE" || fail "recipe.toml still reads the unsandboxed marker"
! grep -qE '^\[dotfiles\.' "$RECIPE" || fail "recipe.toml still links a dotfiles item"
[ ! -e "$ROOT/recipes/flows/flows.srt.json" ] || fail "recipes/flows/flows.srt.json is back"

# A stand-in t-man that records one argument per line.
mkdir -p "$scratch/stub"
cat > "$scratch/stub/t-man" << 'STANDIN'
#!/bin/sh
printf '%s\n' "$@" > "$HOME/t-man.args"
STANDIN
chmod +x "$scratch/stub/t-man"

# run_hook <command> <home> <path>: run a hook the way ralph does, under
# /bin/sh with a clean environment. Prints its stdout.
run_hook() {
  env -i HOME="$2" PATH="$3" /bin/sh -c "$1"
}

home="$scratch/home"
mkdir -p "$home"

# The registration: flows serve itself, with serve's PATH and the ledger.
out=$(run_hook "$register" "$home" "$scratch/stub:/usr/bin:/bin")
[ -z "$out" ] || fail "registration printed: $out"
want=$(printf '%s\n' add --name flows \
  --path "$home/code/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" \
  --extra-log "sandbox=$home/.local/share/speak/logs/sandbox-denials.log" \
  -- "$home/code/bin/flows" serve --port 7434 \
  --state-dir "$home/.local/state/flows" --config "$home/.config/flows")
got=$(cat "$home/t-man.args")
[ "$got" = "$want" ] || fail "t-man got:
$got
want:
$want"

# A marker file left from before changes nothing.
mkdir -p "$home/.config/flows"
: > "$home/.config/flows/unsandboxed"
out=$(run_hook "$register" "$home" "$scratch/stub:/usr/bin:/bin")
[ -z "$out" ] || fail "registration with a marker present printed: $out"
[ "$(cat "$home/t-man.args")" = "$want" ] || fail "a marker file changed the registration"

# Without t-man the hook registers nothing, says how, and succeeds.
rm "$home/t-man.args"
out=$(run_hook "$register" "$home" "/usr/bin:/bin")
case $out in
  'flows: skip service'*) ;;
  *) fail "no-t-man run printed: $out" ;;
esac
[ ! -e "$home/t-man.args" ] || fail "no-t-man run called t-man"

# The old settings link: removed while it points at the recipe's old file,
# dangling or not, and the removal says so.
srt="$home/.config/srt"
mkdir -p "$srt"
ln -s "$home/.config/ralph/sources/thismoon/recipes/flows/flows.srt.json" "$srt/flows.json"
out=$(run_hook "$old_link" "$home" "/usr/bin:/bin")
case $out in
  'flows: removed ~/.config/srt/flows.json'*) ;;
  *) fail "old link run printed: $out" ;;
esac
[ ! -L "$srt/flows.json" ] || fail "the old settings link is still there"

# Nothing there: nothing to say, and success.
out=$(run_hook "$old_link" "$home" "/usr/bin:/bin")
[ -z "$out" ] || fail "run with no link printed: $out"

# Anything else at that path stays: a link elsewhere, or a file.
ln -s "$home/elsewhere.json" "$srt/flows.json"
run_hook "$old_link" "$home" "/usr/bin:/bin" > /dev/null
[ -L "$srt/flows.json" ] || fail "a link to another file was removed"
rm "$srt/flows.json"
: > "$srt/flows.json"
run_hook "$old_link" "$home" "/usr/bin:/bin" > /dev/null
[ -f "$srt/flows.json" ] || fail "a file of the owner's was removed"

printf 'PASS: flows registration outside srt and the old settings link\n'
