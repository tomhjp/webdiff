# Desktop client

`webdiff client` runs on your laptop. It is a reverse proxy in front of the
webdiff on the sandbox. It also has an *actions server*, which does the actions
that need the credentials of the laptop. All other pages work the same as on the
sandbox. Read [security.md](security.md) for the reasons for this design.

```
webdiff client [-repos-dir=~/ai] [-github-repos=<owner/name|owner/*>,...] [-ssh-host=<alias>] [-hostname=webdiff] [-listen=<addr>,...] [-actions-port=<port>] [-github-url='git@github.com:{repo}.git'] [<sandbox-host[:port]>]
```

With no host, the client finds your LLM sandbox VM. With no port, it uses port
80 of the sandbox. By default the client listens on 127.0.0.1:8080, and the
actions server listens on 127.0.0.1:8081 (`-actions-port`, or the port of each
`-listen` address plus 1). The client refuses wildcard addresses in `-listen`.
Ports below 1024 need privileges on a specific address, also on macOS.

The client accepts only the host name in `-hostname` (default `webdiff`). Add
it to `/etc/hosts`, and then open http://webdiff:8080/:

```
127.0.0.1 webdiff
```

Do not use http://localhost:8080/ or http://127.0.0.1:8080/: the client refuses
them. Browsers treat `localhost` and loopback addresses as secure contexts. In
a secure context, a page can install a service worker, which stays in the
browser and controls the later pages of that origin. Content from the sandbox
could then control `localhost:8081` (the actions server), or the origin of
another program that you run on `localhost:8080` later. The browser decides
from the host name in the URL, not from the address, so `webdiff` is not a
secure context. For the same reason, `-hostname` cannot be `localhost`, a
`.localhost` name, or a loopback address.

The client accepts only connections from the laptop itself. It starts only if
it can listen on all its ports. Do not let another program use the actions
port: for example, VS Code can forward ports of the sandbox to the laptop (see
below).

## The actions server

