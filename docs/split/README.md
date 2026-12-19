Keywords: webdiff, architecture, split, sandbox service, wdd, trustd, connect rpc, swiftui, security model, design doc

# Split webdiff into a sandbox service and a trusted server

Status: **milestone 1 done (cutover on 2026-12-17); milestone 2 next** (see
[Milestones](#milestones)). wdd serves the only web UI, made from the hub
service, with the features of the old web UI apart from the `aix` buttons (see
[Progress](#progress)). The old web UI of the sandbox and `aix browse` are
gone. The SwiftUI clients do slice A (home and diff) on iOS
and macOS, and wait for milestone 3. This doc is the tracker for the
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
  serves. `internal/wdd/web`: the web UI of `wdd` (D22).
  `internal/prs`: the pull requests and the issues of the branches, for
  `wdd` and the old web UI (D27). `internal/tsauth`: the node allowlist.
  `internal/loopback`: the checks of the development listeners.
- `cmd/webdiff/split_test.go`, `cmd/webdiff/split_web_test.go`: end-to-end
  tests of both services and of the web UI in one process.
- `deploy/`: `install.sh` and `redeploy.sh` run both services on this host
  (see [How to run it](#how-to-run-it)).
- The parity check of milestone 1:
  `~/investigations/2026-12-01-webdiff-web-parity/` (the harness, the
  findings, and the `aix` workflows that the web UI leaves out).

## Goal

webdiff must not make the sandbox stronger than it is without webdiff. Today
the web UI comes from the sandbox and runs in a browser on the laptop. Thus
the sandbox controls the HTML and the JavaScript of the UI. `aix browse` and
"the page only shows commands" limit the damage, but they also stop the UI
from doing any privileged action.

The new design moves all rendering to code that the sandbox does not control,
and keeps the credentials on the laptop:

1. **The sandbox service** runs on the sandbox, in the `webdiff` binary
   (`cmd/webdiff`). It is not trusted. It only gives facts (git objects, checkout metadata, terminal
   output, history, agent review comments) and does actions that change only
   the sandbox (send input to a session, create a worktree, reword a commit).
2. **The trusted server** (`wdd`) runs always on a new regular workstation
   of the user. It gets the facts from the sandbox service, treats each byte as
   hostile, renders the view models, and keeps the state of the user (review
   drafts, branch issues, selections). It has no GitHub credentials.
3. **The clients** talk only to `wdd`. First, web browsers, with the web UI
   that `wdd` serves (milestones 1 and 2). Later, SwiftUI apps for macOS and
   iOS, which show structured data, not HTML (milestone 3). The Mac app does
   the GitHub actions with the laptop credentials, through `aix`. Thus a
   privileged action comes only from a click in trusted code, on facts that
   `wdd` computed, and `aix` checks them again.

The result has about the same features as today.

## Milestones

1. **The split on this host, with web browsers as the clients.** The sandbox
   service and `wdd` run on the sandbox (`wdd` with `-insecure-same-node`).
   `wdd` serves the web UI. No `aix` and no other laptop program: `aix` is a
   part of the native clients. Steps: parity with the old web UI, side by side
   and read-only, then the cutover: one sandbox service on the real cache dir,
   `wdd` as the only web UI, and the old web UI deleted. **Done** (D29).
2. **`wdd` on its own workstation** (E7, S2, S3, S10), still with web
   browsers as the clients.
3. **The native clients.** The SwiftUI apps, with `aix -json` on the Mac for
   the workflows in
   `~/investigations/2026-12-01-webdiff-web-parity/client-workflows.md`.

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
| E5 | The old web UI keeps working until the web UI of `wdd` has the features of F1 (milestone 1), not until the native clients have them. | set |
| E6 | The clients are thin. Grouping, sorting, labels, diff and terminal rendering are in `wdd`, so the two apps do not each have a copy of them. | set |
| E7 | `wdd` runs on a new regular workstation that is always on. | set |

## Architecture

```
 laptop (trusted)        workstation (trusted)                 sandbox (not trusted)
┌──────────────────┐    ┌───────────────────┐  Connect + git   ┌──────────────────┐
│ Mac app ─▶ aix ──┼─┐  │ wdd               │ ───────────────▶ │ webdiff          │
│  (aix -json)     │ │  │  view models      │  smart HTTP      │  repostats       │
└───────┬──────────┘ │  │  git mirrors      │                  │  export repos    │
        │ Connect    │  │  git diff + delta │ ◀─────────────── │  Rex             │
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

The agent sessions run in Rex only (D21). The sandbox service streams the
scrollback of a pane as raw lines in the Rex `vt` format, at most one capture
each 750 ms. The data connection of Rex tells it when the pane changed. It
sends a reset with all the lines, then drop, keep, and append deltas of the
raw lines (today's `streamDelta`), so a long scrollback does not go again at
each change.

Each line of the `vt` format is complete: its styles end at the end of the
line. Thus `wdd` runs the terminal emulator on each new line alone, and a line
that the client keeps does not change. The change of the rows is the change
of the lines: `wdd` keeps only the number of lines, renders only the appended
lines, and sends the same drop and keep to the clients, with the rows as
styled runs (text, colors, bold, faint, italic, underline, strike) and links
(D19). A line that breaks the rule shows wrong, but only that line.
`file://` links into a checkout become file-view targets. Other links are a
URL that the client opens only after a click and a confirmation (S6).

The data connection of Rex also streams the terminal itself (a snapshot in the
snapshot format of Ghostty, then the output of the program). Only an emulator
that reads that snapshot format can use it, which is libghostty-vt. A test
ran libghostty-vt 1.0.2 in WebAssembly in `wdd`, and it restored a Rex
snapshot correctly. It is not used: the line deltas give the same rows with
much less code, and Rex formats 18,000 lines in less than 0.15 s.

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

The agent API on the sandbox (Unix socket, plain HTTP and JSON): review add,
diff, list, and delete, worktree create and remove, and the history text. The
`webdiff-review` skill and `~/AGENTS.md` use `curl --unix-socket
~/.cache/webdiff/agent.sock http://agent/api/…`.

### `aix`

`aix` keeps its commands and its rules (`docs/security.md`, Rule 1). Changes:

- `aix review` reads the comments with `HubService.ListComments` and deletes
  them with `DeleteComments`, on `wdd`. Connect unary calls in JSON are
  plain HTTP POSTs, so `aix` stays on the standard library. The config of
  `aix` gets a `hub` line (the URL of `wdd`).
- `aix push`, `aix pull`, `aix open`, and `aix ssh` do not change. They use
  ssh to the sandbox, as today.
- `aix browse` is gone with the old web UI (D29). `aix review` needs the
  `hub` line.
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
| D17 | `wdd` has `-port` (HTTPS from `tailscale cert`, with `-clients` and `-sandbox-node`) and `-dev-listen` (loopback, no TLS, no identity check, only a loopback `Host`). It refuses to start on the sandbox node, or with the sandbox as a client. `-insecure-same-node` lets it start on the sandbox node, for tests and for milestone 1, before there is a workstation (`deploy/`). | S3, S9. The sandbox can read and change all of `wdd` on its own node, so that setup is only for tests. |
| D18 | Diffs: `wdd` renders up to 8 files at the same time. A selection that is a contiguous run of commits (with the working tree only if it ends at the last commit) is a diff of two trees. Other selections apply patches in a temporary index, as today. | 0.17 s for 4 files on this host, 0.2 s for 4 files on the tempvm Mac. |
| D19 | `wdd` keeps up to 100,000 lines of a pane. It renders each new line alone, and sends the line deltas of the sandbox as row deltas. `file://` links into a checkout become file targets; `http` and `https` links stay; others go. | As the stream of today. |
| D20 | `aix` gets an optional `hub` line. With it, `aix review` reads and deletes the comments on `wdd` (Connect JSON with the standard library). Without it, `aix` uses the sandbox as today. | F8, while the web UI is there. |
| D21 | The agent sessions run only in Rex. webdiff has no tmux code. The tests start a Rex server of their own. | The user's decision (2026-12-01). One kind of session and pane id. Rex tells when a pane changes and when a turn ends. |
| D22 | `wdd` serves a web UI (`internal/wdd/web`) before the native clients, with the HTML, CSS, and app.js of the old web UI. The Go code makes the pages only from the methods of the hub service, and app.js calls the hub service with the Connect protocol (JSON, and the stream envelope for `Watch` and `StreamTerminal`). There is no second API. | The user's decision (2026-12-01): milestone 1 with web browsers as the clients. The web UI cannot do more than a native client, and the native clients get the same API. The old app.js kept most of its code. |
| D23 | The web UI writes text from the sandbox only escaped (Go) or with `textContent` and the CSSOM (app.js). Terminal rows come to app.js as styled runs, not as HTML. The only `innerHTML` is the HTML of `?file=`, which `wdd` makes. The CSP is the strict CSP of safeweb, with inline styles. | The pages are on the origin of `wdd`, so markup from the sandbox would run with the power of a client of the hub service. |
| D24 | The raw file view serves only PNG, JPEG, GIF, WebP, and BMP as such, other text as `text/plain`, and other files as a download, all with `Content-Security-Policy: sandbox`. | The bytes come from the sandbox, on the origin of `wdd`: an HTML or SVG file must not run there. |
| D25 | The hub service and the GET routes that make a change (`/agent/`) refuse a request with `Sec-Fetch-Site` `cross-site` or `same-site`. The hub service is on the API mux of safeweb, which refuses form posts, and a Connect call needs a JSON or proto content type. | A page of another site in the same browser has the identity of the laptop for `wdd`. |
| D26 | Milestone 1 has no `aix` buttons. The copy button of the path of a checkout stays. | `aix` is a part of the native clients. The workflows are in `client-workflows.md` of the parity investigation. |
| D27 | The pull request tracker and the issue parser are in `internal/prs`, for `wdd` and the old web UI. The facts that select a query (the GitHub repo of the default remote, the branch, its commit, the commit times, and the lines of the commit messages that can name issues) come from repostats; for `wdd`, the sandbox service sends them (`Commit.committed`, `Commit.issue_lines`). `wdd` keeps the issues that the user wrote (`branch-issues.json` in its data dir; `-import-branch-issues` copies the old file one time). | One copy of the code during the change over. The sandbox picks only a repo and a branch, which `prs` checks; the hosts are those of the config of `wdd`. Only the issue lines of the messages go over the network, not the bodies. |
| D30 | The native clients do not show terminals. Rex (on the Mac and on iOS) shows and manages the agent sessions. The apps have no session screen, no terminal stream, and no keys or message box. The home view shows a live session as a row with its state only. A history entry can still resume its session, which then runs in Rex. The diff, the files, the review comments (with "send to" the agent session), and the GitHub workflows stay. The web UI and the servers keep their terminal code for now. | The user's decision (2026-12-19), after the robo experiments (`docs/robo/README.md`): Rex does terminals better than a stream in the app. |
| D29 | The cutover on this host (milestone 1). Two user services from `deploy/install.sh` and `deploy/redeploy.sh`: `webdiff` (the sandbox service on `127.0.0.1:9419`, the agent API on its socket, the real cache dir `~/.cache/webdiff`) and `wdd` (HTTPS on port 443 of the Tailscale IPs, a non-permanent redirect from port 80 with `-http-redirect-port`, `-insecure-same-node`, `-dev-listen 127.0.0.1:9420`, data in `~/.local/share/wdd`). The config is `~/.config/webdiff/env`. The binaries are in `~/.local/share/webdiff/bin`, and only `wdd` gets `cap_net_bind_service`. `webdiff -web-url` puts the URL of `wdd` in the replies of the agent API, which also gets worktree remove. `aix` has no `browse`, ignores the old `web` and `browser` lines, and `aix review` needs `hub`. | The user's decision (2026-12-17): the cutover as proposed. A new data dir for `wdd`, so that the drafts of the user move from the real cache dir one time (D14); the test `wdd` had moved none. One process on the repos: two used up the inotify watches. The old URL `http://<sandbox>/` still works through the redirect. |
| D28 | Generated files (the `linguist-generated` attribute in the `.gitattributes` of the target tree, or a "Code generated … DO NOT EDIT" header) have no lines in `GetDiff`; `GetDiffRequest.file` renders one file. Renamed files have `old_path`, and each diff of a file has the two paths and `-M`. | Parity with the uncommitted work of `main` (generated files, renames). The sandbox can collapse a file this way; the view shows that it is collapsed, with its line counts. |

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
5. **Web UI on `wdd` (milestone 1).** Done: `internal/wdd/web`, and the
   parity check with the old web UI (see Progress).
6. **Change over on this host (milestone 1).** Done (D29). One sandbox service on the real
   cache dir (history, review comments, attachments), so that the drafts move
   to `wdd` one time (D14) and the history is the history of today. `wdd`
   serves the web UI on the Tailscale IPs. Remove the old web UI from the
   sandbox, its assets and tests, and `aix browse`. Rewrite `docs/security.md`
   for the new model. Change the skill and `~/AGENTS.md` to the agent socket.
7. **`wdd` on its own workstation (milestone 2).**
8. **Native clients (milestone 3).** Continue from slice A, with the
   workflows of `client-workflows.md`.

## Progress

Servers (`go test ./...`, `cmd/webdiff/split_test.go`):

| Slice | Sandbox RPCs | Hub RPCs | Tests |
|---|---|---|---|
| A: home, diff | `GetInfo`, `ListCheckouts`, `Watch`, `Snapshot`, `ListSessions`, `ListHistory`, git export | `GetHome`, `GetDiff`, `SaveSelection`, `Watch` | snapshot (no change to the checkout, same SHA for the same tree, large files left out), export (fetch only), home, diff (all selections, reset, commit view, saved selection, line numbers), diff with delta |
| B: sessions | `StartSession`, `StreamPane`, `SendKey`, `SendText`, `SendToCheckout`, `ResizePane`, `AttachFile`, `ArchivePane`, `StopPane` | `GetSession`, `StartSession`, `StreamTerminal`, `SendKey`, `SendText`, `ResizeTerminal`, `AttachFile`, `ArchiveSession`, `StopSession` | start, session view, stream, input, stop, history text (private Rex server) |
| C: history, worktrees, commits, review, files | `GetHistory`, `SetHistoryLive`, `CreateWorktree`, `RemoveWorktree`, `RenameWorktree`, `RewordCommit`, `CommitWorkingTree`, `ListAgentComments`, `DeleteAgentComments`, `ReadPath` | `ListHistory`, `GetHistory`, `ForgetHistory`, worktrees, commits, `ListComments`, `SaveComment`, `DeleteComments`, `SendComments`, `GetFile`, `GetRawFile` | legacy drafts move, comments by path, edit of an agent comment, send to a session, files (snapshot and disk), reword, commit what you saw |
| D: aix | | | `aix review` with a hub |

Also done: the agent API on a Unix socket (`agent_socket.go`, `-agent-socket`,
default `<cache dir>/webdiff/agent.sock`, mode 0600): review add, diff, list,
and delete, worktree create, and the history text.

Also done: PRs and issues (`internal/prs`, D27), `SetBranchIssues`,
generated files and renames (D28).

Not done on the servers: `-hub-nodes` on real nodes (needs the workstation).
`-port` runs on this host since the cutover.

Cutover (D29): the old web UI is deleted from `cmd/webdiff` (its pages,
assets, handlers, and tests), with `aix browse`. `webdiff` serves only the
sandbox service and the agent API.

Web UI of `wdd` (`internal/wdd/web`, `cmd/webdiff/split_web_test.go`, the JS
tests in `internal/wdd/web/assets/*.test.cjs`): all pages of the old web UI
(home, diff, commit view, stream and pane, start, files, raw, history), and
all its actions through the hub service, except the `aix` buttons (D26). The
parity check (`~/investigations/2026-12-01-webdiff-web-parity/`) found 17
differences in its first run; all are fixed, expected for two instances side
by side, or intended. The write paths pass in a browser (14 steps). Known
differences: the file view has the github-dark colors and not the palette, and
the pages with no diff are 100–170 ms slower (some sandbox calls for each
page).

## How to run it

On this host (milestone 1), `deploy/install.sh` runs both services as user
units, and `deploy/redeploy.sh` builds and restarts both after a change (see
`deploy/README.md`). The web UI and the hub service are at
`https://<sandbox>.<tailnet>.ts.net/` for the client nodes of
`~/.config/webdiff/env` (`http://` redirects there), and at
`http://127.0.0.1:9420/` on this host. `wdd` runs with `-insecure-same-node`,
so the sandbox can read and change all of it (see `docs/security.md`).

When the workstation is there (milestone 2), on the sandbox:

```
webdiff -sandbox-api-port 9419 -hub-nodes <stable node ID of the workstation> -web-url https://<workstation>.<tailnet>.ts.net [the other flags]
```

On the workstation (find the stable node IDs with `tailscale status --json`):

```
wdd serve -sandbox http://<Tailscale IP of the sandbox>:9419 \
  -port 443 -http-redirect-port 80 -clients <laptop node ID>,<phone node ID> -sandbox-node <sandbox node ID>
```

The workstation needs delta and a git config with `core.pager = delta` for the
look of the diffs (F7); `-git-config` names another file. The clients then
use `https://<workstation>.<tailnet>.ts.net`, and `aix` gets
`hub https://<workstation>.<tailnet>.ts.net` in its config.

For development on one host, with no Tailscale checks:

```
webdiff -sandbox-api-listen 127.0.0.1:9419 -agent-socket off -pull=false
wdd serve -sandbox http://127.0.0.1:9419 -dev-listen 127.0.0.1:9420
wdd ctl home
wdd ctl diff [-color] [-exclude working] worktrees/<name>
```

Use other ports (and another `XDG_CACHE_HOME` for `webdiff`) when the deployed
services run on the same host.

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
| Session (terminal stream, keys, message, restart, stop, new agent, resize) | done, builds; the Mac VM has no Rex, so not run (the Go test covers the servers) |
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
- 2026-12-01: No more tmux (D21). The terminal stream renders only the new
  lines (D19), not the whole scrollback at each change: about 460 ms for
  100,000 lines before.
- 2026-12-01: Milestones (the user's decision): first the split on this host
  with web browsers as the clients and no `aix` (milestone 1), then `wdd` on
  its own workstation, then the native clients. `wdd` serves a web UI from the
  hub service (D22 to D26). PRs and issues in `internal/prs` (D27); generated
  files and renames in `wdd` (D28); `SessionView.spinning`,
  `DiffView.branch_prefix`, `FileView.display_path`. The parity check with the
  old web UI, side by side and read-only, in
  `~/investigations/2026-12-01-webdiff-web-parity/`.
- 2026-12-17: The cutover (D29): `wdd` is the only web UI on this host, on
  port 443 with a redirect from port 80; one sandbox service on the real cache
  dir; the old web UI and `aix browse` are deleted; `docs/security.md` is
  rewritten for the new model; the skill and `~/AGENTS.md` use the agent
  socket. `deploy/split-dev.sh` is gone.
- 2026-12-19: D30: no terminals in the native clients; Rex manages the
  sessions. Deleted `SessionScreen.swift` and `TerminalModel.swift`, and the
  routes to a pane and to a session.
