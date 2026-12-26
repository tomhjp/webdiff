# rcode: `code .` from any terminal

`rcode` makes `code` work in every terminal, as if VS Code ran on the
machine of the shell. Install it as `code`, ahead of the real one on
`PATH`, on each machine. It uses only the Go standard library.

| Where `code` runs | The app that shows it | What rcode does |
|---|---|---|
| A terminal of VS Code (local or Remote-SSH) | | Runs the real `code`. |
| No Rex, no ssh, the real `code` is on PATH | | Runs the real `code`. |
| A Rex pane on this Mac | Rex for Mac | Runs the real `code`. |
| A Rex pane on a remote host | Rex for iOS | Opens a folder in a Rex file browser, and files in the Rex file viewer, beside the pane. |
| A Rex pane on a remote host | Rex for Mac | Asks the Mac: `rcode watch` on the Mac shows a dialog, and on **Open** opens VS Code with Remote-SSH to that host. Also records the request on the host, for the key **cmd+shift+o** ("Open in VS Code") when `rcode watch` does not run. |
| ssh with no Rex | | Prints the `vscode://` link to open from your computer. |

It takes `code [-g] PATH[:LINE]...`. With no path it opens `.`. `-n` and
`-r` are ignored away from the real `code`; `--wait` and other flags give
an error there.

## Install

On each remote host (for example the sandbox):

    go install github.com/tomhjp/webdiff/cmd/rcode@latest   # or: go install ./cmd/rcode
    ln -sf ~/go/bin/rcode ~/.local/bin/code                # a dir before the real code on PATH

The "Open in VS Code" action runs `rcode pending` on the host through
`rex.exec.session`, so `rcode` must be on the `PATH` of your shell there.

On the Mac, copy a binary from the host (built there with
`GOOS=darwin GOARCH=arm64 go build -o ~/.cache/rcode-dist/rcode-darwin-arm64
./cmd/rcode`), or `go install` it on the Mac:

    mkdir -p ~/.local/bin ~/.config/rex
    rex -S ssh://tproctor-llm-sandbox cp :.cache/rcode-dist/rcode-darwin-arm64 ~/.local/bin/rcode
    chmod +x ~/.local/bin/rcode
    ~/.local/bin/rcode lua > ~/.config/rex/rcode.lua
    grep -q 'require("rcode")' ~/.config/rex/init.lua 2>/dev/null || echo 'require("rcode")' >> ~/.config/rex/init.lua
    rex config reload

Then start the watcher for each remote Rex host, with the Mac's label of
the host (`rex hosts list` on the Mac), at login:

    ~/.local/bin/rcode plist -server sandbox > ~/Library/LaunchAgents/com.tomhjp.rcode.watch.sandbox.plist
    launchctl load ~/Library/LaunchAgents/com.tomhjp.rcode.watch.sandbox.plist
    tail -f ~/Library/Logs/rcode-watch.log

or run `~/.local/bin/rcode watch -server sandbox` in a terminal.

Optional on the Mac: `ln -sf ~/.local/bin/rcode ~/.local/bin/code`, if
`~/.local/bin` comes before the real `code` on `PATH`. In a terminal of the
Mac it runs the real `code`.

`rcode where` prints what `code` would do in a terminal, and why.

The Mac's Rex config must be the config of its own server (its home),
not of the sandbox: Rex for Mac runs the actions of its home config, also
for panes of other hosts. Change the key in `rcode.lua` (`rex.bind`) if
cmd+shift+o is taken.

The ssh host for VS Code is the first `ssh://` (or tailnet name) endpoint
of the Rex host in `rex hosts list` on the Mac. To use another, such as an
alias of `~/.ssh/config`, add a line to `~/.config/rcode/hosts` on the Mac:

    # Rex host label   ssh host
    sandbox            tproctor-llm-sandbox

## How `rcode watch` works

1. `code PATH` in a remote pane writes a program status report to its
   terminal (OSC 7501): `state=blocked:kind=permission:app=rcode:id=rcode/<random>`
   and `msg` = `Open in VS Code: PATH[:LINE] ...`. Rex shows the pane as
   waiting, and sends `terminal.program_status_changed` to whoever follows
   the session's events. Rex removes the record at the next shell prompt.
