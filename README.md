# webdiff

A mobile-friendly web UI served over Tailscale for reviewing git diffs directly on your LLM sandbox, with an integrated Claude code-review workflow. It has 3 main views:

* Home page listing git repos and agent sessions
* Diff page showing git diff output, with the ability to add comments and send them to claude
* Terminal page showing a stream of the claude session for a particular repo, with some minimal controls for interactivity

Experimental, mostly LLM-written, and highly personal to my workflow for now.

webdiff has two parts ([docs/split](docs/split/README.md)): the sandbox
service on the sandbox gives only facts, and `wdd`, the trusted server,
renders them for web browsers, and later for native macOS and iOS apps. For
now `wdd` runs on the sandbox node too (milestone 1); it moves to its own
workstation in milestone 2. `deploy/install.sh` sets up both
([deploy/README.md](deploy/README.md)).

## Layout

| Path | What |
|---|---|
| `cmd/webdiff/` | `webdiff`, on the sandbox: the sandbox service and the agent API (see its [README](cmd/webdiff/README.md)) |
| `cmd/wdd/`, `internal/wdd/` | `wdd`, the trusted server: the hub service for the clients and `aix` |
| `internal/wdd/web/` | The web UI of `wdd`, made from the hub service |
| `internal/prs/` | The pull request and the issues of each branch, for `wdd` |
| `clients/` | The SwiftUI apps for macOS and iOS (`WebdiffKit`; `Sources/WebdiffProto` is generated) |
| `cmd/aix/`, `vscode/` | `aix`, the CLI on the laptop for GitHub and editors, and its VS Code extension ([docs/aix.md](docs/aix.md)) |
| `cmd/rcode/` | `rcode`, the `code` command for every terminal: the real VS Code, VS Code on the Mac by Remote-SSH for a remote Rex pane (after a key press), or Rex blocks on iOS ([README](cmd/rcode/README.md)) |
| `proto/` | The protos of the sandbox and hub services, the buf config, and `generate.sh` |
| `gen/` | Go code from `proto/generate.sh`; do not edit |
| `internal/repostats/`, `internal/gitindex/` | Checkout stats and private git indexes, for `webdiff` |
| `internal/worktree/` | Managed worktrees (git, names), for `webdiff` and `wk` |
| `internal/tsauth/` | The allowlist of Tailscale nodes for the sandbox service and `wdd` |
| `internal/loopback/` | The checks of the listeners on loopback |
| `third_party/` | A patched copy of terminal-to-html |
| `deploy/` | Install and redeploy `webdiff` and `wdd` on the sandbox |
| `skills/` | The agent skill for review comments |
| `agent-footer/` | The footer of pi and the status line of Claude Code: git stats, cost, context, model ([README](agent-footer/README.md)) |
| `agent-context/` | Gives pi and Claude Code the issue or pull request of the branch, from `wk context` ([README](agent-context/README.md)) |
| `prompt-marks/` | pi extension: F1/F2 jump between your prompts and the final answers, also in regular mode in Rex ([README](prompt-marks/README.md)) |
| `cmd/wk/`, `internal/wkdiff/` | `wk`: diff viewers in the terminal (full-screen on the Mac, Rex scrollback on iOS) and Rex Lua actions ([docs/wk](docs/wk/README.md)) |
| `docs/` | The docs ([index](docs/README.md)) |
