# agent-context

Tells pi and Claude Code which GitHub issue or pull request the branch of
the checkout is for, so that the agent refers to the issue in commit
messages without being told.

`wk <issue>` and `wk <pull request>` (docs/wk/README.md) record the issue
or the pull request in the git config of the repo, for the branch:

```
branch.<name>.wk-issue  tailscale/corp#123
branch.<name>.wk-pr     tailscale/corp#456
branch.<name>.wk-title  the title
```

The git config is not a file of the checkout, so git does not track it
and needs no ignore rule, and `git branch -D` removes it with the branch.
`wk context [dir]` prints the text for the agent, or nothing:

```
The branch tomhjp/cpu-topology-tiers of this checkout is for the GitHub issue tailscale/corp#53799, "cmd/ciguestlet: …" (https://github.com/tailscale/corp/issues/53799).
Refer to the issue in commit messages as this repo does (see git log), for example "Updates #53799", or "Fixes #53799" for the commit that completes it. To read the issue, run: gh issue view 53799 -R tailscale/corp
```

| File | What |
|---|---|
| `pi-context.ts` | The pi extension: before each run, it puts the text of `wk context` in the `<branch_context>` section of the system prompt (pi sends it again only when it changes) |
| `claude-context.sh` | The Claude Code SessionStart hook: it prints the text of `wk context` |
| `install.sh` | Adds the two to the pi and Claude Code settings |

Both need `wk` on the PATH (or `WK_BIN`). Without it, or with no context,
they add nothing.

## Install

```
agent-context/install.sh
```

It adds `pi-context.ts` to `extensions` in `~/.pi/agent/settings.json`
and `claude-context.sh` to the `SessionStart` hooks in
`~/.claude/settings.json`. Both point into this checkout. Run `/reload` in
a pi session that is open.

To give a branch a context by hand:

```
git config branch.<name>.wk-issue tailscale/corp#123
```
