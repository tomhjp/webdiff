Keywords: wk, rex, terminal diff viewer, scrollback, osc 133, lua, mobile, design doc, tracker

# wk: Rex for terminals, and diff viewers in the terminal

Status: **experiments, with a first decision (2026-12-19).** Rex manages
the terminals. The native apps stay, without terminals (docs/split D30).
`wk diff` has two views that stay: the full-screen view for review on
the Mac, and the scrollback view for reading on iOS. Which diff view to use
where is still open, and depends on which one the user uses most. See
[Decisions](#decisions).
This doc is the tracker for the goals, the decisions, and the progress.
Change it when a goal or a decision changes, and add a line to the
[log](#log).

Files:

- `cmd/wk/main.go`: the CLI (`wk <name>`, `wk context`, `wk diff`,
  `wk nav`, `wk diff-index`, `wk rex-lua`).
- `cmd/wk/wk.lua`: the Rex actions and the key mode (embedded in the
  binary; `wk rex-lua` prints it).
- `internal/wkdiff/`: the viewer. `git.go` (scopes, private index),
  `pipeline.go` (diff, delta, zip), `sgr.go` (escape sequences, hidden
  characters), `layout.go` (rows, gutters, wrap, marks, index), `view.go`
  (the interactive loop).
- `internal/wkdiff/tuiview.go`, `tui.go`: the full-screen view
  (`wk diff -tui`), and its input (keys, taps, wheel) and drawing.
- `internal/wkdiff/nav.go`: the navigator (`wk nav`), for iOS.
- `internal/wkdiff/comments.go`, `rex.go`: the comment store, and the
  `rex` CLI calls (paste into the agent).
- `internal/wkdiff/work.go`, `github.go`: `wk <name>`, start work on a
  branch, an issue, or a pull request, and `wk context`.
- `docs/wk/dev/rexshot.sh`: a screenshot of `wk diff` as a real Rex
  terminal on this host shows it. `docs/wk/img/`: screenshots.

## Decisions

- 2026-12-19, the user's decision after the experiments below:
  - Rex manages the terminals, on the Mac and on iOS. The native apps keep
    the diff, the files, the review, and the GitHub workflows, but have no
    terminals (docs/split/README.md, D30).
  - The full-screen view (`wk diff -tui`) is the diff viewer and
    reviewer **on the Mac**. Its scrolling by whole rows is acceptable
    where the program runs near the screen.
  - The scrollback view (`wk diff`) is the diff viewer **on iOS**: Rex
    scrolls it on the phone. Since 2026-12-19, iOS starts in the
    [navigator](#the-navigator-wk-nav-for-ios), which opens one file at
    a time in the scrollback view.
  - `wk_diff` picks the view from the app's platform: iOS gets the
    scrollback view, the Mac gets the full-screen view, both in a split
    beside the agent. `mode=` and `settings.mode` change the view, and
    `placement=tab` opens a new tab.
  - More experiments with the diff views, which depend on use.
- Tried and dropped: floating layers for controls (iOS shows each layer
  on its own page), and DEC smooth scroll (Rex for iOS does not animate
  mode 4).

## Goal

The first goal (now changed by the [decisions](#decisions)): a much
smaller webdiff, with Rex as the only UI, on the Mac and on iOS. No web
app, no SwiftUI apps, no `wdd`. What webdiff adds to Rex is:

1. **`wk diff`**, a diff viewer in a terminal block. This is the hard
   part, and the first goal.
2. **Rex Lua extensions** (`cmd/wk/wk.lua`): actions and key modes that
   give the terminal the controls of webdiff.
3. **The `wk` CLI**: small opinionated automation, such as "new
   worktree with an agent", "remove worktree and its sessions".
4. **A small sandbox API**, mostly to serve git data for the diff on the
   laptop.

## Requirements

Status: **set** (agreed), **proposed** (agree or change), **open**.

### Diff viewer

| ID | Requirement | Status |
|---|---|---|
| D1 | Fast. The viewer works on local data: a local repo, or a local mirror of the sandbox (laptop). Scrolling never waits for the network or for a process. | set |
| D2 | It shows the diff in the style of the local git config: the `core.pager` delta config (colors, syntax theme, line numbers, word diff). | set |
| D3 | Smooth scrolling, with partial lines, with trackpad and touch momentum. | set |
| D4 | Desktop: about the same keys as rexdiff (j/k, ctrl+d/u, ]/[ change, files, scopes, q). | set |
| D5 | Mobile: a layout for a narrow phone screen that is close to the webdiff diff page: file headings, a line-number gutter, add/delete backgrounds across the full width, wrapped lines that keep the gutter column. | set |
| D6 | Scopes: uncommitted (with untracked files that are not ignored), branch (merge base to working tree), last commit. Later: last agent turn, a selection of commits. | proposed |
| D7 | The viewer never changes the repo: no real index change, no refs. | set |
| D8 | On the laptop, text from the sandbox is hostile. Only local git and the local delta add escape sequences. Control and bidi characters in sandbox text show as visible marks (`<U+001B>`). | set |
| D9 | Review comments and "send to agent", as webdiff and rexdiff do. | open (phase 3) |

### Rex and the CLI

| ID | Requirement | Status |
|---|---|---|
| R1 | Rex config in Lua does only the Rex part: actions, keys, layout. The logic is in `wk`, so that a person can also run it by hand. | set |
| R2 | The same `wk.lua` works on the Mac server and on the sandbox server. | proposed |
| R3 | Actions: open the diff, jump to a file (palette), new worktree with an agent, remove worktree and its sessions, open the diff of the agent beside you. | proposed |

### Security

The model of [docs/security.md](../security.md) stays: the sandbox is not
trusted, and it must not get more reach through wk.

| ID | Requirement | Status |
|---|---|---|
| S1 | The laptop opens all connections to the sandbox. The sandbox API is on the Tailscale IP of the sandbox with a node allowlist (as the sandbox service today). | set |
| S2 | The laptop runs git on sandbox objects with the safety settings of `internal/wdd/git.go`: no hooks, no filters, no textconv, no ext diff, fsck on fetch. | set |
| S3 | The Mac app must not use Lua from the sandbox. Checked on 2026-12-18 (app 1.0.2-snapshot.2456): the Mac app does not run sandbox actions or key bindings (`~/investigations/2026-12-18-rex-remote-trust`). Test again after Rex updates. | set |
| S4 | Keep Rex "Remote Control" off on the Mac. wk must not need it. | set |

## Architecture

```
 Mac (trusted)                                 sandbox (not trusted)
┌───────────────────────────────┐             ┌──────────────────────────────┐
│ Rex for Mac                   │   ssh       │ rex server                   │
│  ├ sandbox session (agent) ───┼────────────▶│  ├ agent blocks (pi)         │
│  └ local session              │             │  └ wk diff --layout mobile   │
│     └ wk diff (local) ────────┼─┐           │      (for iOS)               │
│ Mac rex server + wk.lua       │ │  git      │ wk serve (phase 2):          │
│ git mirrors, local delta      │ └──────────▶│  snapshot (private index),   │
└───────────────────────────────┘  fetch      │  git upload-pack             │
 iPhone: Rex for iOS ─────────────────────────▶ (same rex server)            │
                                              └──────────────────────────────┘
```

- **Laptop**: `wk diff` runs on the Mac, in a block of a local Rex
  session. It asks the sandbox for a snapshot of the checkout, fetches the
  objects into a local bare mirror, and renders with the local git and
  delta. It does not trust any byte from the sandbox (D8, S2).
- **Mobile**: iOS has no local programs, so `wk diff` runs on the
  sandbox, in a block next to the agent. The sandbox renders, and Rex
  shows the terminal. The phone trusts the sandbox for this view only as
  much as it trusts any sandbox terminal.
- **Sandbox API** (phase 2): only the snapshot and the git transfer. The
  current sandbox service already has both (`Snapshot` and
  `/git/<repo>.git`, `cmd/webdiff/sandbox_export.go`). The first version
  can use it as it is.

### The diff viewer: scrollback rendering

A full-screen TUI (rexdiff, less) redraws whole rows, so it cannot scroll
by pixels (D3). Only the terminal's own scrollback can, and Rex has a
"Smooth Scrolling" setting for it. So `wk diff` does not use the
alternate screen:

1. It computes the diff and lays it out for the exact width of the pane.
   It wraps lines itself, so that one output row is one terminal row.
2. It clears the screen and the scrollback, and prints all the rows.
   Rex keeps them in its scrollback (about 64 MiB, which is about 100,000
   rows). Trackpad, touch, momentum, find (cmd+f), selection, and copy
   mode are all native Rex.
3. It puts an OSC 133 prompt mark (`ESC ] 133 ; A`) on each file heading
   and on each hunk after the first of a file. Rex's
   `client.prompt.next` and `client.prompt.previous` (cmd+down and cmd+up)
   then jump from change to change.
4. It writes an index of the rows (files, hunks) to
   `$XDG_RUNTIME_DIR/wk/diff-<block>.json` (or `$TMPDIR`). Lua actions
   read it with `wk diff-index`, for example to jump to a file from the
   command palette: `client.scroll.top`, then
   `client.scroll.lines{count=row}`. `wk diff-index -after N` waits for
   a new render, because Lua in a config file has no `rex.sleep`.
5. It stays in the foreground, in raw mode, for the keys that need it: `r`
   (render again), `u`/`b`/`c` (scope), `l` (layout), `g`/`f`/`t` (the
   [fuzzy finders](#fuzzy-finders-and-test-files)), F1/F2 (the previous
   and the next file), `T` (the full-screen view), `q`. It renders again
   when the pane changes size. It checks the checkout every 2 seconds, and
   shows "changed" in the title when the diff is old. It does not render
   again by itself, because that would lose the scroll position.

Navigation keys are a Rex **key mode** (`wkdiff`) that maps keys to the
client's own scroll actions, so they do not go through Lua or the program:

| Key | Action |
|---|---|
| j / k | `client.scroll.lines` ±1 (shift: ±5) |
| ctrl+d / ctrl+u | `client.scroll.pages` ±0.5 |
| space / shift+space | `client.scroll.pages` ±1 |
| shift+g | `client.scroll.bottom` |
| ] / [ | `client.prompt.next` / `client.prompt.previous` (change) |
| n / shift+n | the same as ] and [ |
| r, u, b, c | `wk_diff_refresh`: type the key into `wk diff`, wait for the render, show the top |
| q | `wk_diff_close`: close the pane and leave the mode |
| escape | leave the mode |

Keys that the mode does not bind go to `wk diff` (the mode is not
exclusive). The mode does not bind g and f, so that they open the fuzzy
finders of `wk diff`; `wk_diff_files` (pick a file in the palette) is
still in the command palette.

### Fuzzy finders and test files

Both views (the scrollback view on iOS, and the full-screen view) have
these. The code is `picker.go` and `fuzzy.go`.

- **Test files are folded at first**: Go tests, `.test.*` and `.spec.*`
  files, Python `test_*.py`, and files in `testdata`, `test`, `tests`, and
  `__tests__` directories (`isTestFile`). A folded file has the same tall
  heading as an open file, with "folded", and nothing under it. A file that you open stays open when the diff renders again.
  The file that the navigator asks for (`-focus`) opens.
- **Fuzzy finders**: a query row and the list of matches, as in fzf. Each
  word of the query must be in the text with its letters in order; a word
  with an upper case letter matches the case. Matches with letters side by
  side and at the start of words come first. Type to filter, up/down
  (ctrl+p/n, tab) to select, return to act, esc to close. A tap on a
  match acts on it.
  - **g**: the files. Return opens the file and shows its heading at the
    top.
  - **f**: the lines of the diff (added, removed, and context), with the
    file and the line number. Return opens the file and shows the line a
    third of the way down the screen.
  - **t**: the files, with ▸ for a folded file. Return folds all the files
    that match, or opens them if they are all folded. For example `t`,
    `test`, return opens all the test files.
- The full-screen view shows the finder in place of the body. The
  scrollback view shows it on the alternate screen, which takes the whole
  pane, so the scrollback stays as it is. After return, the scrollback view
  renders again if the folds changed, and asks the app to scroll to the
  file or the line (Remote Control: `client.scroll.top`, then
  `client.scroll.lines`). Without Remote Control it cannot scroll. After
  t, it shows the first file that opened.
- **F1 / F2**: the previous and the next file. The full-screen view goes
  from the file at the top. The scrollback view cannot know where you
  scrolled to, so it goes from the file that it showed last (the file of
  the navigator, g, t, or the last F1/F2), and from the top at first. A
  key press puts the app at the bottom, so it scrolls with one
  `client.scroll.lines` up from the bottom (one round trip, as
  prompt-marks does). The keys of the iOS key bar go to the program. From
  a keyboard that goes through the Rex keymap, `wk_prompt_previous` and
  `wk_prompt_next` send F1 and F2 to a wk diff pane (label `wk-diff` or
  `wk-file`), and do the prompt jump in other panes.

### The diff pipeline

For a base and a target (commits or trees):

1. `git diff --no-color` gives the text, the kind, and the line numbers of
   each line (canonical).
2. `git diff --color=always`, split into files and given to the local
   pager with `--color-only` (delta) in parallel, gives the styles.
   `--color-only` keeps one output line for each input line, so the two
   outputs zip by line number. No terminal emulator is necessary.
3. A small parser keeps only SGR (`CSI … m`) and erase-line (`CSI K`, for
   the background fill). The visible text of each styled line must be the
   canonical text. If it is not (for example a file has an ESC byte), the
   line shows the canonical text without styles, with marks for hidden
   characters (D8).
4. The layout gives each body line a gutter and the code, and wraps the
   code to the width:
   - **desktop**: the delta gutter (`12 ⋮ 13 │`) as delta made it. A
     continuation row has a blank gutter.
   - **mobile**: a compact gutter with one number (the new line, or the
     old line for a deletion) and a `+`/`-` mark. Code wraps with the
     gutter kept.
   - Our own file headings and hunk headings, so that the marks and the
     index are exact. A file heading is a tall band, so that it is easy
     to see: a half-row edge (`▄`), the status, the name and `+a −d`,
     the directory (and `← old name` for a rename), and a half-row edge
     (`▀`). A folded file has a heading of one row. Each hunk heading
     shows the name of the file at the right, so that a screen in a long
     file shows which file it is. Rex cannot show bigger text: it drops
     double-height lines (`ESC # 3`, `ESC # 4`), double-width lines, and
     the kitty text-size sequence (OSC 66, with its text), tested
     2026-12-19.

The private index is `internal/gitindex`, the same as webdiff: a copy of
the index, `add -A`, `write-tree`, with the objects in a private object
directory. The first copy (and the copy after HEAD changes) is a copy of
the real index, which has the stat data, so `add -A` reads only the
files that changed. Before 2026-12-19 it was `read-tree HEAD`, which has
no stat data: `add -A` then read each file again, which took 7 s in corp
when a pane opened in a new checkout, or after each commit.

## The navigator (`wk nav`, for iOS)

A full-screen view (taps, a heading row) of the changes of the branch,
which opens the diff of one file at a time in a split, in the scrollback
view, so that Rex scrolls it.

- **One list**: **▾ ● Uncommitted** (if there are uncommitted changes)
  with its size, then each commit (newest first, without merges, at most
  200): its full subject, on more than one row if it is long, and a row
  with its short SHA, its age, and its lines. Under each change, its
  files, with their status and lines. For a commit, the first file is
  `/COMMIT_MSG` (see below). A tap on a change shows or hides its files
  (▾ or ▸). The three newest changes show their files when the navigator
  first sees them; the others start hidden. The files come from one
  `git diff` without colors (`ListFiles`); the files of a commit are
  kept, and the uncommitted files are read again at each load.
- A tap on a file shows the diff of its change in the **file pane**,
  from that file: a split below the navigator on a narrow screen (the
  navigator keeps 35%), else at the right (40%).
- **File pane** (`wk diff -focus <path> -scope … [-commit]`, label
  `wk-file`): the whole diff of the change, which starts at the heading
  of the file. The full-screen view puts the heading at the top. The
  scrollback view asks the app to scroll to it (`client.scroll.top`, then
  `client.scroll.lines`), which needs Remote Control; without it the view
  stays at the end. The navigator reuses the pane: it writes a `Request`
  (`RequestPath`) and types `o` into it. If only the file changed, the pane
  does not compute the diff again: it only scrolls. The pane writes its
  state (`PaneState`, `PaneStatePath`): its mode, and the file at the top
  of its view. The navigator reads it every 300 ms, marks that file in
  the list (under the change of the pane), and scrolls the list to it.
  The full-screen view knows the file at the top. The scrollback view knows only the file that it
  scrolled to: the app scrolls it and does not tell (see
  [Sticky headings](#sticky-headings-in-the-scrollback-view)). When the
  full-screen view switches to the scrollback view, the scrollback view
  starts at the file that the full-screen view showed.
  `wk diff -file <path> [-old-file]` still shows one file only.
- **Read / ✎ Comment**: a row in the navigator, when a file pane is open.
  It types `R` or `C` into the pane, which asks for the scrollback view
  (read) or the full-screen view (comment: tap a line to comment). They ask
  for a mode, and do not switch it (`t` switches, for a keyboard), so an
  old idea of the mode in the navigator cannot switch it back. The
  full-screen view also has a **◂ Read** button. Both views read one
  stdin, and the switch keeps the process and the diff.
- Opening the navigator, opening a file, and a mode button move the focus
  to that pane.
- **Images**: a binary image file (png, jpeg, gif, webp, bmp, tiff) in the
  file pane shows its old and new image (size, format, bytes), drawn with
  half blocks: text in the scrollback, so Rex scrolls it, at two pixels a
  cell. Sharp images would need kitty graphics (not tried on iOS).
- Without Remote Control, a new file pane shows the end of the diff: a
  program cannot move the view of the scrollback (Q4), except with Remote
  Control on in the app (see
  [Remote Control](#remote-control-an-experiment-since-2026-12-19)).
- Taps in a full-screen pane open the iOS keyboard. Settings › Keyboard ›
  Open Keyboard Manually stops that; the keyboard button then opens it.
- **Heading row**: the branch, the size of all its changes (merge base to
  working tree), **Send n ▸** when there are comments (pastes the review
  into the agent's pane), and **✕** (closes the navigator and its file
  pane). A tap on the rest of the row scrolls the list to the top.
- The navigator loads again when HEAD, the merge base, or the working
  tree changes (every 2 seconds). HEAD is necessary: a commit does not
  change the merge base or the tree of the working tree.
- Commit messages: as in Gerrit, the diff of a commit (`wk diff -scope
  commit`, without `-file`) has the file `/COMMIT_MSG` first: an added
  file with the message only (no parent, author, or dates, as Gerrit
  has). It has line numbers, and you can comment on its lines.
  It does not count in the size of the commit.
- Keys: j/k, t (mode of the pane), r, q.
- `wk_diff` opens it from iOS (`mode=nav`).

## Remote Control (an experiment, since 2026-12-19)

The iPhone shows each pane as its own page, at the full size of the
screen. Which page shows is the state of the app: a program can change the
focus of the session (`session.focus_block`), but the app does not follow
it. Only the app's own actions change the page or the scroll position. With
Remote Control on in the app (Settings › General › Client Info), a program
can ask the app to do them (`client.perform`). The user turned it on to try
it, knowing the risks (docs/security.md, Known limits).

- `wk_diff` gives `-client <ctx.client_id>` to wk. Without Remote
  Control each call fails with "refused", and wk works as before.
- The navigator shows itself when it starts, and shows the file pane when
  it opens a file or changes its mode. The app has no action to focus one
  pane, but `client.perform` takes a `block_id` for the action to start
  from: `rexClient.show` does `pane.focus_next` from the block before the
  pane in the layout. The focus of the session is not a sign of the page:
  `session.focus_block` changes it and the app does not follow, so with an
  app wk does not set it (an earlier version stopped at once because it
  had set the focus itself).
- `client.scroll.top` works only on a pane that the app shows ("isn't
  available here right now"), so the file pane tries it for some seconds
  after each render.
- The scrollback view does `client.scroll.top` on its own block after each
  render (`-client`), and then `client.scroll.lines` to the heading of the
  `-focus` file, so a file opens at its start.
- Tested 2026-12-19 from the sandbox: `pane.focus_next` moved the app's
  focus; `client.scroll.top` and `client.scroll.bottom` on a block
  answered "performed". A tap on a file in the navigator showed the file
  pane on the phone.
- The client ID of the app changes each time the app connects again (for
  example after it was in the background). wk keeps the app's label,
  platform, and principal (`appRef`): the Tailscale node and user, or for
  a paired device (rex pair) the name of the pairing, which is its only
  ID. It finds the new connection when a call fails with `not_found` or
  `client_unavailable`. If no connection has the same principal, but
  exactly one connected app has the same label and platform, wk uses it:
  it is the same app on another way in (Tailscale first, rex pair after).
- wk gets the label, platform, and principal from `client.inspect` on the
  ID that it gets, so that ID must be current. The navigator can run for
  days, so it does not give its `-client` to a file pane. It finds the
  connection of the app now (`currentID`), and gives that ID in `-client`
  and in each request (`Request.Client`). Before 2026-12-23 it gave its
  own `-client`: after the app connected again, a new file pane could not
  find the app, and stayed at the bottom of the diff.
- The panes that wk opens log to `$XDG_RUNTIME_DIR/wk/wk.log`.
- Remote Control is for the whole app, for each action. Ask Superlogical
  for a list of allowed actions, or a question before each one.

## Sticky headings in the scrollback view

Wanted (2026-12-19): the heading of the current file always on the screen,
as in the web diff page, and the navigator follows the file you scroll to.
Both need the row at the top of the app's view, and Rex does not give it:
each app scrolls its own copy of the scrollback, and no API, event, Lua
function, or iOS action tells the program the scroll position. Floating
layers (iOS shows each layer on its own page) and mouse reporting (it
takes the scroll gestures) do not help. What can work:

1. A Rex feature: a sticky prompt mark. The app pins the row of the last
   OSC 133 mark above the top of the view while you scroll in the output
   after it, as VS Code's terminal does ("sticky scroll"). wk puts a
   mark on each file heading. The best one: smooth, no round trip.
2. A Rex feature: an event or an action result with the top row of the
   view. wk can then put the file in the title (the pane header), or in
   a bar pane, and tell the navigator. It lags by a round trip.
3. Without Rex: the name of the file on each hunk heading (done), or a
   label of the file each screen height.

## The full-screen view (`wk diff -tui`, for the Mac)

The scrollback view cannot keep a row on the screen, act on a tap, or keep
its place when it renders again. Floating layers did not help: iOS shows
each floating layer on its own page (tried 2026-12-19, removed). So the
experiment is a full-screen view that draws and scrolls the diff itself,
to feel how much row-by-row scrolling over the network costs.

- The rows are the same as in the scrollback view (`Render`, without the
  OSC 133 marks), with a meta for each row (line, file heading, file in
  the summary, comment), for taps.
- **Heading row** (always on the screen): **Diff** / **Comments n** (the
  two views), **Collapse** / **Expand** (all files), **↻ changed** when the
  checkout changed, and the place in %. A tap on the rest of the row goes
  to the top.
- **Sticky file heading**: the first row of the body is the title row of
  the heading of the file at the top. A tap on it folds the file. A tap on a folded heading
  opens it. A tap on a file in the summary goes to it.
- **Tap a line** (or its comment): a comment box at the bottom of the
  screen, with the line, **Save**, and **✕**. Return saves. The comment
  shows under its line at once, and the view keeps its place.
- **Comments view**: the list, ✕ to delete, a tap on a comment goes to its
  line, **Send to agent** pastes the review into the agent's pane (the pane
  that you opened the diff from) and focuses it.
- **Scrolling**: one row for each wheel step (`-wheel N` changes it). All
  inputs that are already here go into one frame. A frame that only
  scrolls moves the rows with a scroll region (DECSTBM and SU/SD) and
  draws only the new rows, in one synchronized update (mode 2026).
- **Keys**: j/k, ctrl+d/u, space/pgup/pgdown, home/end (or G), ]/[
  (change), }/{ or F1/F2 (file), tab (view), z (fold all), T (the scrollback
  view), r, u/b/c (scope), l (layout), q.
- **g**, **f**, **t**: the [fuzzy finders](#fuzzy-finders-and-test-files),
  in place of the body. Test files are folded at first.
- `wk_diff` opens this view from the Mac, and the scrollback view from
  iOS (`mode=` and `settings.mode` change it).
- For the Mac it must run on the Mac, on a local mirror (phase 2), and
  with `wk.lua` in the Mac's own Rex config: the Mac app does not use
  the sandbox's config.

### Why it scrolls by whole rows

A program owns the cells of the screen, not its pixels: the terminal
protocol says which character is in which cell, and the app on the phone
decides the pixels. There is no sequence for "this row 7 px lower". Also
the program is on the sandbox and the pixels are on the phone, so each
smooth frame would be a round trip, and a swipe comes as wheel steps with
no pixel distance or speed. Rex has cursor shaders only, set in the app,
not by a program. What was tried:

- **DEC smooth scroll (mode 4)**: a VT100 animated the scroll of a region
  when mode 4 was on. Rex knows the mode (DECRQM answers "reset"), but Rex
  for iOS does not animate it (tried 2026-12-19 with a `-smooth` flag that
  scrolled with IND and RI; removed).
- **kitty graphics**: Rex's terminal on the sandbox answers the kitty
  graphics query with OK. A program could draw rows as images, move them
  by pixel offsets inside the cells, and follow a drag in pixels (mode
  1016), at the cost of the font, the selection, find, and a lot of work.
  Not pursued: a `wk probe` command for it was removed with the decision.

## iOS controls in the scrollback view (analysis)

Wanted: tap a gutter line to comment, a collapse/expand-all button that is
always visible at the top, tap the top to scroll to the top.

What the scrollback design permits:

1. Rows in the scrollback cannot change. `wk diff` can only add rows at
   the end, or clear and print all again.
2. The scroll position belongs to the app. `wk diff` cannot read it or
   set it, and a new print goes to the bottom.
3. Only an action that a person starts (a key, the palette, a key-bound Lua
   action) can scroll, with `rex.client.queue`. Things that the sandbox
   starts by itself (`rex do`, event handlers) cannot, unless Remote
   Control is on in the app.
4. Mouse reporting gives screen positions, not scrollback rows, and
   probably takes over touch scrolling. OSC 8 links are on the cells, so
   they work at any place in the scrollback, and Rex sends
   `terminal.url_clicked` (with the URL) to the server.

Plan for each control:

- **Tap the gutter to comment.** (Does not work: see Q8.) Each gutter number is an OSC 8 link
  (`wk:c/<id>`). `wk diff` watches `rex events` for `url_clicked` in
  its block, and runs `rex do wk_comment …`, which asks for the text with
  `rex.ui.input` in the palette (it works from `rex do`). The comment shows
  under the line at the next render. Until then the count is in the title
  (the pane header). Another way: select lines, and use
  `terminal.selection_copied` (the text has the gutter numbers).
- **Collapse/expand all, always visible.** Nothing stays fixed in a
  scrolling pane. Use a second pane with one row above the diff (`wk
  bar`, buttons as links or mouse taps, safe because it does not scroll),
  or custom keys on the iOS key bar that the `wkdiff` mode maps to
  actions. Collapse all fits on the screen. Expand all needs a scroll to
  the top (point 3).
- **Tap the top to scroll to the top.** iOS does this for its own scroll
  views when you tap the status bar. It depends on Rex (Q11).

Two things would remove most of the limits: Rex lets an action or a
`url_clicked` handler scroll the app that clicked (a feature request), or
Remote Control is on in the iOS app (then the sandbox can also open URLs
and change settings in the app).

## Rex Lua extension points

From the review of the stream page features (Rex session of 2026-12-18).
Most of webdiff's terminal page is in Rex already:

| webdiff feature | In Rex |
|---|---|
| Jump to bottom | `client.scroll.bottom` (cmd+end) |
| Prev / next message | F1 / F2, or **wk: Previous Prompt** / **wk: Next Prompt** ([below](#previous-and-next-prompt)) |
| Attach a file | Insert File / Insert Photo (`pane.insert_file`) |
| Message box | iOS Compose Input (`client.composer.open`) |
| Working/done status | OSC 7501 (pi has it): tab dots, notifications |
| Restart / stop | `/new` in pi; close the tab |
| Open the diff | `wk_diff` action (this doc) |
| New worktree, remove | `wk <name>` ([below](#start-work-wk-name)); remove is planned (`wk wt rm`) |

Facts about Rex Lua that the design uses:

- The server that owns the config runs the actions. The Mac app uses the
  config of its own local server, and `rex.exec` in a Mac action runs on
  the Mac. `rex.exec.session` runs a command on the host of the session.
- `rex.ui.pick` and `rex.ui.input` ask in the command palette (Mac and
  iOS).
- `rex.client.queue(action, args)` asks the client that ran the action to
  do one of its actions (scroll, enter a mode). It needs no Remote Control
  when a person ran the action. From `rex do` with no `-C`, the action runs
  but the client actions are not delivered.
- Key modes (`mode/key`) are active only after `client.mode.enter`.
- `rex.sleep` and `rex.wait` are missing in a config file (only in
  scripts). An action waits with a blocking `rex.exec`.
- The API calls of an action go to the server that owns the action's
  session. So a Mac action in a sandbox session makes its blocks on the
  sandbox (Q3).
- The client that made a block owns its size. To resize a block from the
  CLI, take it with `session.own_block` and resize in the same connection
  (`docs/wk/dev/resize.lua`).

## Start work (`wk <name>`)

`wk <name>`, in a pane in a repo or a managed worktree, starts work on a
branch, as **+ worktree** in webdiff does. For iOS now (it runs on the
sandbox, and the app switches only with Remote Control):

1. The branch:
   - A topic (letters, digits, and dashes) gives `tomhjp/<topic>`
     (`-prefix`). A name with a slash is the branch itself. Other names
     are an error. A name that is a subcommand (`diff`, `nav`, `context`)
     is the subcommand: write it as `tomhjp/diff`.
   - An issue or a pull request: `123`, `#123`, `owner/repo#123`, or a
     GitHub URL. wk asks `gh` for a pull request and an issue at the same
     time (about 0.2 s). The local repo of a GitHub repo is the repo of
     the current directory, or a repo beside it, in the current
     directory, or in the code directory (`-root`, `$WK_ROOT`, default
     `~/ai`) with that remote, so `wk <url>` works from anywhere.
   - A number is of the repo of the current directory. If there is no
     repo here (or it has no GitHub remote), or the repo does not have
     the number, wk tries the fallback repos in order (`-repos`,
     `$WK_REPOS`, default `tailscale/corp,tailscale/tailscale`). It asks
     all of them at the same time, and takes the first in that order that
     has the number.
   - A topic or a branch with no repo here uses the first fallback repo.
   - A pull request: its branch, which tracks the branch of the remote.
     If the remote does not have the branch at the head of the pull
     request (a fork, or a deleted branch), it is `review/pr-<n>` from
     `refs/pull/<n>/head`, as webdiff makes it.
   - An issue: the branch that has the issue in its context, if there is
     one (so a second `wk <issue>` goes back to it). Else a new branch
     `tomhjp/<topic>`, with a topic from a small model (Claude Haiku on
     Aperture, a direct Messages API call: about 0.4 s; `WK_LLM_URL`,
     `WK_LLM_MODEL`). The model gets the title and the start of the
     description, and only gives the name. If it fails or takes more
     than 4 s, the topic comes from the title. The fetch of main runs at
     the same time. A taken name gets `-2`.
   - wk records the issue or the pull request in the context of the
     branch, and the agent gets it (see [Branch context](#branch-context)).
2. The worktree: wk makes it with `internal/worktree`, the code that
   webdiff's **+ worktree** uses, and does not need webdiff. It fetches
   main and the branch (or the pull request) in one git fetch, and makes a
   new branch from the latest `<remote>/main`, or checks out the branch if
   it exists (local or on the remote).
   The worktree is at `<root>/wt/<repo>/<leaf>`, where `<root>/<repo>` is
   the main repo of the current directory, so `<root>` is webdiff's code
   directory if the repo is directly in it. The web UI shows the worktree
   after its next scan (up to 30 s). A worktree that exists is used as it
   is.
3. The session: a new Rex session with webdiff's name for agent session 1
   (`<slug>-wd`), so webdiff shows it as the agent of the worktree and
   kills it when it removes the worktree. The first pane runs the agent
   (`-agent`, default `pi`) in a login shell, and a login shell stays after
   the agent stops. Its block label is the agent name and its window label
   is `<agent> · <dir>`, as webdiff makes them.
4. The diff: a pane beside the agent, with the label `wk-diff` (so
   `wk_diff` finds it), that does not take the focus: `wk nav -background`
   for iOS, `wk diff -tui` for other apps.
5. The switch: `client.perform` of `session.select` on the app that owns
   the pane of wk (`-client` to choose another). Without Remote Control
   the app refuses, and wk tells you the session to open. The palette
   action needs no Remote Control (below).

**wk: Start Work…** (`wk_work`) in the command palette asks for the name
(`rex.ui.input`), and runs `wk -json -switch=false -client <app> <name>`
in the directory of the focused pane (or `~`). Then it switches the app to
the session with `rex.client.queue("session.select")`, which works without
Remote Control because a person ran the action. `name` and `agent` can be
args of the action (`rex do wk_work name=123`). The server runs actions
with a small PATH, so the action gives wk the directory of the wk binary
(`go install` puts `gh` there too) and the PATH of a login shell, or
`settings.path`. `settings.work_key` binds a key to it; there is no
default key. `wk -json` prints `{branch, path, session, session_id}`.

**Ask only.** With no name, or with `corp`, `oss`, `tailscale`, or `tb`
(`-ask-repos`, `$WK_ASK_REPOS`: `name` or `name=directory`), wk opens a
new session to ask questions in the main repo: `~/ai/<repo>` (`oss` is
`~/ai/tailscale`), or for no name the main repo of the current directory
(or the first fallback repo). It makes no worktree and opens no diff
pane: you want an agent in the repo, and do not intend to make changes.
It is always a new session, with the first free number of the repo's
agent sessions as webdiff numbers them (`corp-wd`, `corp-wd2`, ...), and
webdiff's window label (`pi #2 · ~/ai/corp`). In the palette, submit an
empty name (cancel does nothing).

If the session is open already, wk only switches to it. wk does not give
pi a session ID as webdiff does, so webdiff's history shows the session
but cannot resume the conversation. Use `pi -c` or `/resume` in the
worktree: pi keeps its sessions by directory.

A Mac version is planned: it will run on the Mac (so it needs no Remote
Control), and work somewhat differently.

Times on the sandbox (corp, from the command to the session): a new
branch for an issue 2.6 s, a pull request 2.4 s, the same issue again
0.3 s. Most of it is the git fetch from rogitproxy (about 1.2 s).

### Branch context

The issue or the pull request of a branch is in the git config of the
repo: `branch.<name>.wk-issue`, `wk-pr`, and `wk-title`. Git does not
track it and needs no ignore rule, it is there for each worktree of the
branch, and `git branch -D` removes it. `wk context` prints a text for the
agent: the issue, its title and URL, how to refer to it in commit
messages ("Updates #123", "Fixes #123", or `owner/repo#123` for an issue
of another repo), and the `gh` command to read it. The pi extension and
the Claude Code hook in `agent-context/` give the text to the agent when
it starts (pi: before each run, in a `<branch_context>` section of the
system prompt). Tested: pi and Claude Code in a new worktree for an
issue both said which issue it was, and the trailer.

## Previous and next prompt

pi marks each user message and each assistant message with OSC 133 `A`.
In fullscreen mode pi draws its own transcript and jumps between the marks
itself. In regular mode pi takes the marks out (Rex drops the "working"
status at a prompt mark), so the app has nothing to jump to. The pi
extension in `prompt-marks/` puts the marks back on the user messages
and the final answers,
keeps the status, and binds F1 and F2 in pi to the jump in both modes
(prompt-marks/README.md).

The actions `wk_prompt_previous` and `wk_prompt_next` (**wk: Previous
Prompt**, **wk: Next Prompt**) do the jump from the command palette: on
the primary screen they queue the app's jump (no Remote Control: a person
ran the action), and on the alternate screen they send `args.key` to the
program. `wk.lua` binds F1 and F2 to them (`prompt_keys`, or `false`), for
a keyboard that goes through the keymap.

- Q10 answered (2026-12-20): the keys of the iOS key bar go to the
  program, not to the Rex keymap (F1 printed `^[OP` in a pane that does
  not read its input). So on iOS the key bar's F1 and F2 reach pi, and
  the extension asks the app to jump (`client.perform`, which needs
  Remote Control).
- Tested on iOS: the palette jump goes to `133;A` and `133;P` marks, and
  skips secondary marks (`k=s`). Only the secondary marks keep the
  "working" status, so the extension sends the status again after each
  mark.
- A Lua key handler (`rex.bind(key, fn)`) cannot queue client actions
  ("a key handler cannot queue client actions"), so the keys are bound
  to actions, not to functions.

## The wk CLI (planned)

| Command | What |
|---|---|
| `wk diff [dir]` | The viewer (phase 1). |
| `wk <name>` | Done: see [Start work](#start-work-wk-name). |
| `wk wt rm [dir]` | Remove the worktree and its sessions (with `setsid`, because it kills the session that runs it). |
| `wk serve` | Phase 2: the sandbox API (snapshot and git), if the sandbox service is too large. |
| `wk sync <checkout>` | Phase 2, laptop: snapshot and fetch into the mirror. `wk diff --remote` calls it. |

## Plan

1. **Phase 1, the viewer (now).** `wk diff` on a local repo: the
   pipeline, both layouts, the marks, the index, the keys, the resize, the
   watch. `rex/wk.lua` with the mode and the actions. Test on the
   sandbox with `rex capture`, then on iOS and the Mac by hand.
2. **Phase 2, the laptop.** `wk diff --remote <sandbox>:<checkout>`
   with a local mirror, on the current sandbox service. Open it from a Mac
   action in a local session.
3. **Phase 3, review.** Comments on lines, and send to the agent.
4. **Phase 4, the CLI.** `wk <name>` (done for iOS), `wk wt rm`, and
   their actions.

## Open questions and things to test on the devices

- Q1. Does `client.prompt.next` put the mark at the top of the view? Does
  it skip marks that are close together?
- Q2. Does iOS get its key bindings and actions from the sandbox server
  (its home server)? The Mac app does not.
- Q3. Can a Mac action make a block in a local session from a key press in
  a sandbox session (`ctx.server` is set)? The docs say that the API calls
  go to the server of the action's session, so probably not. Then the Mac
  viewer opens in its own local session or window.
- Q4. After a render, the view is at the bottom. The `wk_diff` action
  waits for the index and then queues `client.scroll.top`. When you press
  `r` without the action, you must press `g`. Rex has no API to read or
  set the scroll position. Ask Superlogical for "scroll to row" and "read
  scroll position".
- Q5. A resize (a phone that turns) renders again and loses the place.
  Same cause as Q4.
- Q6. Does Rex draw anything for OSC 133 marks (a gutter mark)? Does an
  OSC 133 `A` clear the OSC 7501 status (not a problem now: `wk diff`
  reports no status)?
- Q7. How large a diff is still fast over the network to iOS? Answer
  (2026-12-18): fast for the sizes tried.
- Q8. On iOS, does a tap on an OSC 8 link with a custom scheme send
  `terminal.url_clicked` to the server? Does the app also try to open it,
  or ask? Does "Links that open apps: never" stop the question and keep the
  event? Answer (2026-12-19, `docs/wk/dev/linkprobe.sh`): a tap does
  nothing; a long tap asks to open or copy the link. No
  `terminal.url_clicked` came to the server. So links cannot tell wk
  which row you tapped.
- Q9. Does a `rex.ui.input` from `rex do` (no client) show on the phone?
- Q10. Do custom keys on the iOS key bar go through the keymap, so that a
  key in the `wkdiff` mode can run `client.scroll.top`? Is the key bar
  visible when the keyboard is closed?
- Q11. Does a tap on the iOS status bar scroll the terminal to the top?
- Q12. When the view is not at the bottom, does Rex keep the view still
  when new rows come at the end?
- Q14. Does a tap in a pane with mouse reporting come to the program as a
  click, and does it open the on-screen keyboard? (Settings › Keyboard ›
  Open Keyboard Manually stops that.) Answer (2026-12-21,
  `docs/wk/dev/tapprobe.py`): with modes 1000 and 1006 on, a swipe comes
  as wheel events (`CSI < 64` and `65`) and the app does not scroll the
  scrollback at all; no tap came as a click. Without mouse reporting, a
  tap, a long-press selection, and Copy sent nothing to the server (no
  `selection_copied`, no `url_clicked`): the iOS app selects in the app.
  `client.inspect` has no scroll position either. So the reading view
  cannot learn which line you tapped, and "tap a line to comment" needs a
  Rex feature: a tap on a link that sends `url_clicked` on iOS (the
  gutter links of the plan above would then work), or the row of the
  view in `client.inspect` or the action's context.
- Q15. In the full-screen view on iOS: how many wheel steps does a swipe
  send, is there momentum, and how much does the row-by-row scrolling and
  the round trip bother you?
- Q19. Does Rex animate a scroll region with mode 4 on? Answer
  (2026-12-19): no, not on iOS.
- Q20. A file pane should open at the start of the file. Only an action
  that a person starts can scroll (`client.scroll.top`). Do custom keys on
  the iOS key bar go through the keymap (Q10), so that one key can scroll
  to the top? Else it is a feature request to Rex. With Remote Control on,
  wk does it (2026-12-19).

Q13, Q16 to Q18 were not answered: floating layers and the probe were
dropped.

## Progress of phase 1

- [x] Scopes: uncommitted (private index), branch, last commit.
- [x] The pipeline: canonical and colored diffs, delta `--color-only` in 4
  processes, the zip, the fallback to plain text with marks. On the webdiff
  repo, 119 files and 16,000 lines take 0.5 s (delta is 0.4 s of it).
- [x] Desktop layout (delta gutter) and mobile layout (compact gutter,
  break indent), file headings, hunk headings, summary.
- [x] OSC 133 marks, the row index, `wk diff-index`.
- [x] The interactive loop: keys, render again on resize, watch with
  "changed" in the title.
- [x] `wk.lua`: `wk_diff`, `wk_diff_files`, `wk_diff_refresh`,
  `wk_diff_close`, the `wkdiff` mode. Installed on the sandbox
  (`~/.config/rex/wk.lua`, the last lines of `init.lua`).
- [x] Tests: SGR parser, zip, file parser, rows never wider than the
  terminal, hidden characters marked.
- [ ] Test on iOS and the Mac (Q1, Q2, Q4, Q6, Q7).
- [x] Floating layers: button bar, comment box, comment view. Rejected:
  iOS shows each layer on its own page. Removed.
- [x] Full-screen view (`-tui`): heading row, sticky file heading, taps
  (comment, fold, go to file), comment box, comments view, send to agent,
  scroll by scroll region. Tested on the sandbox with keys, taps, and
  wheel steps typed into the pane. To feel on the phone (Q15).
- [ ] Keep the place after a resize or a render again, if Rex can (Q4,
  Q5).

## Try it

On the sandbox (for iOS, or a Mac in a sandbox session):

1. The binary is `~/go/bin/wk`, and the Lua is in `~/.config/rex`. To
   update them: `deploy/restart-wk.sh && wk rex-lua >
   ~/.config/rex/wk.lua && rex config reload`. `restart-wk.sh` installs
   wk, and sends SIGUSR1 to each `wk diff` and `wk nav` of an older
   binary. They start the new binary in their place (exec), in the same
   pane, with the same view.
2. Run **wk: Start Work…** from the command palette, and give a topic,
   a branch, or an issue or a pull request (a number or a URL).
3. In a pane of a checkout, run **wk: Open Diff** from the command
   palette (or alt+cmd+d with a keyboard). Or run `wk diff` in any pane.
4. With smooth scrolling on (Settings › Terminal › Scrolling), scroll with
   touch or the trackpad. With a keyboard, use the keys of the
   [mode](#the-diff-viewer-scrollback-rendering). **wk: Go to File in
   Diff** jumps to a file.

On iOS, **wk: Open Diff** opens the scrollback view in a split.

On the Mac, with a local clone: copy `wk` (`GOOS=darwin GOARCH=arm64 go
build ./cmd/wk`) to the PATH, then run `wk diff -tui` in a local pane.
For **wk: Open Diff** (which opens the full-screen view from the Mac),
add the Lua to the Mac's own `~/.config/rex` (the Mac app does not use the
sandbox's config). The diff of a sandbox checkout on the Mac needs phase 2
(the local mirror).

To remove it from the sandbox: delete the last three lines of
`~/.config/rex/init.lua` (or restore `init.lua.bak-wk`), delete
`wk.lua`, and run `rex config reload`.

## Log

- 2026-12-18: Started. Looked at rexdiff (Bubble Tea, alternate screen,
  talks to Rex with the `rex` CLI). Chose scrollback rendering for D3.
  Wrote this doc.
- 2026-12-18: Phase 1 code: `wk diff`, `wk.lua`, tests, the
  screenshot harness. Installed on the sandbox for a test on iOS. Fixed
  during tests: delta cuts lines over 512 bytes (now `--max-line-length
  0`), an empty context line fell back to plain text.
- 2026-12-18: Tested on iOS: scrolling feels good, the diff looks good,
  and it is fast over the network. Wrote the design of the iOS controls,
  and Q8 to Q12.
- 2026-12-19: Moved the work to the main checkout (webdiff work happens on
  main). Built the floating-layer panes: button bar, comment box, comment
  view, comment store, links on the line numbers, collapse. Found: `rex
  api call -s` takes only a session (use `REX_SESSION`), not a block.
- 2026-12-19: iOS shows floating layers on their own pages, so removed
  them. Built the full-screen view (`wk diff -tui`) to feel the cost of
  row-by-row scrolling, and made it the default of `wk_diff`.
- 2026-12-19: Added `wk probe` and `wk diff -tui -smooth` to test
  whether a full-screen view can scroll by pixels (Q16 to Q19).
- 2026-12-19: The user's decision (see [Decisions](#decisions)): Rex for
  terminals, native apps without terminals, the full-screen view on the
  Mac, the scrollback view on iOS. Mode 4 is not animated on iOS. Removed
  the probe and `-smooth`. `wk_diff` picks the view by platform.
- 2026-12-19: iOS opens the diff in a split too, as the Mac does.
- 2026-12-19: The navigator (`wk nav`): changes view (all, uncommitted,
  commits, with sizes), files view, a file pane in a split (scrollback),
  and a switch of the pane to the full-screen view to comment. iOS starts
  in it.
- 2026-12-19: Fixed the mode that switched back (the navigator asks for a
  mode with R or C, and drops an old check). Focus goes to the new pane.
  Images in the file pane, with half blocks.
- 2026-12-19: Images with kitty graphics in the scrollback view (half
  blocks in the full-screen view). No hint in the comment box.
- 2026-12-19: Remote Control experiment: wk shows the panes it opens and
  scrolls a new diff to the top (see [Remote Control](#remote-control-an-experiment-since-2026-12-19)).
- 2026-12-19: Fixed: the app's client ID changes when it connects again,
  so wk finds the app again by its label, platform, and node.
- 2026-12-19: Fixed: show a pane with `pane.focus_next` from the block
  before it, not by the focus of the session; retry the scroll to the top.
- 2026-12-19: The file pane shows the whole diff of the change, from the
  file that you tapped (`-focus`). A tap on another file only scrolls.
- 2026-12-19: Fixed the slow start in a new checkout: `internal/gitindex`
  seeds the private index from the real index, not from `read-tree HEAD`
  (corp: 7 s to 50 ms for the first snapshot, and after each commit).
- 2026-12-19: Tall file headings, the name of the file on each hunk
  heading, and the navigator marks the file at the top of the pane (from
  the full-screen view; the scrollback view cannot know it). Rex drops
  bigger text (DECDHL, OSC 66).
- 2026-12-19: Tried a switch for the wrap of long lines (removed). Q8
  answered with a probe (`docs/wk/dev/linkprobe.sh`): a tap on a link
  does nothing on iOS, and a long tap asks to open or copy the link. No
  `terminal.url_clicked` came to the server.
- 2026-12-20: Renamed robo to wk (the command, the package
  `internal/wkdiff`, the Lua module, the actions, the mode, and the state
  directories).
- 2026-12-20: `wk <name>`: a managed worktree, a Rex session with the
  agent and `wk nav -background`, and `session.select` in the app. The
  first version got the worktree from the webdiff agent API. Then the
  worktree code moved to `internal/worktree`, which webdiff and wk share,
  so that wk does not need webdiff (and can run on the Mac later).
- 2026-12-20: `internal/worktree` fetches main, the branch, and the pull
  request in one git fetch (webdiff too): one round trip to rogitproxy
  (about 1.2 s), not two.
- 2026-12-20: `wk <issue or pull request>`: a number, `owner/repo#n`, or a
  URL. A pull request uses its branch (or `review/pr-<n>`). An issue gets
  a branch name from Claude Haiku (0.4 s), with the title as the fallback.
  The issue or the pull request is in the git config of the branch, and
  `wk context` prints it for an agent.
- 2026-12-20: `agent-context/`: a pi extension and a Claude Code hook give
  the text of `wk context` to the agent when it starts.
- 2026-12-20: A number with no repo here, or not in the repo here, comes
  from the fallback repos: tailscale/corp, then tailscale/tailscale.
- 2026-12-20: **wk: Start Work…** in the command palette (`wk_work`): it
  switches the app with `rex.client.queue`, so it needs no Remote
  Control.
- 2026-12-20: F1 and F2 (and **wk: Previous Prompt** / **wk: Next
  Prompt**) jump between pi's messages: the app's prompt jump in pi's
  regular mode, pi's own jump in fullscreen mode
  (`~/.pi/agent/keybindings.json`).
- 2026-12-20: In pi's regular mode neither F1 nor the palette jumped: pi
  takes the prompt marks out. The iOS key bar sends F1 to the program, not
  to the Rex keymap. Added `prompt-marks/`, a pi extension that puts marks
  on the user messages again (`133;A;aid=pi`), sends the status again
  after each mark, and does F1 and F2 in pi (the app's jump with Remote
  Control in regular mode, pi's jump in fullscreen mode).
- 2026-12-20: Tested on iOS: F1 in the key bar jumps to the previous
  prompt in pi's regular mode. prompt-marks also marks the final answer of
  each turn, so the jumps go prompt, answer, prompt, answer.
- 2026-12-20: F1 from the key bar always went to the same prompt: a key
  press scrolls the app to the bottom, so the app's jump starts there
  each time. prompt-marks now does the jump: it knows the row of each
  mark, keeps the last one, and scrolls with `client.scroll.bottom` and
  `client.scroll.lines`.
- 2026-12-20: Ask only: `wk` with no name, or `corp`, `oss`,
  `tailscale`, `tb`, opens a new numbered session in `~/ai/<repo>` with
  the agent and no worktree or diff pane.
- 2026-12-21: Tap a line in the reading view to comment there: not
  possible with Rex for iOS now (Q14). Probe: `docs/wk/dev/tapprobe.py`.
- 2026-12-21: Fixed: the navigator did not load again after a commit, so
  it showed the committed changes as uncommitted and not the commit (a
  commit keeps the merge base and the working tree). Its check includes
  HEAD now.
- 2026-12-21: As in Gerrit, the diff of a commit has the commit message
  as its first file, `/COMMIT_MSG`.
- 2026-12-21: The navigator has one list, not a changes view and a files
  view: each change (uncommitted, each commit) has its full subject, its
  short SHA, and its lines, with its files under it. A tap on a change
  shows or hides its files. The heading row has the branch, the size,
  send, and close.
- 2026-12-21: Fixed: after the iPhone changed from Tailscale to rex pair,
  Remote Control stopped (`app "iPhone" (ios) is not connected`): wk
  looked for the app's Tailscale node, and a paired device has none. wk
  now matches a paired device by the name of its pairing, and an app that
  changed its way in by its label and platform.
