# Security model

Read `docs/security.md` before you change `cmd/aix` or `vscode/` (the code
that runs on the laptop), the commands that the pages show for `aix`, or code
that opens a listener. Summary: the sandbox is not trusted, and webdiff must
not let it reach more than it can without webdiff. Nothing that the sandbox
serves can cause an action on the laptop: the pages only show `aix` commands,
and the user runs them (or uses the VS Code extension, a UI for `aix`). `aix`
is small, uses only the standard library, takes its targets only from the
laptop, and asks before each action. `aix browse` shows the web UI in a browser
that can reach only the sandbox. The server listens only on Tailscale, with
the identity of the node and an owner check. The sandbox never gets secrets.

# Code layout

The table in `README.md` shows where each component is. The `webdiff`
binary (the web UI and the sandbox service) is `cmd/webdiff`, and
`cmd/webdiff/README.md` tells which of its files are which part. The
trusted server of the split is `wdd` (`cmd/wdd`, `internal/wdd`).

# Repo layout on disk

`rootDir` is the code directory webdiff serves (`~/ai` on the deployed host).
Managed worktrees live *inside* it at `<rootDir>/wt/<repo>/<worktree>`, so any
code that classifies a path by prefix must test `worktreesRoot` **before**
`rootDir` or every worktree looks like a repo named `wt`.

A worktree's identity everywhere outside the filesystem is the flat slug
`<repo>-<worktree>` (`worktreeSlug`): the URL (`/worktrees/<slug>/`), the tmux
session (`<slug>-wd`), the diff-cache dir, and the `(kind, name)` pair in the
desktop-sync protocol. `repoRef.name` is that slug, *not* `filepath.Base(abs)`.
Since the slug flattens two path segments it can't be split back into a path,
so resolution matches it against what's on disk rather than joining it onto
`worktreesRoot`.

# Deploying

When a feature or change is complete, always redeploy by running
`deploy/redeploy.sh`. It rebuilds the binary, restores the
cap_net_bind_service capability, and restarts the `webdiff` user service.

See `deploy/README.md` for one-time setup (`deploy/install.sh`), the systemd
unit, and prerequisites.
