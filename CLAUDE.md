# Security model

Read `docs/security.md` before you change `cmd/aix` or `vscode/` (the code
that runs on the laptop), `internal/wdd` and its web UI, the sandbox service,
or code that opens a listener. Summary: the sandbox is not trusted, and
webdiff must not let it reach more than it can without webdiff. The sandbox
service gives only facts (git objects, terminal lines, metadata), never markup.
`wdd`, the trusted server, treats each byte as hostile, renders the pages, and
writes sandbox text only as text. Nothing that the sandbox gives can cause an
action on the laptop: the user runs `aix` (or uses the VS Code extension, a UI
for `aix`). `aix` is small, uses only the standard library, takes its targets
only from the laptop, and asks before each action. The listeners are only on
loopback, a Unix socket, or Tailscale with a node allowlist. The sandbox never
gets secrets. Until milestone 2, `wdd` runs on the sandbox node, so the
sandbox can change it.

# Code layout

The table in `README.md` shows where each component is. The `webdiff`
binary (the sandbox service and the agent API, no web UI) is `cmd/webdiff`,
and `cmd/webdiff/README.md` tells which of its files are which part. The
trusted server is `wdd` (`cmd/wdd`, `internal/wdd`), and its web UI is
`internal/wdd/web`.

# Repo layout on disk

`rootDir` is the code directory webdiff serves (`~/ai` on the deployed host).
Managed worktrees live *inside* it at `<rootDir>/wt/<repo>/<worktree>`, so any
code that classifies a path by prefix must test `worktreesRoot` **before**
`rootDir` or every worktree looks like a repo named `wt`.

A worktree's identity everywhere outside the filesystem is the flat slug
`<repo>-<worktree>` (`worktreeSlug`): the URL (`/worktrees/<slug>/`), the Rex
session (`<slug>-wd`), the diff-cache dir, and the `(kind, name)` pair of a
`CheckoutRef` in the protos. `repoRef.name` is that slug, *not* `filepath.Base(abs)`.
Since the slug flattens two path segments it can't be split back into a path,
so resolution matches it against what's on disk rather than joining it onto
`worktreesRoot`.

# Deploying

When a feature or change is complete, always redeploy by running
`deploy/redeploy.sh`. It builds `webdiff` and `wdd` from the checkout,
gives `wdd` the cap_net_bind_service capability (for ports 443 and 80), and
restarts the `webdiff` and `wdd` user services.

After a change to wk (`cmd/wk`, `internal/wkdiff`), run
`deploy/restart-wk.sh` (redeploy.sh also runs it). It installs `wk` and
starts the open `wk diff` and `wk nav` panes again with the new binary.

See `deploy/README.md` for one-time setup (`deploy/install.sh`), the config,
the systemd units, and prerequisites.
