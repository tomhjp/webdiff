# webdiff

A mobile-friendly web UI served over Tailscale for reviewing git diffs directly on your LLM sandbox, with an integrated Claude code-review workflow. It has 3 main views:

* Home page listing git repos and agent sessions
* Diff page showing git diff output, with the ability to add comments and send them to claude
* Terminal page showing a stream of the claude session for a particular repo, with some minimal controls for interactivity

Experimental, mostly LLM-written, and highly personal to my workflow for now.

webdiff is in a change to a new design ([docs/split](docs/split/README.md)):
the sandbox gives only facts, and `wdd` on a trusted workstation renders them
for web browsers, and later for native macOS and iOS apps. The web UI of the
sandbox stays until the cutover to the web UI of `wdd`.

## Layout

| Path | What | Design |
|---|---|---|
| `cmd/webdiff/` | `webdiff`, on the sandbox: the web UI and the sandbox service (see its [README](cmd/webdiff/README.md)) | both |
| `cmd/wdd/`, `internal/wdd/` | `wdd`, the trusted server, on a workstation: the hub service for the apps and `aix` | new |
| `internal/wdd/web/` | The web UI of `wdd`, made from the hub service | new |
| `internal/prs/` | The pull request and the issues of each branch, for `wdd` and the web UI of the sandbox | both |
| `clients/` | The SwiftUI apps for macOS and iOS (`WebdiffKit`; `Sources/WebdiffProto` is generated) | new |
| `cmd/aix/`, `vscode/` | `aix`, the CLI on the laptop for GitHub and editors, and its VS Code extension ([docs/aix.md](docs/aix.md)) | both |
| `proto/` | The protos of the sandbox and hub services, the buf config, and `generate.sh` | new |
| `gen/` | Go code from `proto/generate.sh`; do not edit | new |
| `internal/repostats/`, `internal/gitindex/` | Checkout stats and private git indexes, for `webdiff` | both |
| `internal/tsauth/` | The allowlist of Tailscale nodes for the sandbox service and `wdd` | new |
| `internal/loopback/` | The checks of the development listeners on loopback | new |
| `third_party/` | A patched copy of terminal-to-html | both |
| `deploy/` | Install and redeploy `webdiff` on the sandbox | both |
| `skills/` | The agent skill for review comments | both |
| `docs/` | The docs ([index](docs/README.md)) | both |
