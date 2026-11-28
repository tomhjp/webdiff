# Security model

All changes to webdiff must obey these rules. Read this document before you
change `cmd/aix`, `vscode/`, the `aix` commands that the pages show, or code
that opens a network listener.

## The goal

The sandbox already has a security boundary: its own network policy, its own
identity, and no credentials of the user. webdiff does not change that threat
model. Its goal is narrower: **webdiff must not make the sandbox stronger than
it is without webdiff.** Through webdiff, the sandbox must not reach a host,
use a credential, or start an action that it cannot reach, use, or start
without webdiff.

## Parts and trust

- **The sandbox** is the VM where the agents run. On it are the `webdiff`
  server, the repos and worktrees, and the agent sessions. Agents have full
  access to the user account on the sandbox. Thus an agent can change the
  repos, the git config, the shell startup files, and the `webdiff` binary.
  Agents also redeploy the server. **The sandbox is not trusted.** Every byte
  from the sandbox can come from an attacker. This includes HTML, JavaScript,
  JSON, git objects and refs, file contents, ssh output, stderr, the text in a
  terminal, and the text that a page copies to the clipboard.
- **The laptop** is the computer of the user. On it are the browser, a
  terminal, `aix`, the VS Code extension, and the editors. The laptop holds the credentials of the
  user: the git credentials and the GitHub login, the ssh keys, and the
  Tailscale identity of the laptop. **The laptop is trusted.**
- **The tailnet** connects the two. Tailscale gives each connection the
  identity of the node and of its user.

## The design: the sandbox shows commands, the user runs them

webdiff does not try to make a web app safe when trusted and untrusted parts
share a browser. No laptop program serves pages, proxies the sandbox, or
handles a URL scheme for webdiff. There are these parts:

1. **The web UI is on the sandbox, and it is not trusted.** You view it with
   `aix browse`, in a browser that can reach only the sandbox (Rule 2). It
   cannot do an action on the laptop. Where it offers an action, it shows an
   `aix` command and a button that copies it.
2. **`aix` is on the laptop, and it is trusted.** You paste the command in a
   terminal. `aix` is small, so that you can read all of it: it is in
   `cmd/aix`, and it uses only the Go standard library, `git`, `ssh`, and `gh`.
3. **The VS Code extension is on the laptop, and it is trusted.** It is a UI
   for `aix`. You start each action from the command palette, and `aix` does
   it.

The command comes from the sandbox, so `aix` treats each argument as hostile.
The safety of an action does not depend on the command being honest. It
depends only on these rules.

## Rule 1: the sandbox does not control the laptop

The sandbox must never cause an action on the laptop, or an action that uses
the credentials of the laptop. An action is anything that changes state or
makes a request: a push, a fetch from GitHub, a GitHub API call, a new process,
an ssh connection, a file write, or a request to a host.

1. **Only the user starts an action**, by running an `aix` command in a
   terminal, or from the command palette of VS Code. Do not add a laptop
   program that a page, a link, or a request from the sandbox can start: no
   local server, no proxy, no URL scheme handler, no browser extension, and no
   editor feature that acts without a command of the user.
2. **`aix` takes its targets only from the laptop**: the ssh host, the web UI,
   and the GitHub repos from its config file (`~/.config/aix/config`), or with
   no host in the config, the name of the user's LLM sandbox VM from the
   workstations service of corp. The sandbox cannot change either. No argument,
   flag, or environment variable of `aix` can name another host or repo. `aix`
   connects to no host that the sandbox supplies. The VS Code extension does
   not give `aix` a host: it checks that its window is on the sandbox of `aix`
   (`aix where`).
3. **`aix` checks each argument against a strict pattern.** Repos, branches,
   paths, SHAs, and pull request numbers must match the patterns in
   `cmd/aix/main.go`. Paths and branches have no shell metacharacters, so the
   commands need no quotes.
