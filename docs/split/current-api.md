Keywords: webdiff, API inventory, routes, endpoints, split, sandbox service, wdd

# The current API of webdiff (step 1)

This is an inventory of everything that the webdiff server on the sandbox serves
at `105421c` ("Replace the desktop client with aix commands on the pages"). It
is the input to the proto definitions (step 2). Each row has a proposed new home:

- **S**: sandbox service (in `webdiff`). Data, or an action that changes only
  the sandbox.
- **T**: trusted service (`wdd`). Presentation, state of the user, GitHub.
- **C**: client only (SwiftUI app). No server call.
- **A**: agent API on the sandbox (loopback or Unix socket). Agents use it.
  `wdd` does not.
- **X**: drop.

All routes are behind `ownerAuth.middleware` (WhoIs: an untagged node of the
owner of the sandbox) and `safeweb`. `/api/` routes go to the safeweb API mux.
The other routes go to the browser mux.

## Pages (HTML from the sandbox)

The pages put the data in server-rendered HTML. `app.js` reads it back from
`data-*` attributes. The new design sends this data as proto messages. The
"Data in the page" column is the data that the proto messages must carry.

| Route | Params | Data in the page | Handler | New home |
|---|---|---|---|---|
| `GET /` | none | Root dir name and path. Repos developed on main (`-develop-on-main`) with branch and stats. Other repos with "+ worktree" and "+ agent". Worktrees grouped by branch (without `-branch-prefix`), sorted by agent activity, then by creation. Each group has its PR badges and issues. Each worktree has its commit count, a dirty mark, a commit list (SHA, subject, +/-), and "N earlier commits". Session rows under each checkout: live (label, agent, dir, n tag, last used) and stopped (from history, `Live` flag). "other sessions" (all other Rex blocks and tmux panes). Open, copy, and ssh buttons. | `renderHome` | T (view model) from S data |
| `GET /repos/<name>/`, `GET /worktrees/<slug>/` | `changes=<sha,…,working>`, `commit=<sha>` (commit view), `context=full`, `cols=<n>` (delta width, default 120), `n=<1..20>` (session), `agent=<id>` | Heading: title (parent repo for a worktree), branch, PR badge, stats. Toolbar: home, agent button (stream if running, else start), open buttons, "more" menu (+ worktree, + agent, other sessions, files, rename, full context), changes picker (commits with SHA, subject, +/-, working tree with +/- or "no changes", reset flag, commit-view flag), expand all, `aix push` command (GitHub repo, branch, dir, HEAD), remove. Send bar: session n, agent label, `data-github` full or partial, GitHub repo, dir. Selection-reset message. Commit messages (SHA, author, date, body, edit buttons, working-tree entry). For each file: path, delta heading, `aix open` buttons at the first changed line (only if on disk), numstat or binary, and lines (styled HTML from the sandbox pager, with kind, old and new line numbers, and a file-comment anchor). | `renderRepo`, `selectionIndex`, `fileDiff` | T renders from objects that S exports |
| `GET /stream/<kind>/<name>/` | `n`, `agent` | Same heading as the diff page. Restart, stop, and remove buttons. Agent choices. `paneID`, agent session, repo URL for meta. Pi-only prev, next, and toggle-thinking buttons. Key toolbar, attach, message box. Redirects to `/agent…` if no session runs. | `renderRepoStreamPage` | T (view model), C (UI) |
| `GET /pane?paneID=<id>` | `paneID` | Stream page for any Rex block or tmux pane. Shows a diff link if the session maps to a checkout. | `renderArbitraryPanePage` | T |
| `GET /agent/<kind>/<name>/` | `agent=<claude\|pi>`, `n`, `new=1` (lowest free n), `resume=<historyID>` (Pi session) | Starts or finds the session, then redirects with 303 to `/stream…`. A GET with side effects. | `handleStartSession`, `ensureAgentSession` | S (`StartSession`) |
| `GET /file/<kind>/<name>/<path>` | `raw=1` (bytes with a sniffed type), `view=source` (Markdown as source) | Directory listing (dirs first, dotfiles shown), or a file with chroma highlighting, Markdown with goldmark, a placeholder for binary or too-large files. Symlinks that go out of the checkout are refused. | `renderFileBrowser` | S (bytes, listing), T (highlighting, Markdown) |
| `GET /history/` | `kind`, `name` (filter) | Archived sessions, newest first: started, updated, name, branch. | `renderHistoryList` | T from S |
| `GET /history/<id>` | none | Scrollback from terminal-to-html. Resume (Pi: `/agent?resume=`. Others: start an agent and paste the `.txt` URL). Forget. | `renderHistoryEntry` | T from S |
| `GET /history/<id>.txt` | none | Plain-text scrollback (ANSI removed). Agents read it, and "resume" pastes its URL. | `renderHistoryText` | A (or a file path) |
| `GET /app.js`, `/favicon*.svg` | none | Static assets. | | X |

