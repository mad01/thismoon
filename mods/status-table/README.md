# status-table

A Claude Code mod that draws a `status` fenced block in a reply as a table. Each row gets a mark and a color from its state word, and the box edge takes the color of the worst row.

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

## Rows

- One row per line, cells split on `|`. The first cell is the state word; the rest are free text.
- A first row whose state cell reads `state` is the header.
- Outer pipes and `---|---` lines are dropped, so a pasted markdown table works.

| Level | Mark | Color | Words |
|---|---|---|---|
| todo | ○ | blue `#4589ff` | todo, planned, later |
| ok | ✓ | theme `success` | ok, good, pass, passed, done, green, healthy, up, ready |
| watch | ! | orange `#ff832b` | watch, changed, change, warn, warning, pending, check, orange, degraded, slow, wip |
| bad | ✗ | theme `error` | bad, broken, err, error, fail, failed, failing, down, blocked, red, critical |
| none | · | plain | any other word |

The mark and the word stay, so a row reads the same without color. Orange is a fixed color because the theme's `warning` is amber, close to green for some readers.

Use `todo` for work that is planned but not built yet, and keep `bad` for a real failure. `todo` ranks below `ok` when the edge takes its color, so a table of done and planned rows is edged green.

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
