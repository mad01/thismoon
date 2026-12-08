# ask-box

A Claude Code mod that draws an `ask` fenced block in a reply as a purple box. The box marks the one place in a reply where the agent needs the person: a go-ahead word, an open question, or a request for feedback.

The model writes:

````
```ask
go | build it in a worktree
```
````

The terminal shows it in a box with a thick purple edge: `▶ go` bold and purple, then what typing the word starts.

## Lines

- A line shaped `word | effect` is a go-ahead. The word is one word the person types back, such as `go`, `ship`, `mash` or `send`. It draws bold and purple behind a `▶` mark.
- Any other line is plain text, for an open question or a request for feedback. A long line wraps inside the box.
- More than one word before the pipe, or nothing after it, keeps the line plain.
- Empty lines are dropped.
- A markdown link `[label](url)` draws as its label, clickable in terminals that support hyperlinks.

````
```ask
Which store should hold the notes: the vault or the repo?
```
````

The mark and the word stay, so a go-ahead reads the same without color. Purple is a fixed color, `#a56eff`, far from the green, orange, red and blue that the status-table mod uses, so an ask never reads as progress. The status-table mod draws a `question` row in the same purple, because that row also needs an answer.

## Where it draws

- Terminal only: the `CodeBlock` render site is raised on the terminal surface. Desktop, VS Code and mobile show the fence as a code block, still readable.
- While the fence streams, the mod holds the source back; the box draws when the fence closes.
- `/copy` and the stored message keep the source. Agents without the mod (Codex, pi) show the source.
- The engine's own question dialog is a separate component and is not changed.

## Dev loop

```bash
claude --plugin-dir mods/ask-box          # from the repo root; a save hot-reloads
claude plugin validate mods/ask-box       # what the engine would refuse
node --test mods/ask-box/test/*.test.mjs  # the parser
claude plugin test mods/ask-box           # the CodeBlock hook against the engine's test kit
```

## What it never does

- never touches any fence but `ask`, and an `ask` fence with no lines draws as a normal code block
- never changes the stored message or what the model reads
- never blocks: a hook that throws logs `ask-box:` to the debug log and the fence draws as source
- never required by any skill, hook, or service