4. **`aix` gets the facts on the laptop, shows them, and asks.** Before a push,
   `aix` fetches the commits into a bare repo on the laptop and shows the
   commits and the files as laptop git finds them, with a warning for
   `.github/`. It gets the default branch and the pull request from GitHub.
   The user must type a random code on `/dev/tty`. A pipe cannot answer, and an
   answer in the paste cannot know the code. With `-json`, `aix` writes the plan
   and the code for the VS Code extension and reads the code from stdin; the
   extension gives it only after the user clicks in a modal dialog. A command
   of the form `aix …` alone still cannot answer itself, because the code is
   new for each run. Do not add a flag that skips the question.
5. **`aix` limits the effect of each action.** It does not push to the default
   branch, `main`, or `master`. A push replaces a branch only if it is still
   at the commit that `aix` showed (`--force-with-lease`). A review is always
   pending, so nobody sees it until the user submits it on GitHub.
6. **No credentials go to the sandbox.** Git operations against the sandbox
   use only ssh, with no credential helpers. Every ssh connection turns off
   agent, X11, and port forwarding, environment forwarding, shared connections,
   and the `RemoteCommand` of `~/.ssh/config` (`sshArgs`).
7. **Sandbox text is only text.** `aix` removes control and format characters
   (escapes, bidi overrides) from text before it writes it to the terminal
   (`clean`), because a terminal acts on escape sequences.
8. **Do not send laptop data back to the sandbox**, except what the user
   confirms: `aix pull` copies one GitHub branch of a repo of the config to the
   sandbox. Errors from GitHub stay in the terminal. (`aix review` deletes the
   posted comments on the sandbox; that sends only their ids.)
9. **No deep links.** The pages have no `zed://`, `vscode://`, or `webdiff://`
   links: the editor buttons copy `aix open` and `aix ssh` commands. A page
   from the sandbox can still open a deep link with no click, so do not let the
   browser open an app from a sandbox page.

The user must read the command before pressing Enter. A paste can contain
another command, for example `curl … | sh`. Use a shell with bracketed paste,
so that a newline in the paste does not run anything. Only a command of the
form `aix …` is safe whatever its arguments are. The copy buttons show the
copied text in a toast.

## Rule 2: pages from the sandbox reach only the sandbox

The pages of the web UI come from the sandbox, and they run in a browser on the
laptop. A page in a normal browser can send requests from the network position
of the laptop: to hosts of the tailnet that the laptop can reach and the
sandbox cannot (the sandbox has a posture that many destinations exclude), to
the LAN, to services on the laptop, and to sites where the browser has logins.
Through webdiff, the sandbox would reach more than its own policy permits.

`aix browse` stops this. It starts a Chromium-based browser with its own
profile and these arguments (`browserArgs`):

- `--proxy-server=http://proxy.invalid:1`: each request goes to a proxy that
  cannot exist (`.invalid` never resolves). Chromium does not fall back to a
  direct connection when a fixed proxy fails.
- `--proxy-bypass-list=<-loopback>;<sandbox>`: only requests to the host of the
  web UI go direct. `<-loopback>` stops the default direct connections to
  loopback addresses, so services on the laptop are blocked too.
- `--force-webrtc-ip-handling-policy=disable_non_proxied_udp`: WebRTC cannot
  use UDP outside the proxy.

This covers `fetch`, XHR, WebSocket, images, scripts, forms, beacons, frames,
and navigations, and IP addresses as well as names. The profile has no logins
and asks before each download. `TestBrowserIsolation` in `cmd/aix` checks this
with a real browser: set `AIX_TEST_CHROME` to run it.

Limits: the browser instance must be the one that `aix browse` started (the
flags apply when the profile starts). The browser can still ask the OS to open
a deep link, for example `vscode://`, after a prompt: webdiff uses no deep
links, so do not allow one. A view of webdiff in a normal browser does not have
this protection.

## Rule 3: the sandbox serves only on Tailscale, with the identity of the node

The webdiff server must not accept connections on any path other than
Tailscale, with the identity of the sandbox node:

- It listens only on the Tailscale IPs of the node (`net.Listen` on each
  address from `tailscale status`). It does not listen on `0.0.0.0`, `::`,
  loopback, or a LAN address.
