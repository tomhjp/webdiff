# agent-footer

A small footer for pi and a status line for Claude Code that show the same
two lines:

```
~/ai/wt/corp/bradfitz-ci_grafana (bradfitz/ci_grafana)
1 commit +6441 -1 ●                              $0.42 31% opus-5-5 high
```

- Line 1: the directory, the branch, and the session name (if it has one).
- Line 2, left: the size of the branch, as in the webdiff heading. The
  commits after the merge-base of HEAD and the main branch, and the line
  counts of the working tree (with untracked files) against that
  merge-base. `●` shows that there are uncommitted changes.
- Line 2, right: the estimated session cost, the context fullness (yellow
  above 70%, red above 90%), the model (the last `/` segment of its ID,
  without `claude-`), and the thinking level.

When the line is too wide, the thinking level becomes short first
(`high` → `h`), then the commit count goes, then the diff stats are cut.

| File | What |
|---|---|
| `footer-core.mjs` | The git stats and the line layout, for the two agents |
| `pi-footer.ts` | The pi extension: it replaces the built-in footer |
| `claude-statusline.mjs` | The Claude Code status line command |
| `install.sh` | Adds the two to the pi and Claude Code settings |

## Install

```
agent-footer/install.sh
```

It adds `pi-footer.ts` to `extensions` in `~/.pi/agent/settings.json` and
sets `statusLine` in `~/.claude/settings.json`. Both point into this
checkout. Run `/reload` in a pi session that is open; new Claude Code
sessions use the status line.

Pi refreshes the git stats after each tool call, when the agent settles,
when the branch changes, and each 15 s. Claude Code runs the status line on
its own events and each 15 s (`refreshInterval`). Claude Code keeps 2
columns at each side of the status line, so the script lays out the line
for `COLUMNS` - 4.