## JSON and SSE API

| Route | Request | Response | Side effects | Callers | New home |
|---|---|---|---|---|---|
| `GET /api/sessions/spinning` | none | `{session: true}` for each spinning `-wd` tmux session and Rex session | none | home page poll | S (in `ListSessions` and `Watch`) |
| `GET /api/sessions/turn-events` (SSE) | none | `data: {kind, name, session, ts}` when a session goes from spinning to idle. Keepalive each 30 s. | none | none now (was the desktop client) | S `Watch` |
| `GET /api/pane/stream?paneID=&repo=` (SSE) | `paneID`, `repo` (optional, for meta) | `{reset, append[]}` then `{drop, keep, append[]}` line deltas of terminal-to-html HTML, with `file://` hrefs changed to `/file/…`. `{meta: html}` when the branch, PR, or stats change. `{error}`. Rex: change signal. tmux: poll each 250 ms. At most one emit each 750 ms. | none | stream page | S raw capture, T emulation and row deltas |
| `POST /api/pane/input` | `{paneID, key?, text?}`. Key allowlist: Left, Up, Down, Right, Escape, Enter, C-t. | `{sent}` | Types in the pane. No `-wd` check. | stream page | S |
| `POST /api/pane/resize` | `{paneID, columns, rows, cellWidthPx?, cellHeightPx?}`, clamped to 20–500 by 5–300 | `{resized, columns, rows}` | Resizes the terminal. Only `-wd` sessions. | stream page | S |
| `POST /api/pane/attach` | `{paneID, name, contentBase64}`, at most 20 MB | `{path, name, bytes}` | Writes `<cache>/attachments/<session>/<ts>-<name>`. Only `-wd` sessions. | stream page | S |
| `POST /api/pane/history-url` | `{paneID}` | `{historyURL}` | Archives the scrollback now | restart modal | S |
| `POST /api/pane/restart` | `{paneID}` | `{historyURL}` | Archives, records the size, kills. The client then opens `/agent…`. | stream page | S |
| `POST /api/pane/stop` | `{paneID}` | `{historyURL}` | Archives and kills | stream page | S |
| `POST /api/comments/send` | `{repo, n, comments[{file, oldLine, newLine, text, author}]}` | `{sent}` | Starts session n if it is not running. Pastes the prompt from `formatPrompt` (it has the absolute path of the checkout). | diff page | T formats, S `SendToSession` |
| `POST /api/worktrees/create` | `{repo, kind, branch, fromMain, pr}` | `{url, path}` (idempotent) | Fetches main from the remote, fetches the PR head to `refs/webdiff/pull/<n>`, runs `git worktree add`, refreshes the stats | diff, stream, and home pages; agents (skill); `~/AGENTS.md` | S, and A for agents |
| `POST /api/worktrees/remove` | `{name}` | 204 | Archives and kills the sessions, `worktree remove --force`, `RemoveAll`, drops the index cache and the review file, prunes all repos | diff and stream pages | S |
| `POST /api/worktrees/rename` | `{name, branch}` | `{url, path}` | Renames the branch and the directory, renames the sessions, moves the branch issues | diff and stream pages | S. The branch issues go to T. |
| `POST /api/commits/message` | `{kind, name, commit: <sha>\|"working", message}`. Needs a JSON Content-Type. | `{rewritten: {old: new}}` | Reword: `commit-tree` chain and `update-ref` with the old value. Working: `add -A` and `commit -s`. | diff page | S, with an expected HEAD or snapshot |
| `POST /api/branch-issues` | `{branch, repo, issues}` | `{issues[]}` | Writes the branch issue store | home page | T |
| `POST /api/history/forget` | `{id}` | 204 | Clears the `Live` flag | history page | S |
| `GET /api/review/list` | `repo` or `path` | `{repo, head, comments[{id, file, oldLine, newLine, text, author, head, created, outdated}]}` | none | diff page (poll each 10 s), `aix review` | S for agent comments, T for user drafts and for `aix review` |
| `POST /api/review/add` | `{repo\|path, author, head, comments[]}` | `{repo, url, head, ids, total}` or `{problems[]}` | Checks the lines against the default diff, then stores | agents (skill) | A |
| `POST /api/review/save` | `{repo, id?, file, oldLine, newLine, text}` | `{comment}` | Stores a user comment. An edit of an agent comment makes it a user comment. | diff page | T |
| `POST /api/review/delete` | `{repo\|path, ids[]\|all}` | `{deleted, total}` | Deletes | diff page, `aix review`, agents | S (agent comments), T (user comments) |
| `GET /api/review/diff` | `repo\|path`, `file` | Plain text: `<old> <new> <kind> <text>` for the default diff | none | agents (skill) | A |

