# Security model

Read `docs/security.md` before you change code that runs on the laptop
(`webdiff client`, `webdiff github`, `vscode/`, the URL handler), code that
reads data from the sandbox, or code that opens a listener. Summary: the
sandbox is not trusted. The laptop can read from the sandbox, but the sandbox
must never cause an action on the laptop or with laptop credentials. The
server listens only on Tailscale, with the identity of the node and an owner
check. The sandbox never gets secrets.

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