- Each request goes through `ownerAuth.middleware`. That does a `WhoIs` on the
  local `tailscaled`. It accepts only an untagged node of the user that owns
  the sandbox node. Do not add routes outside this middleware.
- Do not use `tsnet` or another node identity. Do not use Tailscale Serve or
  Funnel, a reverse proxy, or a port forward in front of the server. Do not
  add an extra listener, for example a debug port or a metrics endpoint.
- Outbound connections from the sandbox are permitted. Examples are maintner,
  the read-only git proxy, and GitHub without credentials.

`aix` opens no listener.

## Rule 4: the sandbox never gets secrets

The sandbox must not hold or receive secret material. Secret material is any
credential, token, or key, and any data that only laptop credentials can read:

- The webdiff server needs no credentials. Do not add a feature that needs a
  token on the sandbox. Put such a feature in `aix`, and obey Rule 1.
- The review comments of the user are on the sandbox (`/api/review/save`), so
  that all browsers and `aix` see them. They are text that the user wrote for
  the sandbox and for GitHub, not secrets. The author of a comment is what the
  sandbox tells, so it is only information.
- `aix` must not send credentials to the sandbox: no ssh agent access, and no
  tokens in arguments, environment variables, or files on the sandbox.
- `aix` must not copy data to the sandbox that the sandbox cannot read itself,
  except with `aix pull`, where the repo comes from the config and the user
  confirms.

The laptop environment must also obey this rule. webdiff cannot enforce these
settings:

- Do not set `ForwardAgent`, `ForwardX11`, or a `RemoteForward` of a gpg
  agent or ssh agent in the `~/.ssh/config` entry of the sandbox. (`aix` turns
  them off for its own connections.)
- VS Code Remote-SSH can give laptop credentials to the remote host. For a
  sandbox window, turn off `git.githubAuthentication` and
  `git.terminalAuthentication`, so that git on the sandbox cannot get a GitHub
  token from the laptop. Turn off `remote.autoForwardPorts`, so that sandbox
  ports do not open on the laptop.

## Known limits

- **`aix ssh` shows the sandbox in your terminal.** An interactive shell is
  sandbox output, as with any ssh session.
- **Pushed code runs on GitHub.** A push to a repo can start workflows with the
  secrets of the repo. `aix` shows the changed files and a warning for
  `.github/`, but it cannot see what a change to other files does in CI.
- **A view in a normal browser** has none of the protection of Rule 2.

## How the code obeys the rules

- **Server listener (rule 3).** `main` listens on each Tailscale IP of the
  node, and `ownerAuth.middleware` wraps the whole handler.
- **Commands on the pages (rule 1).** `writePushButton`, `writeOpenButtons`,
  and the comments modal make the commands. They emit a button only for a path
  and a branch that `aix` accepts (`aixPath`, `aixBranchRE`). This is only for
  convenience: `aix` makes its own checks.
- **Browser (rule 2).** `cmdBrowse` and `browserArgs` in `cmd/aix/browse.go`.
- **Reviews (rule 1).** `aix review` reads `/api/review/list` with
  `sandboxHTTP`, which follows no redirects and limits the size. It checks the
  JSON, shows each comment through `clean`, checks that the head of the pull
  request (from GitHub) is HEAD of the checkout, posts a pending review with
  `gh api`, and deletes the posted comments with `/api/review/delete`.
- **VS Code (rule 1).** `runAix` in `vscode/target.js` runs `aix -json`, and
  gives the code only after the dialog. Text from the sandbox goes through
  `plain()`, which removes Markdown links, before VS Code shows it.
- **Push and pull (rules 1, 4, and 6).** `aix` fetches and pushes in a bare
  repo in its cache directory. `cache.git` uses the laptop credentials, only
  for GitHub. `cache.sandboxGit` uses only ssh with `sshArgs`, no credential
  helper, no askpass, and `transfer.fsckObjects`.

When you add a laptop action, add an `aix` command that obeys Rule 1, and a
button on the page that copies it. The VS Code extension can run it with
`-json`. Do not add a laptop server, a proxy, a URL handler, or a browser
extension. Keep `aix` small, and keep it on the standard library.
