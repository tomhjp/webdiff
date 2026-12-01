Keywords: webdiff, architecture, split, sandbox service, wdd, trustd, connect rpc, swiftui, security model, design doc

# Split webdiff into a sandbox service and a trusted server

Status: **step 3 in progress.** The servers do slices A to D, with tests (see
[Progress](#progress)). The clients do slice A (home and diff) on iOS and
macOS. This doc is the tracker for the
requirements and the decisions of the overhaul. Change it when a requirement
changes, and add a line to the [change log](#change-log).

Files:

- `README.md` (this file): goals, requirements, architecture, decisions, open
  questions, plan.
- [`current-api.md`](current-api.md): step 1, the inventory of the current API,
  with a new home for each route.
- `proto/webdiff/sandbox/v1alpha1/`, `proto/webdiff/hub/v1alpha1/`: step 2,
  the Connect RPC definitions. `proto/buf.yaml`, `proto/buf.gen.yaml` (Go)
  and `proto/buf.gen.swift.yaml` (Swift) configure `buf`.
- `proto/generate.sh`: runs `buf lint`, and makes the Go code in `gen/` and
  the Swift code in `clients/WebdiffKit/Sources/WebdiffProto/`. Run it after
  each change to a proto, and commit the result (E4). It builds all plugins
  from source and runs them locally, so it needs Go and a Swift toolchain.
  The workflow `.github/workflows/proto.yml` makes sure that the committed
  code is up to date.
- `clients/WebdiffKit/`: the SwiftPM package of the clients.
- `clients/tempvm.sh`: build, test, and run the clients on a tempvm Mac from
  this host.

Code (see also the layout in the top-level `README.md`):

- Sandbox service, in the `webdiff` binary (`cmd/webdiff`, see its
  `README.md`): `sandbox_api.go` (checkouts, events, listeners),
  `sandbox_sessions.go`, `sandbox_more.go` (history, worktrees, commits,
  review, files), `sandbox_export.go` (export repos, snapshots,
  `git http-backend`), and `agent_socket.go` (the agent API).
- `cmd/wdd`: `wdd serve` and `wdd ctl` (a CLI client for tests and
  for a look at the views). `internal/wdd`: the hub service that `wdd`
  serves. `internal/tsauth`: the node allowlist. `internal/loopback`: the
  checks of the development listeners.
- `cmd/webdiff/split_test.go`: end-to-end tests of both services in one
  process.

## Goal

webdiff must not make the sandbox stronger than it is without webdiff. Today
the web UI comes from the sandbox and runs in a browser on the laptop. Thus
the sandbox controls the HTML and the JavaScript of the UI. `aix browse` and
"the page only shows commands" limit the damage, but they also stop the UI
from doing any privileged action.

The new design moves all rendering to code that the sandbox does not control,
and keeps the credentials on the laptop:

1. **The sandbox service** runs on the sandbox, in the `webdiff` binary
   (`cmd/webdiff`), next to the web UI of today. It is not trusted. It only gives facts (git objects, checkout metadata, terminal
   output, history, agent review comments) and does actions that change only
   the sandbox (send input to a session, create a worktree, reword a commit).
2. **The trusted server** (`wdd`) runs always on a new regular workstation
   of the user. It gets the facts from the sandbox service, treats each byte as
   hostile, renders the view models, and keeps the state of the user (review
   drafts, branch issues, selections). It has no GitHub credentials.
3. **The clients** are SwiftUI apps for macOS and iOS. They talk only to
   `wdd`. They show structured data, not HTML. The Mac app does the GitHub
   actions with the laptop credentials, through `aix`. Thus a privileged action
   comes only from a click in trusted code, on facts that `wdd` computed,
   and `aix` checks them again.

The result has about the same features as today.

## Requirements

Status: **set** (agreed), **proposed** (agree or change), **open** (needs a
decision, see [Open questions](#open-questions)).

### Security

| ID | Requirement | Status |
|---|---|---|
| S1 | Through webdiff, the sandbox must not reach a host, use a credential, or start an action that it cannot without webdiff. | set |
| S2 | The sandbox never opens a connection to `wdd`. `wdd` opens all connections to the sandbox service, and events come back on a stream that `wdd` opened. The tailnet policy does not let the sandbox connect to the workstation. Check this when the workstation is up. | set |
| S3 | `wdd` accepts a client only if its node is in an allowlist in the config of `wdd` (Tailscale stable node IDs, from WhoIs), and denies everything else. The sandbox and the workstation are both untagged nodes of the same user, so "an untagged node of the owner" is not sufficient. The config also names the sandbox node, and `wdd` refuses to start if the sandbox is in the allowlist. | proposed |
| S4 | `wdd` treats each byte from the sandbox service as hostile. It sets a size and time limit on each call. It never runs sandbox config, hooks, filters, textconv, or diff drivers: the git config and the delta config are the config of `wdd`. It never connects to a URL or host that the sandbox supplies. It checks git objects (`transfer.fsckObjects`). | set |
| S5 | The sandbox never gets secrets. `wdd` has none. `wdd` sends to the sandbox service only what the user wrote for the sandbox: input, comments, commit messages, branch names. | set |
| S6 | Clients render only structured data. They have no web view of sandbox content. No URL, deep link, or file path from the sandbox opens without a click. A link that the client opens is built from checked parts (an allowlisted GitHub repo and a number), or the client shows the full URL and asks. | proposed |
| S7 | Clients show control and bidi characters from the sandbox as visible marks (as GitHub does for "trojan source"). The client copies only text that the user selected or a value that matches a strict pattern. | proposed |
| S8 | GitHub credentials stay on the laptop. Only `aix` uses them. The Mac app runs `aix -json` for a push or a review, as the VS Code extension does, and gives the confirmation code only after a click in its own dialog. The arguments come from `wdd`, and `aix` checks them as hostile, as today. The phone has no GitHub actions. | set |
| S9 | The sandbox service uses the node identity of the sandbox: no tsnet and no other node. It listens only on the Tailscale IPs of the sandbox, and it accepts only the `wdd` node. The agent API (for agents on the sandbox) is on a Unix socket. | proposed |
| S10 | The workstation runs `wdd` and nothing that the sandbox controls: no agents, no code from the sandbox, no Taildrive share with the sandbox, no ssh agent forwarding to the sandbox. | proposed |

### Function

| ID | Requirement | Status |
|---|---|---|
| F1 | About the same features as today (see `current-api.md`): home, diff with the selection of commits and the working tree, commit view, file browser, agent sessions (start, stream, input, resize, attach, restart, stop), history (list, view, resume, forget), worktrees (create, remove, rename), commit messages (reword, commit the working tree), review comments (user and agent, send to an agent), PRs and issues for each branch. | set |
| F2 | GitHub actions (push, pending review, pull) only on the laptop: from the Mac app through `aix`, or with `aix` in a terminal. Not from the phone. | set |
| F3 | Mac only: open a checkout or a file at a line in Zed or VS Code, or a shell, with the ssh host from the client config (as `aix open` and `aix ssh`). | proposed |
| F4 | Live updates: the home and diff views change when a checkout changes. Turn ends show in the UI. | set |
| F5 | The diff of uncommitted changes includes untracked files that are not ignored, as today. | set |
| F6 | The review drafts of the user are on `wdd`, not on the sandbox. A client sends them to an agent session. The Mac sends them to GitHub through `aix review`. Agents do not see a draft before the user sends it. | set |
| F7 | The diff looks as today: delta output with its gutter, word colors, and syntax colors, made on `wdd` with the delta and git config of `wdd`. | set |
| F8 | `aix` stays, with its commands and its rules. `aix review` reads the comments from `wdd` and not from the sandbox. | set |

### Engineering

| ID | Requirement | Status |
|---|---|---|
| E1 | The API is Connect RPC, from proto files in this repo. Server streams are permitted. Bidirectional streams are not used (connect-swift on URLSession does not do them). | set |
| E2 | Two services: the sandbox service (data) and the trusted service (view models and state of the user). | set |
| E3 | Develop the SwiftUI apps with the CLI tools only: SwiftPM, `xcodebuild`, `simctl`, XcodeGen. No step needs the Xcode GUI. | set |
| E4 | The generated Go and Swift code is in the repo. `buf` makes it on the sandbox, so the Mac only builds. | set |
| E5 | The old web UI keeps working until the clients have the features of F1. | set |
| E6 | The clients are thin. Grouping, sorting, labels, diff and terminal rendering are in `wdd`, so the two apps do not each have a copy of them. | set |
| E7 | `wdd` runs on a new regular workstation that is always on. | set |

## Architecture

```
 laptop (trusted)        workstation (trusted)                 sandbox (not trusted)
┌──────────────────┐    ┌───────────────────┐  Connect + git   ┌──────────────────┐
│ Mac app ─▶ aix ──┼─┐  │ wdd               │ ───────────────▶ │ webdiff          │
│  (aix -json)     │ │  │  view models      │  smart HTTP      │  repostats       │
└───────┬──────────┘ │  │  git mirrors      │                  │  export repos    │
        │ Connect    │  │  git diff + delta │ ◀─────────────── │  Rex / tmux      │
        │ HTTPS      │  │  VT emulator      │  replies, Watch  │  history, agent  │
┌───────┴──────────┐ │  │  drafts, issues   │  stream          │  comments        │
│ iPhone app       │ │  │  PR poll (no      │                  │  agent API       │
└───────┬──────────┘ │  │  credentials)     │                  │  (Unix socket)   │
        └────────────┼─▶└───────────────────┘                  └──────────────────┘
                     │                                                  ▲
                     ├─ GitHub (laptop credentials)                     │
                     └─ ssh (aix push, aix pull: no credentials) ───────┘
```

### Git data: the sandbox gives objects, `wdd` renders

The sandbox does not render diffs. It makes the state of each checkout
available as git objects, and tells the SHAs:

- **Export repo.** For each repo, the sandbox service keeps a bare repo
  `~/.cache/webdiff/export/<name>.git`. The name is the name of the repo and
  a hash of its common git dir, so two repos never share an export repo. Its
  `objects/info/alternates` names the objects of the real repo; the snapshot
  objects go into its own object dir. Its refs are
  `refs/checkouts/<kind>/<slug>/{head,main,snapshot}`. The user repos get no
  new refs. Worktrees share the export repo of their parent repo, so objects go
  over the network one time only.
- **Working-tree snapshot.** The sandbox service copies the real index to a
  private index (`read-tree HEAD` if there is none) and runs `add -A`, then
  `write-tree` and `commit-tree -p HEAD`. The objects go into the private object dir. The
  snapshot has the tracked changes and the untracked files that are not
  ignored (F5). The real index and the working tree do not change. A file
  larger than a limit is not in the snapshot, and the response names it.
- **Transfer.** The sandbox service serves `git upload-pack` (protocol v2, stateless
  RPC) at `/git/<repo>.git` on the same listener as the Connect API.
  `wdd` fetches into its own bare mirror with a config that only it
  controls: `GIT_CONFIG_NOSYSTEM`, the global config of `wdd`,
  `core.hooksPath=/dev/null`, `transfer.fsckObjects`, and
  `--filter=blob:none` (partial clone: git fetches each blob when a diff or
  a file view needs it).
- **Render.** `wdd` calculates the merge base, the commit list, and the
  combined selection of commits and the working tree (the code of today's
  `selectionIndex`, in the mirror). It makes the diff as today: the canonical
  `git diff --no-color` for the line numbers, and `git diff --color` through
  delta for the look (F7), with `--no-ext-diff --no-textconv`. The pager and
  the delta config are those of `wdd`. `wdd` runs the delta output
  through the terminal emulator and matches the styled lines with the
  canonical lines (today's `wrapDiffLines`). It sends each line as its kind,
  its old and new numbers, the gutter, and the code, as styled runs.

This gives **review what you push**: the diff that the user reviews has the
SHA of the commit, and `aix push` checks that HEAD on the sandbox is that SHA.

The sandbox service also sends the `repostats` summary (branch, counts, commit
subjects), so that the home view does not need a fetch for each checkout. The
home view shows it as a claim of the sandbox. The diff view uses only the
mirror.

### Terminals

The sandbox service streams the scrollback of a pane as raw lines (tmux
`capture-pane -e` or the Rex `vt` format), at most one capture each 750 ms.
It sends a reset with all the lines, then drop, keep, and append deltas of the
raw lines (today's `streamDelta`), so a long scrollback does not go again at
each change. `wdd` keeps the raw lines, runs the terminal emulator on them,
and sends the changed rows to the clients with the same delta form: styled
runs (text, colors, bold, faint, italic, underline, strike, inverse) and
links. `file://` links into a checkout become file-view targets. Other links
are a URL that the client opens only after a click and a confirmation (S6).
Later, the libghostty-vt plan (`plans/GHOSTTY-PLAN.md`) can replace the
emulator, with no change to the client API.

Input, resize, attach, restart, and stop are unary calls: client to `wdd`
to the sandbox service.

### Events

`SandboxService.Watch` is a server stream: checkout changed, checkouts added or
removed, sessions changed (spinning, started, stopped), turn ended, agent
review comments changed, and history changed. `wdd` keeps one stream open,
with a reconnect and a full resync after a reconnect. It sends the events to
the clients on `HubService.Watch`. The clients then get the new view models.
A checkout changed event comes when the branch, HEAD, the counts, or the tree
of the working tree change, so an edit that keeps the counts also comes. If a
stream is too slow and its buffer fills, the server ends the stream with an
error, and does not drop an event in silence: the client connects again and
gets all state again.

### State: what is where

| State | Where | Why |
|---|---|---|
| Repos, worktrees, sessions, history, attachments | sandbox | They are about the sandbox. |
| Agent review comments | sandbox | Agents add them. |
| User review drafts, branch issues, selection for each checkout | `wdd` | The user wrote them (F6). |
| PR status | `wdd` | GitHub data. The same poll as today (maintner, `git ls-remote`), with no credentials. |
| Git mirrors | `wdd` | Rendering. |
| GitHub credentials | laptop | S8. |

### Services

The protos in `proto/` are the source of truth. Outline:

`webdiff.sandbox.v1alpha1.SandboxService` (in `webdiff`, called only by
`wdd`):

- `GetInfo`, `ListCheckouts`, `Watch`, `Snapshot`, `ReadPath`.
- Sessions: `ListSessions`, `StartSession`, `StreamPane`, `SendKey`,
  `SendText`, `SendToCheckout` (starts the session if it does not run),
  `ResizePane`, `AttachFile`, `ArchivePane`, `StopPane`.
- History: `ListHistory`, `GetHistory`, `SetHistoryLive`.
- Worktrees: `CreateWorktree`, `RemoveWorktree`, `RenameWorktree`.
- Commits: `RewordCommit` (with the expected HEAD), `CommitWorkingTree`
  (with the expected snapshot: the commit fails if the working tree is not the
  snapshot that the user saw).
- Agent comments: `ListAgentComments`, `DeleteAgentComments`.

`webdiff.hub.v1alpha1.HubService` (`wdd`, called by the clients and by
`aix review`):

- `GetHome`, `GetDiff`, `SaveSelection`, `GetFile`, `GetRawFile`, `Watch`.
- Sessions: `GetSession`, `StartSession`, `StreamTerminal`, `SendKey`,
  `SendText`, `ResizeTerminal`, `AttachFile`, `ArchiveSession`,
  `StopSession`.
- History: `ListHistory`, `GetHistory`, `ForgetHistory`. A resume is a
  `StartSession` with `resume_history_id` (Pi), or a new session for which
  the client shows the path of the old scrollback (`GetHistory.resume`).
- Worktrees and commits: as on the sandbox.
- Review: `ListComments` (user and agent), `SaveComment`, `DeleteComments`,
  `SendComments`.
- Issues: `SetBranchIssues`.

The agent API on the sandbox (Unix socket, plain HTTP and JSON as today):
review add, review diff, worktree create, and the history text. The
`webdiff-review` skill and `~/AGENTS.md` change from
`http://$(tailscale ip -4)/api/…` to `curl --unix-socket …`.

### `aix`

`aix` keeps its commands and its rules (`docs/security.md`, Rule 1). Changes:

- `aix review` reads the comments with `HubService.ListComments` and deletes
  them with `DeleteComments`, on `wdd`. Connect unary calls in JSON are
  plain HTTP POSTs, so `aix` stays on the standard library. The config of
  `aix` gets a `hub` line (the URL of `wdd`).
- `aix push`, `aix pull`, `aix open`, and `aix ssh` do not change. They use
  ssh to the sandbox, as today.
- `aix browse` stays while the old web UI is there (E5).
- The Mac app is a UI for `aix`, as the VS Code extension is.

### Clients

- `clients/WebdiffKit`: a SwiftPM package with the generated proto code, the
  Connect client, the models, and the SwiftUI views. Most of the code is here.
  `swift test` runs the unit tests and the snapshot tests (SwiftUI
  `ImageRenderer` to PNG) on macOS.
- `clients/project.yml`: XcodeGen makes `Webdiff.xcodeproj` with the iOS app
  and the macOS app. The project file is generated and not in git.
- Build and run from the CLI: `xcodegen generate`, `xcodebuild -scheme …
  -destination 'platform=iOS Simulator,…'`, `xcrun simctl install`, `launch`,
  `io … screenshot`. A script in `clients/` does these steps on a tempvm Mac.
- Transport: HTTPS to `wdd` with a certificate from `tailscale cert`, so
  iOS ATS needs no exception, and HTTP/2 works. Connect protocol, binary
  proto.

## Decisions

| # | Decision | Why |
|---|---|---|
| D1 | The sandbox exports git objects. `wdd` renders. No patches from the sandbox. | Content addressing: the diff and the push use the same SHA. `wdd` gets full files for full context and the file view. Validated (see below). |
| D2 | The working tree goes as a snapshot commit in a private object dir, served from an export repo with alternates. | No change to the user repos, index, or refs. Untracked files are included. Validated. |
| D3 | `wdd` runs the terminal emulator. Clients get rows. | Clients do not parse hostile escape sequences (OSC 52 clipboard, OSC 8 links, title reports). One copy of the code. |
| D4 | Server streams only. No bidirectional streams. | connect-swift on URLSession. |
| D5 | XcodeGen and the CLI, not the Xcode GUI. | E3. Validated. |
| D6 | No GitHub credentials on `wdd`. GitHub actions are on the laptop, through `aix`. | The user's decision (2026-11-28). `wdd` stays a smaller target. |
| D7 | Keep `aix`. The Mac app runs `aix -json`. | The user wants `aix` for experiments with workflows. One implementation of the push and review checks. |
| D8 | User review drafts on `wdd`. | The user's decision. The clients send them. |
| D9 | The diff looks as today: delta on `wdd`, with the config of `wdd`. | The user's decision. Like for like first. |
| D10 | Notifications on the phone come later. | The user's decision. |
| D11 | The sandbox and hub protos are separate packages with no shared imports. | The clients need only the hub protos. Each side can change on its own. |
| D12 | The Swift types have the prefix `Hub` (`swift_prefix`): `HubDiffView`, `HubColor`. | With no prefix, `Color`, `Link`, and `Style` collide with SwiftUI. The cost is the name `HubHubServiceClient`, which `WebdiffKit` renames to `HubClient`. |
| D13 | A diff selection is a list of the excluded changes, saved on `wdd` for each checkout. | As the `localStorage` of today: a new commit is selected. The Mac and the phone show the same selection. |
| D14 | The drafts of the user from before the split (`review/<kind>-<name>.json`, no author) move to `wdd` one time, for all checkouts, the first time that `wdd` reads comments. After that, `wdd` shows a comment of the sandbox with no author as an agent comment, with the author `unknown`. | F6. No draft is lost in the change. Anything on the sandbox can write a comment with no author, so after the move such a comment must not show as the text of the user. |
| D15 | `CommitWorkingTree` commits the files of the snapshot that the user saw: it fails if the snapshot SHA changed, and it leaves out the files that were too large for the snapshot. It adds the files in a private copy of the index, and commits only if the tree is the tree of the snapshot. Then it resets the real index to the new HEAD. | Commit what you saw. A test found that `git add -A` also committed a file that the diff did not show. An agent can change a file after the check of the snapshot. |
| D16 | The sandbox service has two listeners: `-sandbox-api-port` on the Tailscale IPs with the node allowlist `-hub-nodes`, and `-sandbox-api-listen` on loopback with no identity check, for development. The loopback listener accepts only a request with a loopback `Host` (`internal/loopback`). `-web-ui=false` starts only the sandbox service, with no Tailscale. | The loopback listener gives the agents on the sandbox nothing that they do not have. The `Host` check stops a web page in a browser on the same host (DNS rebinding). A Mac test needs no Tailscale. |
| D17 | `wdd` has `-port` (HTTPS from `tailscale cert`, with `-clients` and `-sandbox-node`) and `-dev-listen` (loopback, no TLS, no identity check, only a loopback `Host`). It refuses to start on the sandbox node, or with the sandbox as a client. | S3, S9. |
| D18 | Diffs: `wdd` renders up to 8 files at the same time. A selection that is a contiguous run of commits (with the working tree only if it ends at the last commit) is a diff of two trees. Other selections apply patches in a temporary index, as today. | 0.17 s for 4 files on this host, 0.2 s for 4 files on the tempvm Mac. |
| D19 | `wdd` keeps up to 100,000 lines of a pane, renders the whole scrollback when it changes, and sends row deltas. `file://` links into a checkout become file targets; `http` and `https` links stay; others go. | As the stream of today. |
| D20 | `aix` gets an optional `hub` line. With it, `aix review` reads and deletes the comments on `wdd` (Connect JSON with the standard library). Without it, `aix` uses the sandbox as today. | F8, while the web UI is there. |

## Open questions

1. **Apple developer team.** The user will get one. Until then, only the
   simulator. The phone then needs a provisioning profile, or TestFlight.
   `xcodebuild -allowProvisioningUpdates` with an App Store Connect API key
   does it from the CLI.

Later (not in the first version): side-by-side diffs on the Mac, phone
notifications at turn end (APNs from `wdd`), `aix pull` from the Mac app.

## Plan

1. **API inventory.** Done: `current-api.md`.
2. **Protos.** `v1alpha1` for both services, so that the API is in hand. They
   can change while the slices are built.
3. **Servers, slice by slice.** Add `SandboxService` and the git export to the
   current binary, on its own port (the old UI keeps working, E5). Add
   `cmd/wdd`. Slice A: home and one diff, with a Go CLI client and golden
   tests. Slice B: terminals and sessions. Slice C: history, files,
   worktrees, commits, review drafts. Slice D: `aix review` on `wdd`, and
   the Mac app with `aix -json`.
4. **Clients.** Start with slice A on iOS and macOS as soon as slice A works
   on the servers, then follow the slices.
5. **Change over.** Check parity with `current-api.md`. Rewrite
   `docs/security.md` for the new model. Remove the HTML UI from the sandbox
   and `aix browse`. Change the skill and `~/AGENTS.md` to the agent socket.

## Progress

Servers (`go test ./...`, `cmd/webdiff/split_test.go`):

| Slice | Sandbox RPCs | Hub RPCs | Tests |
|---|---|---|---|
| A: home, diff | `GetInfo`, `ListCheckouts`, `Watch`, `Snapshot`, `ListSessions`, `ListHistory`, git export | `GetHome`, `GetDiff`, `SaveSelection`, `Watch` | snapshot (no change to the checkout, same SHA for the same tree, large files left out), export (fetch only), home, diff (all selections, reset, commit view, saved selection, line numbers), diff with delta |
| B: sessions | `StartSession`, `StreamPane`, `SendKey`, `SendText`, `SendToCheckout`, `ResizePane`, `AttachFile`, `ArchivePane`, `StopPane` | `GetSession`, `StartSession`, `StreamTerminal`, `SendKey`, `SendText`, `ResizeTerminal`, `AttachFile`, `ArchiveSession`, `StopSession` | start, session view, stream, input, stop, history text (private tmux server) |
| C: history, worktrees, commits, review, files | `GetHistory`, `SetHistoryLive`, `CreateWorktree`, `RemoveWorktree`, `RenameWorktree`, `RewordCommit`, `CommitWorkingTree`, `ListAgentComments`, `DeleteAgentComments`, `ReadPath` | `ListHistory`, `GetHistory`, `ForgetHistory`, worktrees, commits, `ListComments`, `SaveComment`, `DeleteComments`, `SendComments`, `GetFile`, `GetRawFile` | legacy drafts move, comments by path, edit of an agent comment, send to a session, files (snapshot and disk), reword, commit what you saw |
| D: aix | | | `aix review` with a hub |

Also done: the agent API on a Unix socket (`agent_socket.go`, `-agent-socket`,
default `<cache dir>/webdiff/agent.sock`, mode 0600): review add, diff, list,
and delete, worktree create, and the history text.

Not done on the servers: PRs and issues (`prTracker` and the issue parser are
in `package main`; they move to an internal package), `SetBranchIssues`, and
`-hub-nodes` and `-port` on real nodes (needs the workstation).

## How to run it

On the sandbox, the current webdiff with the sandbox service (the web UI does
not change):

```
webdiff -sandbox-api-port 9419 -hub-nodes <stable node ID of the workstation> [the flags of today]
```

On the workstation (find the stable node IDs with `tailscale status --json`):

```
wdd serve -sandbox http://<Tailscale IP of the sandbox>:9419 \
  -port 443 -clients <laptop node ID>,<phone node ID> -sandbox-node <sandbox node ID>
```

The workstation needs delta and a git config with `core.pager = delta` for the
look of the diffs (F7); `-git-config` names another file. The clients then
use `https://<workstation>.<tailnet>.ts.net`, and `aix` gets
`hub https://<workstation>.<tailnet>.ts.net` in its config.

For development on one host, with no Tailscale checks:

```
webdiff -sandbox-api-listen 127.0.0.1:9419 [-web-ui=false]
wdd serve -sandbox http://127.0.0.1:9419 -dev-listen 127.0.0.1:9420
wdd ctl home
wdd ctl diff [-color] [-exclude working] worktrees/<name>
```

The clients from this host: `clients/tempvm.sh test`, `build`, `e2e
<root.tgz>`, `ios [<route>]`, and `mac [<route>]` (see the script).

Clients (`clients/WebdiffKit`, built and run from this host with
`clients/tempvm.sh`; the screenshots are from the iOS simulator on a tempvm
Mac with `wdd` and the sandbox service on the same Mac):

| Screen | Status |
|---|---|
| Home (repos, worktree groups, sessions, settings) | done, screenshot |
| Diff (delta look, changes picker, commit view, full context, commit messages) | done, screenshot |
| Comments (tap a line or a file, bubbles in the diff, the comments sheet, send to the agent) | done, builds; not run against a server yet |
| Session (terminal stream, keys, message, restart, stop, new agent, resize) | done, builds; the Mac VM has no tmux or Rex, so not run (the Go test covers the servers) |
| History (list, view, resume, forget) | done, builds |
| Files (directories, syntax colors, Markdown) | done, screenshot |
| Mac: `aix -json push` and `aix -json review`, with the plan in a dialog of the app | done, builds; not run (no `aix` config on the VM) |
| Worktree create, rename, remove; commit message edit; attachments | not done |
| Phone notifications | later (D10) |

Known gaps of the clients: the backgrounds of added and deleted lines stop at
the end of the text (the web UI fills them to the edge); the diff and the
terminal views do not yet open `file` links; the URL links of a terminal show
as underlined text only.

The tempvm Macs stopped answering two times while the iOS simulator and the
Mac app ran together (4 GB of RAM). `tempvm.sh` now builds with two jobs and
stops the app after each screenshot.

Fixes in the current code that the split found:

- `repostats`: on macOS, kqueue reports a read of a file as `Chmod`, and each
  refresh started the next. `handleEvent` now ignores `Chmod` alone.
- `sandbox_export.go` runs git in the export dir, not in the working directory of the
  process, which can be gone.

## Validation (2026-11-28)

Raw logs: `~/investigations/2026-11-28-webdiff-split-validation/`.

- **tempvm Mac** (`ssh -- darwin-handle-webdiff@tempvm --ttl=2h -- …`, note
  the `--` before the host): macOS 26.6.2, arm64, 4 CPUs, 4 GB RAM,
  Xcode 27.2, Swift 6.4.2, iOS 27.2 simulator runtime. It can reach GitHub
  and the Go proxy, but not the tailnet. Thus an end-to-end test runs
  `wdd` and the sandbox service (`webdiff -web-ui=false`) on the Mac (Go cross-compiled to
  darwin/arm64).
- **SwiftUI from the CLI** (E3): a SwiftPM package with connect-swift, a
  macOS SwiftUI executable, and a swift-testing test. `swift build` took 52 s
  cold, and `swift test` 5 s. `xcodebuild -scheme WebdiffKit -destination
  'generic/platform=iOS Simulator'` builds the package with no project file.
  XcodeGen (release zip from GitHub, no Homebrew) made an iOS app project.
  `xcodebuild` took 19 s. `simctl install`, `launch`, and `io screenshot` ran
  the app and took a screenshot of the diff view.
- **Codegen** (E4): `buf` 1.66.1, `protoc-gen-go`, and `protoc-gen-connect-go`
  work on the sandbox. The buf.build remote plugins `apple/swift` and
  `connectrpc/swift` make the Swift code on the sandbox, so the Mac needs no
  protoc.
- **Git snapshot and export** (D1, D2): a private index snapshot of a
  worktree with a tracked change, an untracked file, and an ignored dir. The
  real `git status` did not change. The export repo with alternates served
  `refs/checkouts/*`. A fetch with `fsckObjects`, no hooks, no
  system or global config, and `--filter=blob:limit=1m` got the head and the
  snapshot. The diff on the mirror showed the tracked and untracked changes,
  and not the ignored dir. Not tested yet: the transfer on stateless HTTP
  (with `git http-backend` or `upload-pack --stateless-rpc`). Later: tested,
  with `git http-backend` through `net/http/cgi`, a partial clone
  (`blob:none`), and lazy blob fetches. A mirror of all of webdiff is 256 KB.
- **Identity**: the sandbox is an untagged node of `tproctor@`. Thus S3.

## Change log

- 2026-11-28: First version. Step 1 and the validation. Added E3 (CLI only)
  and E7 (`wdd` on a new regular workstation), and S3 and S10 because of
  E7.
- 2026-11-28: The user's decisions: no GitHub credentials on `wdd` (D6,
  S5, S8), keep `aix` (D7, F8), drafts on `wdd` (D8, F6), the sandbox
  cannot reach the workstation (S2), the diff looks as today with delta on
  `wdd` (D9, F7), notifications later (D10). The phone has no GitHub
  actions (F2). Removed the GitHub RPCs from the hub. Terminal streams send
  raw line deltas from the sandbox.
- 2026-11-28: Step 2. Protos `v1alpha1` for both services, `buf` config,
  `proto/generate.sh`, and the generated code. `buf lint` (STANDARD) passes.
  The Go code builds. The Swift code builds for macOS and the iOS simulator,
  and a round-trip test passes (tempvm). D12 to D14. No `ResumeHistory` RPC.
- 2026-11-28: Step 3. Slices A to D on the servers, slice A on the clients
  (iOS simulator and macOS screenshots from a tempvm Mac). D15 to D20.
- 2026-11-28: The client screens of slices B to D (comments, session,
  history, files, `aix -json` on the Mac). The agent API on a Unix socket.
- 2026-12-01: `proto/generate.sh` builds `protoc-gen-swift` and
  `protoc-gen-connect-swift` from source, not the buf.build remote plugins.
  The versions are the minimum versions in `Package.swift`, now
  swift-protobuf 1.41.0 and connect-swift 1.2.3. The output is the same as
  the output of the remote plugins. A GitHub workflow makes sure that the
  generated code is up to date.
- 2026-12-01: trustd is now `wdd`, and `internal/hub` is `internal/wdd`.
  "sandboxd" was only a name for the sandbox service in the `webdiff`
  binary, so the doc now says "the sandbox service". The `webdiff` binary
  moved from the top of the repo to `cmd/webdiff`, and the buf config to
  `proto/`. The top-level `README.md` shows the layout.
- 2026-12-01: Fixes from a review. Export repo names have a hash of the
  common git dir (two repos had the same name). `CommitWorkingTree` checks
  the tree that it commits (D15). The drafts from before the split move one
  time only (D14). A checkout changed event also comes for an edit that
  keeps the counts. A slow event stream ends with an error, not with a lost
  event. The loopback listeners check the `Host` (D16, D17). The clients
  open only http and https URLs.
