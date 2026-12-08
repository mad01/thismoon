# status-table

A Claude Code mod that draws a `status` fenced block in a reply as a table. Each row gets a mark and a color from its state word, and the box edge takes the color of the worst row. A table with open questions or parked rows ends with a line that counts them, such as `? 2 open questions · ‖ 1 parked`.

The model writes:

````
```status
state   | check  | note
ok      | build  | green on main
changed | config | new value, watch it
broken  | deploy | rolled back
```
````

The terminal shows it in a box with a thick edge: `✓ ok` in green, `! changed` in orange, `✗ broken` in red, and the edge red because one row is broken.

Write the fence as `status-lines` instead of `status` to draw a dim line between rows as well. It is a second name because the engine passes the mod only the first word of the fence's info string.

## Rows

- One row per line, cells split on `|`. The first cell is the state word; the rest are free text.
- A first row whose state cell reads `state` is the header.
- Outer pipes and `---|---` lines are dropped, so a pasted markdown table works.

| Level | Mark | Color | Words |
|---|---|---|---|
| parked | ‖ | gray `#8d8d8d` | parked, hold, deferred |
| todo | ○ | blue `#4589ff` | todo, planned, later |
| ok | ✓ | theme `success` | ok, good, pass, passed, done, green, healthy, up, ready |
| watch | ! | orange `#ff832b` | watch, changed, change, warn, warning, pending, check, orange, degraded, slow, wip |
| question | ? | purple `#a56eff` | question, ask |
| bad | ✗ | theme `error` | bad, broken, err, error, fail, failed, failing, down, blocked, red, critical |
| none | · | plain | any other word |

The mark and the word stay, so a row reads the same without color. Orange is a fixed color because the theme's `warning` is amber, close to green for some readers.

Use `todo` for work that is planned but not built yet, and keep `bad` for a real failure. `parked` and `todo` rank below `ok` when the edge takes its color, so a table of done, planned and parked rows is edged green.

Use `question` for a question the person still has to answer, and `parked` for work set aside on purpose. `question` ranks above `watch`, so an open question edges the table purple, the ask-box color; only `bad` beats it. Give such rows an ID cell (`Q1`, `P1`) so the person can answer by ID.

## Cells

- Any cell after the first can start with a state word and a colon, such as `broken: rolled back` or `todo: next week`. The cell draws in that level's color with its mark, and the prefix is dropped. It also counts toward the edge color. An unknown word, or no space after the colon, stays plain text.
- A markdown link `[label](url)` in any cell draws as its label, clickable in terminals that support hyperlinks. Column widths count the label, not the URL.

````
```status-lines
state | pr                                        | deploy
ok    | [#576](https://github.com/o/r/pull/576)   | ok: live
todo  | [#577](https://github.com/o/r/pull/577)   | todo: after review
```
````

## Where it draws

- Terminal only: the `CodeBlock` render site is raised on the terminal surface. Desktop, VS Code and mobile show the fence as a code block, still readable.
- While the fence streams, the mod holds the source back; the table draws when the fence closes.
- `/copy` and the stored message keep the source. Agents without the mod (Codex, pi) show the source.

## Dev loop

```bash
claude --plugin-dir mods/status-table        # from the repo root; a save hot-reloads
claude plugin validate mods/status-table     # what the engine would refuse
node --test mods/status-table/test/*.test.mjs  # parser and layout
claude plugin test mods/status-table         # the CodeBlock hook against the engine's test kit
```

## What it never does

- never touches any fence but `status`, and a `status` fence with no rows draws as a normal code block
- never changes the stored message or what the model reads
- never blocks: a hook that throws logs `status-table:` to the debug log and the fence draws as source
- never required by any skill, hook, or service
