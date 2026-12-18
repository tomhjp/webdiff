# cmd/webdiff

The `webdiff` binary. It runs on the sandbox, and has no web UI: `wdd`
serves the web UI (`internal/wdd/web`, docs/split/README.md). It serves:

- **The sandbox service**, for `wdd` only: on loopback
  (`-sandbox-api-listen`) for a `wdd` on the same node, or on the Tailscale
  IPs (`-sandbox-api-port`) for the `wdd` nodes of `-hub-nodes`.
- **The agent API**, for the agents on the sandbox, on a Unix socket
  (`-agent-socket`, default `~/.cache/webdiff/agent.sock`): review comments,
  worktree create and remove, and the history text. `-web-url` is the URL of
  the web UI of `wdd`, for the links in the replies.

Both use the same core: the repos and worktrees under the code directory,
the agent sessions in Rex, the history, and the agent review comments.

| Files | Part |
|---|---|
| `sandbox_api.go`, `sandbox_sessions.go`, `sandbox_more.go`, `sandbox_export.go` | Sandbox service (`SandboxService`, export repos, snapshots) |
| `agent_socket.go` | Agent API on a Unix socket |
| `split_test.go`, `split_web_test.go` | End-to-end tests of the sandbox service, `internal/wdd`, and its web UI |
| `webdiff.go` | `main`, the flags, repo lookup (`repoRef`), managed worktrees, and the canonical diff |
| `claude.go`, `agent_sessions.go`, `session_label.go`, `pi_session.go`, `rex.go`, `terminal.go` | Agent sessions in Rex, and worktree create and remove |
| `history.go`, `review.go`, `commit_message.go`, `worktree_rename.go`, `selection.go` | History, review comments, commits, worktree rename, and the selection of commits |
| `action_error.go` | The errors of the worktree actions, with an HTTP status for the agent API and a Connect code for the sandbox service |
| `pull.go` | The daily `git pull` of the repos |
| `auth.go` | The Tailscale IPs of the node, for `-sandbox-api-port` |
| `palette.go` | `webdiff palette`: the terminal palette for the web UI of `wdd` |

Build: `go build -o webdiff ./cmd/webdiff` from the top of the repo, or
`deploy/redeploy.sh`.
