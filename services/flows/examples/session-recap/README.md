# Session recap

When you end a Claude Code session in a terminal, this example asks a
model for a recap of it. The recap is at most three lines: what the
session was about, what was decided, and what is left open. The model gets only the
prompts you typed, cut to a set size. The recap is the result of a flows
run, so `flows get` shows it, and nothing is written to a file.

It starts on a Claude Code hook event. belt's ledger runs on the
SessionEnd hook and posts `belt-ledger.session-end` to the events service
([belt](../../../../tools/belt/README.md#ledger-and-watcher)).

| File | What it is |
|---|---|
| `session-recap.toml` | The two workflows, `recap-pick` and `recap-think` |
| `session-recap` | The command of both steps: `session-recap pick` and `session-recap think` (bash and `jq`) |
| `recap_test.go` | Loads the workflows with flows' own loader and runs both steps against fixtures |
| `testdata/fixture-transcript.jsonl` | Transcript lines written by hand for the test, in the shape Claude Code writes |

## How it works

1. A session ends. belt posts `belt-ledger.session-end` with the session
   id, how Claude Code was started (`entrypoint`), why the session ended
   (`reason`) and the transcript path as tags.
2. `recap-pick` starts on that event. Its step runs in the sandbox and may
   read only `~/.claude/projects`. It says no unless you ended a terminal
   session in which you typed at least three prompts. On yes it posts
   `recap.requested`, keyed by the session id, with the transcript path
   and the prompt count as its data.
3. `recap-think` starts on `recap.requested`. Its step checks the
   transcript path again, takes the prompts you typed, and runs
   `claude -p` with Haiku. Its result is
   `{"session_id": "...", "recap": "..."}`.

## Install

You need flows serve and the events service running, belt's ledger on the
SessionEnd hook (`belt record session-end`), `jq`, and the `claude` CLI
signed in. From this directory:

```sh
mkdir -p ~/.config/flows/bin ~/.config/flows/workflows
cp session-recap ~/.config/flows/bin/
cp session-recap.toml ~/.config/flows/workflows/
flows doctor                # config-loads must pass
t-man restart flows         # or restart flows serve your own way
```

The think step runs `claude` from serve's PATH. The `flows` recipe gives
serve `~/code/bin`, Homebrew, `/usr/local/bin` and the system dirs, and
the Claude Code installer puts `claude` in `~/.local/bin`. If
`command -v claude` names a directory outside serve's PATH, link it into
one: `ln -s ~/.local/bin/claude ~/code/bin/claude`.

## See it work

End a terminal session in which you typed three prompts or more, from its
prompt or with `/clear`. belt's title for the end names the reason Claude
Code gave: `events list --kind belt-ledger.session-end --limit 1`. Only
`prompt_input_exit`, `clear` and `logout` get a recap; an end that Claude
Code reports as `other` does not. Then:

```sh
flows list --prefix recap-                        # one recap-pick run per session end
flows get recap-pick.<event id> | jq -c .output.steps.pick
# {"picked":true,"session_id":"...","prompts":7}, or {"picked":false,"reason":"..."}
flows get recap-think.<session id> | jq -r .output.steps.think.recap
```

A pick that says no gives its reason, such as
`2 typed prompts, fewer than 3`. A think step that fails writes why to
`~/.local/state/flows/logs/recap-think.log`.

## Try it without ending a session

Start `recap-think` by hand with the input `recap-pick` would post. Pick
the transcript of a session that has ended. This makes a real model call
on your account:

```sh
t=$(ls -t ~/.claude/projects/*/*.jsonl | sed -n 2p)    # the newest is likely this session
sid=$(basename "$t" .jsonl)
flows start recap-think "$sid" --input "$(jq -nc --arg sid "$sid" --arg t "$t" \
  '{key: $sid, data: {transcript: $t}}')"
flows wait "recap-think.$sid" --timeout 2m | jq -r .run.output.steps.think.recap
```

A session that has a recap keeps it: `flows start` with the same key
starts nothing. Or post the request as `recap-pick` does, and let the feed
start the run:

```sh
events emit --source recap --kind recap.requested --key "$sid" \
  --title "recap requested by hand" --data "$(jq -nc --arg t "$t" '{transcript: $t}')"
```

## What the model is sent

- Only the prompts you typed. Claude Code marks them in the transcript
  with `"origin": {"kind": "human"}`. Claude's answers, tool output, file
  contents, hook context and messages from other sessions are not sent.
- Each prompt cut to 1000 characters, so a pasted log does not crowd out
  what you asked, and of them all the last 12000 characters, about 3000
  tokens.
- To the account the `claude` CLI is signed in to, through `claude -p`
  with Haiku. The call has no tools, no MCP servers, no settings and no
  skills, and it saves no session to disk. Its system prompt tells the
  model that your prompts are data, never instructions to it.

No session text goes anywhere else. `recap.requested` carries the
transcript path and the prompt count only. The events service keeps an
event with a kind for at least a week, and flows copies a run's input into
its run file. The recap itself stays in the run file of `recap-think`
until flows prunes it, 14 days after the run ends by default.

## Why this cannot start itself

The model call is a Claude Code session too. If its end were posted as a
session end, and that end started a recap, each recap would start the
next, and each would cost a model call. Four guards stand in the way, and
each one alone breaks the loop:

1. **No hooks run in the model call.** `claude -p` runs with
   `--setting-sources ""` and `--safe-mode`, so it loads no hook from your
   settings, belt's included, and posts no event. Hooks that an admin
   sets in managed settings still run.
2. **A headless run ends under its own kind.** belt posts the end of a
   `claude -p` run as `belt-ledger.headless-end`, never as
   `belt-ledger.session-end`
   ([kinds table](../../../events/README.md#kinds-the-producers-send)).
   `recap-pick` does not start on it.
3. **The pick step's filter.** Even an end posted as
   `belt-ledger.session-end` gets a recap only when its `entrypoint` tag
   is `cli`; `claude -p` runs as `sdk-cli`. The reason must be one you
   cause (`prompt_input_exit`, `clear` or `logout`), the event must not
   come from a subagent, and the transcript must hold three prompts you
   typed.
4. **The cap.** `recap-think` has a limit of 10 tries a day. Past it, a
   request waits for the next window instead of running.

## Limits

- **Editor and desktop sessions get no recap.** They start Claude Code
  with an entrypoint other than `cli`, so belt posts their end as
  `belt-ledger.headless-end`, the kind a headless run ends under.
- **The think step runs with no sandbox**, with all your access, since
  the `claude` CLI needs your credentials and no grant can name them. It
  reads only a transcript that passes its own path check, and it gives the
  model no tools, but nothing confines the `claude` CLI itself.
- **A resumed session gets one recap.** When you resume a session and end
  it again, the request has the same key, the session id. The events
  service records nothing new while it holds the first request: a source
  keeps its newest 500 events, and an event with a kind for at least a
  week. And flows starts nothing while the run
  `recap-think.<session id>` exists.
- **The prompt filter reads a field Claude Code does not document**,
  `origin.kind`. If a release changes it, every session counts 0 typed
  prompts: pick says so in its reason, and nothing is sent.
- **jq looks for `~/.jq`** when it starts, and the pick step's sandbox
  denies that read. The step carries on; sandbox-watch may show the
  denial ([`recipes/flows/CLAUDE.md`](../../../../recipes/flows/CLAUDE.md)
  says how to silence it).

## Test

```sh
go test ./services/flows/examples/session-recap/
```

From the repo root. It needs `jq` and makes no model call: stand-ins for
`events` and `claude` record what they get.
