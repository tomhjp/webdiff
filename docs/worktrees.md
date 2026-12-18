# Managed worktrees

Webdiff can create git worktrees for you, from the **+ worktree** button of
the web UI, or for an agent with the agent API (`POST /api/worktrees/create`
on `~/.cache/webdiff/agent.sock`, with `{"repo":..., "branch":...}`). This is
how you get a second checkout of a repo under review without leaving the UI. They're checked out at
`<code-dir>/wt/<repo>/<worktree>` — beside your repos rather than in a cache
dir, since they hold real uncommitted work — and addressed everywhere else by
the flat slug `<repo>-<worktree>`, e.g. `/worktrees/corp-fix-thing/` with a
`corp-fix-thing-wd` agent session. The worktree name is the branch name with any
`<owner>/` prefix dropped.

The **+ worktree** button is also available on worktree diff pages. It defaults
to the source worktree's HEAD, without copying uncommitted changes; **from main**
instead starts a new branch from main. Child worktrees stay under the original
repo's directory, not under their source worktree. An existing local or remote
branch is checked out as before. Agent API callers can select a source worktree with
`{"kind":"worktrees", "repo":"<repo>-<worktree>", "branch":"..."}`;
`kind` defaults to `repos` for existing callers, and `fromMain` is optional.

To review a GitHub pull request, use `{"repo":"<repo>", "pr":<number>}`. Webdiff
fetches `refs/pull/<number>/head` from the default remote to
`refs/webdiff/pull/<number>`, and starts the branch `review/pr-<number>` (or
`branch`, if you set it) there. This also works for a pull request from a fork.
To get new commits of the pull request later, run this in the worktree:

```
git fetch <remote> +refs/pull/<number>/head:refs/webdiff/pull/<number>
git reset --hard refs/webdiff/pull/<number>
```
