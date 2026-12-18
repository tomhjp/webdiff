# aix: the laptop CLI

`aix` runs on your laptop. It does the actions that need the credentials of
the laptop:

- push a branch of the sandbox to GitHub,
- copy a GitHub branch back to the sandbox,
- post the review comments of a checkout to a pull request as a pending review.

It also opens a checkout in Zed, VS Code, or a shell. The
[VS Code extension](#vs-code) is a UI for `aix`.

Type the command in a terminal on the laptop. The web UI of `wdd` has no `aix`
buttons (D26 of [split/README.md](split/README.md)); the native Mac app will
run `aix` (milestone 3). For a push, a copy, or a review, `aix` shows what it
will do, from data that it got on the laptop, and asks you to type a random
code. Read [security.md](security.md) for the reasons for this design.

The code is in `cmd/aix`. It uses only the Go standard library, `git`, `ssh`,
and `gh`, so that you can read all of it.

## Install

On the laptop:

```
go install github.com/tomhjp/webdiff/cmd/aix@<commit>
```

Install it from a commit that you reviewed. Do not build it on the sandbox, and
do not copy a binary from the sandbox.

Write `~/.config/aix/config`:

```
# The GitHub repos that aix can push to, copy from, and review. owner/* allows
# all the repos of owner.
repo tailscale/corp
repo tailscale/tailscale
repo tomhjp/*

# Optional. The ssh destination of the sandbox, as you type it after `ssh`.
# With no host, aix asks the workstations service of corp for your running LLM
# sandbox VM, and uses its name.
host slop

# wdd, the trusted server (docs/split/README.md), at its MagicDNS name.
# aix review reads and deletes the review comments there, where the drafts of
# the user are. Until milestone 2, wdd runs on the sandbox node.
hub https://wdd.example.ts.net
```

`aix` ignores the old `web` and `browser` lines: they were for the web UI of
the sandbox and `aix browse`, which are gone.

`aix` gets the sandbox and the GitHub repos only from this file and the
workstations service. No argument, flag, or environment variable of `aix` can
change them. `aix where` shows the sandbox and the hub that it uses.

`aix` pushes to and fetches from `git@github.com:<owner>/<name>.git` with the
git config of the laptop. To use another URL, set `url.<base>.insteadOf` in the
git config of the laptop. Reviews use the login of `gh` on the laptop.

Use a shell with bracketed paste, which is the default in zsh 5.1 and later and
in bash 5.1 and later. Then a newline in a paste does not run the command
before you read it.

## Commands

### `aix push <owner/name> <branch> <dir> <sha>`

It pushes HEAD of the checkout `<dir>` on the sandbox to `<branch>` of the
GitHub repo. `<sha>` is the commit that you reviewed: the **commit messages**
section of the diff page shows it (the full id is in the title of its link),
and `aix info <dir>` shows HEAD as the sandbox tells it.

1. `aix` fetches the default branch of the repo from GitHub, and HEAD of `<dir>`
   from the sandbox, into a bare repo in `~/.cache/aix/` (on macOS,
   `~/Library/Caches/aix/`). Your checkouts do not change.
2. HEAD must be `<sha>`, the commit that you reviewed.
3. `aix` shows the commits after the default branch, and the files that they
   change, as git on the laptop finds them. It shows a warning if the commits
   change files in `.github/`, because GitHub can run the workflows of the
   branch with the secrets of the repo.
4. You type the code. `aix` pushes the commit. The push replaces the branch on
   GitHub only if the branch is still at the commit that `aix` showed.

`aix` does not push to the default branch of the repo, or to `main` or
`master`. It does not send the changes of the working tree.

### `aix pull <owner/name> <branch> <dir>`

Copies `<branch>` from GitHub to `refs/remotes/github/<branch>` in the
checkout `<dir>` on the sandbox, for example after somebody adds a commit on
GitHub. Then, on the sandbox: `git merge --ff-only github/<branch>`. The
commits go to the sandbox, so copy only a branch that the sandbox can have.

### `aix review <owner/name> <dir> [<pr>]`

`aix` reads the review comments of the checkout (yours and those of agents)
with `ListComments` of `wdd` (the `hub` of the config). It finds the pull request (the
number, or else the open pull request whose head is HEAD of the checkout), and
shows each comment. The head of the pull request must be HEAD of the checkout.

After you type the code, `aix` posts the comments as a **pending** review.
Nobody else sees it until you submit it on GitHub. Comments on lines that the
diff of the pull request does not show go in the body of the review. Then `aix`
deletes the posted comments on `wdd`.

### `aix open <zed|code> <path>[:<line>]` and `aix ssh <dir>`

`aix open` opens
the path on the sandbox in Zed or VS Code with their SSH remote links. A
`:<line>` opens a file at the line. `aix ssh` opens a shell in `<dir>` on the
sandbox in the terminal where you run it.

### `aix info <dir>` and `aix where`

`aix info` shows the GitHub repo, the current branch, and HEAD of a checkout,
as the sandbox tells them. The VS Code extension uses it. `aix where` shows the
ssh host of the sandbox and the hub.

### `-json`

With `-json` before the command, `aix` writes JSON lines on stdout for the VS
Code extension. Before an action it writes `{"action", "plan", "code"}`, and
reads the code from stdin. At the end it writes `{"result"}`. Errors go to
stderr.

## VS Code

The extension in `vscode/` is a UI for `aix` in a Remote-SSH window of the
sandbox. Build it with `npx @vscode/vsce package` in `vscode/`, and install the
`.vsix` file. Its commands are in the command palette:

- **aix: Push Branch to GitHub** runs `aix info` for the folder of the window,
  asks for the branch name, and runs `aix -json push`. It shows the plan of
  `aix` in a modal dialog. Only when you click **Push** does it give the code
  to `aix`.
- **aix: Copy Branch from GitHub** does the same with `aix pull`.

The host of the window must be the sandbox of `aix` (`aix where`). If they are
different, set `host` in the config of `aix`. The setting `aix.path` is the
path of `aix`. The extension also warns about VS Code settings that give
laptop credentials or ports to the sandbox (see [security.md](security.md)).

## Remove the old isolated browser and desktop client

`aix browse` is gone. Remove its profile:
`rm -rf ~/Library/Caches/aix/browser` (macOS) or `rm -rf ~/.cache/aix/browser`.


`webdiff client`, `webdiff github`, and the `webdiff://` URL handler are gone.
On the laptop:

```
rm -rf ~/Library/Caches/webdiff/send
rm -rf "$HOME/Applications/webdiff URL Handler.app" "$HOME/Library/Application Support/webdiff"
```

Uninstall the old **webdiff: GitHub sync** extension, and remove the `webdiff`
line from `/etc/hosts` if you added one.
