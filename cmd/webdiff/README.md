# cmd/webdiff

The `webdiff` binary. It runs on the sandbox, and has two parts in one
`package main`:

- **The web UI of today**, on the Tailscale IPs of the sandbox. It goes away
  when the clients have its features (docs/split/README.md, step 5).
- **The sandbox service** of the split, for `wdd` only, and the agent API on a
  Unix socket. These stay.

Both parts use the same core: the repos and worktrees under the code
directory, the agent sessions in Rex, the history, and the agent
review comments. Thus they are one package for now. Many core files also
have the HTTP handlers of the web UI.

| Files | Part |
|---|---|
| `sandbox_api.go`, `sandbox_sessions.go`, `sandbox_more.go`, `sandbox_export.go` | Sandbox service (`SandboxService`, export repos, snapshots) |
| `agent_socket.go` | Agent API on a Unix socket |
| `split_test.go` | End-to-end tests of the sandbox service and `internal/wdd` |
| `webdiff.go` | `main`, the flags, repo lookup (`repoRef`), and the web routes and pages |
| `claude.go`, `agent_sessions.go`, `session_label.go`, `pi_session.go`, `rex.go`, `terminal.go` | Core: agent sessions (Rex), and their web handlers |
| `history.go`, `review.go`, `commit_message.go`, `worktree_rename.go`, `file.go` | Core: history, review comments, commits, worktrees, files, and their web handlers |
| `pull.go` | Core: the daily `git pull` of the repos |
| `auth.go` | The owner check of the web UI, and the Tailscale IPs that the sandbox service uses |
| `pr.go`, `issues.go` | Web UI: the badges and the issue lines of each branch (the tracker and the parser are in `internal/prs`) |
| `palette.go`, `selection.go`, `assets/` | Web UI only |

Build: `go build -o webdiff ./cmd/webdiff` from the top of the repo, or
`deploy/redeploy.sh`.
