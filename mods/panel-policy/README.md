# panel-policy

A Claude Code mod that turns one standing rule into engine behaviour: review and verifier subagents run on Opus. The skills that spawn them through the Agent tool (subagent-review-panel in subagent mode, sre-panel) say `sonnet` or nothing. The mod re-points the spawn on its way to the engine. Without the mod, every spawn runs exactly as the skill wrote it.

## The rule

A mod may change the model of a subagent spawn only behind a config key, only when the caller set no model or a model the key lists, and never for a model the caller chose explicitly. Here the key is `enforce`, the list is `overrideFrom`, and the target is `reviewModel`.

On `agent.spawn` the mod classifies the spawn from its description and the first line of its prompt; the rest of the prompt is the artifact and is never read. A description that opens with a work verb (implement, build, fix, update, find, write, scaffold, refactor, research, explore, promote) is work, whatever it names: "Implement review comment threading" stays put. Otherwise a review word in the description makes a reviewer: review, verify, critic, panel, audit, challenger, second opinion, analyst, assessor, adherence, validation, with their plurals. Failing that, the prompt's first line decides by its opener: `You are a/the ... reviewer|critic|auditor|verifier|analyst|assessor`, `Review`, `Audit`, `Verify`, or `Role:`. The word lists and the tests against the skills' literal labels live in `lib/policy.ts` and `test/policy.test.mjs`.

A reviewer moves to `reviewModel` when the caller set a model `overrideFrom` lists, or set none (or `inherit`) on a general-purpose spawn. Explore, Plan and plugin agents keep their own model unless the caller set a listed one. A model the caller chose that the list leaves out, say `haiku`, always stands. Teammates and forks are never touched: a fork inherits whatever a hook sets. The engine registers an agent spawned with a name as a teammate. The mod leaves teammates, forks, and explicitly chosen models alone, so a named reviewer keeps its own model. Seen live: a named reviewer ran on Fable while an unnamed one was re-pointed to Opus.

## Turning it off

`/config` lists the mod's options, stored under `pluginConfigs["panel-policy"].options`:

| Option | Default | Effect |
|--------|---------|--------|
| `enforce` | `true` | `false` leaves every model as the skill set it |
| `reviewModel` | `opus` | the alias or id reviewers run on |
| `overrideFrom` | `sonnet` | comma-separated models a reviewer is moved off when the caller set one of them |
| `fanoutToast` | `4` | toast once when a turn's spawn count reaches this; `0` is off |
| `fanoutHold` | `0` | ask Proceed or Cancel on the Nth spawn of a turn; `0` never asks |
| `staleMinutes` | `30` | a member in flight longer than this is stale: it leaves the in-flight count and no longer holds the band open; `0` never marks one stale |
| `status` | `true` | `false` pins no status line and arms no timer; the model rule, toast, hold and member tracking stay the same |

The fan-out count takes the main loop's own spawns, not a subagent's or a teammate's. With `fanoutHold` set, spawns the model issues in parallel after the Nth proceed while the dialog is open; Cancel refuses that one spawn only.

## The status line

While a batch is in flight, and for a minute after its last member returned, the mod pins one line in the status row under the prompt:

```
panel-policy: 2/5 returned · reviewers on opus
```

The engine adds the name; the text the mod composes starts at the count. The batch is the spawns of the newest turn that spawned anything. The suffix names the review model only while `enforce` is on and the batch holds a reviewer. A member in flight past `staleMinutes` is stale: the line reads `1/3 returned, 1 stale`, and a batch whose members are all returned or stale clears after the linger. Nothing is pinned while idle, and nothing is drawn above the prompt: the mod registers no `ui.render` hook. The line is recomposed on every spawn and return; one timer, armed for the next linger end or stale boundary, re-checks it in between. Nothing polls.

The state keeps the newest 100 members: role, the first 60 characters of the description, start and end times, and the turn. There is no pane; the status line and the debug log are the whole view.

Each member is keyed by the `agentId` the engine returns from the spawn. The subagent's `turn.complete` carries the same id as `agentId` and marks the member returned, whatever its `reason`. The engine types say every hook hears an agent's end, an aborted run's too. A member whose end never arrives goes stale after `staleMinutes`. A spawn that resolves without an id started no agent and is not tracked. The debug log names each return it matched, or the running ids when an id matched none.

## Dev loop

```bash
claude --plugin-dir mods/panel-policy        # from the repo root; reloads on save
claude plugin validate mods/panel-policy     # what the engine would refuse
node --test mods/panel-policy/test/*.test.mjs
claude plugin test mods/panel-policy         # the status line switch against the engine's test kit
```

The engine writes `.claude-plugin/types/` beside the mod on load; those files are the authority on event shapes for the build you run.

## What it never does

- never denies a spawn by default: `fanoutHold` is off, and the hold's Cancel is the only path to `{ deny }`
- never blocks: every hook carries a `.catch` that logs to the debug log and passes the event on; when the hold cannot ask (a `-p` run), the spawn proceeds
- never required by any skill; the skills' own `model` lines still stand without it