2. `rcode watch -server LABEL` on the Mac runs `rex -S LABEL events --all
   --json` (a connection from the Mac to the host; no listener on the
   Mac). It takes only reports with exactly that app, state, kind, and id
   form, and checks each path.
3. It shows a dialog of macOS: the Mac's label of the host, the paths, and
   the ssh host from the Mac. **Cancel** is the default button, so a
   stray Return does not open anything; the dialog gives up after 60 s.
   One dialog at a time; requests that come while one is open are
   dropped, and the same request again within 10 s is ignored.
4. On **Open**, it opens `vscode://vscode-remote/ssh-remote+HOST/PATH[:LINE]`.

`rcode watch -server LABEL -dry-run` prints the requests and URLs and asks
nothing (for tests, on any OS).

## How "Open in VS Code" (the key) works

1. `code PATH` in a remote pane writes the request to
   `~/.cache/rcode/pending/<block>.json` on the host (for 5 minutes) and
   asks you to press the key.
2. The key runs the action `rcode_open` of the Mac's Rex config. Rex gives
   it `ctx.server` (the Mac's label of the host) and `ctx.block_id`.
3. The action runs `rcode pending -block BLOCK` on the host
   (`rex.exec.session`), and reads the working directory of the pane
   (`pwd`, or the `process` method).
4. It runs `rcode open -server LABEL -request JSON -cwd DIR` on the Mac,
   which checks the paths, finds the ssh host on the Mac, and opens
   `vscode://vscode-remote/ssh-remote+HOST/PATH[:LINE]`.

With no request, the key opens the directory of the pane. In a pane of
the Mac, it opens that directory with the real `code`.

## Security

The rules are the rules of webdiff for the laptop
([docs/security.md](../../docs/security.md)): the remote host is not
trusted.

- **You start each open on the Mac**: a click on **Open** in the dialog of
  `rcode watch`, or the key or the palette. The host cannot open anything
  on the Mac by itself; it can only ask, and the dialog says which host
  asks (the Mac's label, not text from the host).
- `rcode watch` is a laptop program that a request from the host starts:
  an exception to rule 1 of webdiff's security model, which forbids such
  programs (no local server, no URL scheme handler). What limits it: it
  opens no listener (it connects out with `rex -S`), the only action is a
  question, and the action after **Open** has a target that the Mac
  chose. A hostile host can show the dialog again and again (one at a
  time, with a pause); stop `rcode watch` if it does.
- **The Mac chooses the ssh host**, from its own host list or
  `~/.config/rcode/hosts`. The host gives only paths.
- **rcode checks each path and line** with the patterns of `aix`
  (`/[A-Za-z0-9._/@+-]*`, no `.` or `..`), and refuses unknown fields and
  old requests. Text from the host is shown with control characters
  escaped.
- The worst that a hostile host can do: make the key open another path of
  that same host in VS Code.
- Harden VS Code for a sandbox: turn off `git.githubAuthentication`,
  `git.terminalAuthentication`, and `remote.autoForwardPorts`, and do not
  set `ForwardAgent` for its ssh host.

### Automatic open, only for a host that you trust

On a host that you trust completely, `RCODE_AUTO_OPEN=1` and
`RCODE_SSH_HOST=<the host as the Mac's ssh knows it>` make `code` open VS
Code at once with `rex open`, with no key. This needs **Remote Control**
in Rex for Mac, which lets that host also open any URL on the Mac and
change the app's settings, and the host then chooses the ssh host. Do
not set it on a sandbox for agents.

## Test

`go test ./cmd/rcode`. `testdata/harness.lua` runs the Lua action as Rex
for Mac would, with `ctx.server` set and `-dry-run`, on any machine with
Rex (see its first lines).

## Limits

- rcode guesses that the app runs on the same machine as the shell when
  both are macOS (or Linux with a display). A Mac that shows a Rex pane of
  another Mac runs the real `code` of that Mac.
- A Rex host that is reached only through Rex (no ssh) needs an entry in
  `~/.config/rcode/hosts` with an ssh route.
- On iOS, a line number is ignored.
- Not tested on a Mac yet: the dialog (`osascript`), the launchd agent,
  and that Rex for Mac runs `rcode_open` of its home config with
  `ctx.server` for a remote pane (the Rex API docs say so: `client.action`,
  field `server`). On the sandbox, a test server, `rcode watch -dry-run`,
  and a harness for the action showed the rest working: the report, the
  event, the filters, the URLs.