The pages on http://webdiff:8080/ come from the sandbox, and the sandbox is not
trusted. Thus those pages cannot do actions on the laptop. They can only open a
page of the actions server (http://webdiff:8081/) in a new tab. The client makes
that page itself. It shows what the action will do, and the action starts only
when you click its button. The button works only after the page has had the
focus for a short time. Results and errors show only on that page.

- The client sends only to the GitHub repos that you have on the laptop: the
  github.com remotes of the git checkouts in `-repos-dir` (default `~/ai`),
  for example `~/ai/corp` with the remote `git@github.com:tailscale/corp.git`.
  It finds the remotes with `git remote -v`, so `url.<base>.insteadOf` works.
  It looks again each minute, so a new clone counts. `-github-repos` adds more
  repos, as `owner/name` or `owner/*`. The sandbox names the repo of a
  checkout, so the client refuses all other repos. At start, the client shows
  the list. Do not sync `-repos-dir` with the sandbox: then the sandbox could
  add repos to the list.
- `-ssh-host` is how the laptop reaches the sandbox with ssh, for example an
  `~/.ssh/config` alias. The Zed, VS Code, and Ghostty links use it. The
  default is the host of the sandbox.

## Send to GitHub

Through the client, the diff page has a **send to github** button. It opens
the send page of the actions server. That page shows the GitHub repo, the
commit, and the commits as the sandbox reports them, and asks for the name of
the branch on GitHub, with the current branch as the default. When you click
**Send to GitHub**, the client fetches the commits of the branch, up to HEAD,
from the sandbox, and pushes them to that branch on GitHub. The result page
links to the GitHub page that compares the branch with the default branch. The
send replaces the branch on GitHub if it is there already. The client refuses
to send to the default branch of the GitHub repo (it asks GitHub for it), and
to `main` and `master`. It does not send the working tree; to send those
changes, commit them first (see [Selecting changes](selecting-changes.md)). If
HEAD changed after the page loaded, the send stops.

The client pushes from a bare repo at
`<user cache dir>/webdiff/send/<owner>/<repo>.git`, not from your checkouts.
The repo stays between sends, so each send transfers only the new objects. It
is safe to delete. The GitHub repo is the last two segments of the path of the
sandbox remote URL, so a GitHub mirror or proxy also works. `-github-url` sets
the URL to push to. When the client fetches from the sandbox, git does not use
your credential helpers and does not follow redirects.

## Editor links

Through the client, the Zed, VS Code, and Ghostty links of the sandbox pages
open the open page of the actions server. It makes the link from `-ssh-host`
and the path, and you click it there. You can let the browser always open
these apps from http://webdiff:8081/. **Do not** let the browser always open
them from http://webdiff:8080/ or from the sandbox: a page from the sandbox can open
such a link with no click.

## Review comments to GitHub

Through the client, the review comments modal has a **send to github** row
above the button that sends the comments to the agent. It opens the review page
of the actions server. That page shows the GitHub repo, the commit, and each
comment that it will post, with the name of the agent for the comments that the
sandbox says an agent wrote. When you click **Post review**, the client posts
the comments as one review of the pull request, with the
[GitHub CLI](https://cli.github.com/) (`gh api`) of the laptop. Install `gh` on
the laptop and log in with `gh auth login`. The repo must be allowed, as for
**send to github**.

- The client finds the open pull request whose head is the HEAD of the page.
  To use another pull request, type its number or URL. The head of the pull
  request must be the HEAD of the page, so that the line numbers agree with
  GitHub. If they are different, send the branch to GitHub first.
- A comment on lines that the diff of the pull request shows becomes a comment
  on those lines. A range of lines that is not in one hunk becomes a comment on
  its last line. Overall comments, file comments, and comments on lines that
  GitHub does not show (for example lines from the full context view) go in the
  body of the review, with their file and lines.
- **pending** makes a pending review, and the result page links to the files
  page of the pull request, where you submit it. Else the review is submitted
  as a comment. You can change the pull request and **pending** on the review
  page.
- The modal and the review page show a warning when the diff page does not
  show the diff of the pull request: not all the commits of the branch are
  selected, the working tree has changes and is selected, or the page is a
  commit view.

The diff page cannot know if you posted the review, so it keeps the comments.
After the post, click **clear sent comments** in the modal. The send includes
the comments that agents added (see [agent-reviews.md](agent-reviews.md)).
GitHub gets their text as your review, with no mark that an agent wrote them,
so read them on the review page first.

## VS Code extension

`vscode/` has a VS Code extension that does the same from a Remote-SSH window,
with no browser and no `webdiff client`. It runs on the laptop
(`"extensionKind": ["ui"]`), so it uses the git credentials of the laptop. It
adds two commands to the command palette of Remote-SSH windows:

- **webdiff: Send Branch to GitHub** shows the commits after main, asks for the
  branch name (the current branch is the default), and sends HEAD as the
  **send to github** button does.
- **webdiff: Fetch Branch from GitHub** fetches a branch from GitHub and pushes
  it to the remote-tracking ref in the checkout, for example
  `refs/remotes/origin/<branch>`. If the checkout is on that branch, and a
  fast-forward is possible, it moves the branch forward with
  `git merge --ff-only`. It does not make merges or move a branch backward; if
  the two have diverged, merge or rebase on the sandbox.

The extension sends to and fetches from only the repos that the client
allows: the github.com repos of the checkouts in `~/ai` on the laptop, and the
repos in `webdiff.githubRepos` (`owner/name` or `owner/*`). The remote host
names the repo, and it is not trusted, so the extension refuses all other
repos. The send
also refuses the default branch of the GitHub repo, which it gets from GitHub.

The extension runs `webdiff github {info,send,fetch} <ssh-host>:<path>` on the
laptop. That reaches the checkout with `ssh`, not
with the webdiff server: `git` fetches from and pushes to `<ssh-host>:<path>`.
Thus the ssh host of the Remote-SSH window must also work with `ssh` in a
shell. Each ssh connection
turns off agent, X11, and port forwarding, whatever `~/.ssh/config` says.

In a Remote-SSH window, the extension shows a warning if
`git.githubAuthentication`, `git.terminalAuthentication`, or
`remote.autoForwardPorts` is on. With those settings, the remote host can get
your GitHub token from VS Code, or open its ports on the laptop.

The extension uses the same bare repos as the client. It needs the same
`webdiff` binary on the laptop as `webdiff client` does, from this version or
later. To install the extension:

```
cd vscode && npx @vscode/vsce package --skip-license
code --install-extension webdiff-github-0.0.2.vsix
```

Install it on the laptop, not on the sandbox. Test the parts that do not use VS
Code with `node --test vscode/*.test.cjs`.

Set `webdiff.path` if `webdiff` is not on the `PATH` of VS Code, and
`webdiff.githubURL` for the same reason as `-github-url`.
