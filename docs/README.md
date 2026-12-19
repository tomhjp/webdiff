# docs

**These docs are LLM-generated.** An agent wrote them together with the
code, and nobody has fully reviewed them. They can be wrong, incomplete, or
out of date. If a doc and the code do not agree, the code is correct.

- [security.md](security.md): the security model. All changes must obey
  it.
- [split/](split/README.md): the design: a sandbox service and a trusted
  server (`wdd`) with its web UI, and later SwiftUI clients.
- [install.md](install.md): install webdiff and `wdd`, and the flags of the
  sandbox service.
- [sessions.md](sessions.md): agent sessions in Rex, and more than one
  agent for each checkout.
- [selecting-changes.md](selecting-changes.md): select commits on the diff
  page, the commit view, and edit commit messages.
- [worktrees.md](worktrees.md): managed worktrees.
- [editor-links.md](editor-links.md): open a checkout in Zed, VS Code, or a
  shell with `aix`.
- [aix.md](aix.md): `aix`, the laptop CLI that pushes to GitHub, copies from
  GitHub, posts reviews, and opens editors; and the VS Code extension.
- [agent-reviews.md](agent-reviews.md): agents add review comments to the
  diff page, and you send them.
- [pull-requests.md](pull-requests.md): the pull request of each branch.
- [issues.md](issues.md): the GitHub issues of each branch.
- [terminal-palette.md](terminal-palette.md): match the colours of your
  terminal.
- [robo/](robo/README.md): robo, an experiment: webdiff with Rex as the
  only UI, and a diff viewer in the terminal.