## Background work on the sandbox

| Job | What | New home |
|---|---|---|
| `repostats.Manager` | fsnotify and a periodic rescan of each checkout: branch, all-changes summary, commit list, uncommitted summary, created, broken. Debounced. `Watch` channel. | S |
| `gitindex.Cache` | Private warm index and object dir for each checkout, `add -A` | S (also makes the working-tree snapshots) |
| `pollWdSessions` (1 Hz, tmux) and `rexClient` (events) | Spinning state, turn-end events, history capture (each 15 s while working, at turn end, before a kill) | S |
| `startRepoPuller` | `git pull --ff-only` in each root repo each day | S |
| `prTracker` | maintner long poll and git `ls-remote` poll (public GitHub, then the read-only git proxy) for the PR of each branch | T, with no credentials (GitHub data is not sandbox data) |
| `branchIssues` | User-written issue list for each branch (JSON file). Issues from commit messages ("Updates #123"). | T (the list). T parses the messages from its mirror. |
| `palette` subcommand | Reads the terminal palette into `~/.config/webdiff/palette.css` | C (a theme setting) |

## Laptop side

`aix` stays (D7). The Mac app runs `aix -json` for the GitHub actions.

| Part | Uses on the sandbox | New home |
|---|---|---|
| `aix browse` | The web UI in an isolated Chromium | Keep while the old web UI is there |
| `aix push` | ssh `git upload-pack`, then a push from the laptop | Keep. The Mac app runs it. |
| `aix pull` | Push to the sandbox with ssh | Keep |
| `aix review` | `/api/review/list`, `/api/review/delete` | Keep, but read and delete with `HubService.ListComments` and `DeleteComments` on `wdd` |
| `aix open`, `aix ssh` | ssh, and `zed://` and `vscode://` on the laptop | Keep. The Mac app runs them, or does the same with the host from its config. |
| `aix info`, `aix where` | ssh | Keep |
| VS Code extension | `aix -json` | Keep |

## State on disk (sandbox, `~/.cache/webdiff`)

`repos/` (gitindex), `attachments/<session>/`, `history/<id>.{json,ansi}`,
`review/<kind>-<name>.json`, `pull.json`, the branch issue store, and
`~/.config/webdiff/palette.css`. Worktrees are in `<root>/wt/<repo>/<leaf>`.
PR heads are in `refs/webdiff/pull/<n>` in the user repos.

## Client-side state (`localStorage` in `app.js`)

Open or closed home sections, open commit lists, the excluded changes for each
checkout (the diff picker), the expanded files, and old user comments (moved to
the server). These become client settings or `wdd` state (for example, the
selection for each checkout, so that the Mac and the phone agree).
