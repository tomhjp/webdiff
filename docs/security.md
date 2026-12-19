# Security model

All changes to webdiff must obey these rules. Read this document before you
change `cmd/aix`, `vscode/`, `internal/wdd` (and its web UI), the sandbox
service, or code that opens a listener. The design and its milestones are in
[split/README.md](split/README.md).

## The goal

The sandbox already has a security boundary: its own network policy, its own
identity, and no credentials of the user. webdiff does not change that threat
model. Its goal is narrower: **webdiff must not make the sandbox stronger than
it is without webdiff.** Through webdiff, the sandbox must not reach a host,
use a credential, or start an action that it cannot reach, use, or start
without webdiff.

## Parts and trust

- **The sandbox** is the VM where the agents run. On it are the repos and
  worktrees, the agent sessions in Rex, and the `webdiff` binary: the sandbox
  service (for `wdd`) and the agent API (for the agents). Agents have full
  access to the user account on the sandbox. Thus an agent can change the
  repos, the git config, the shell startup files, and the `webdiff` binary.
  **The sandbox is not trusted.** Every byte from the sandbox can come from an
  attacker. This includes git objects and refs, file contents, file names,
  branch names, commit messages, terminal output, JSON, and stderr.
- **`wdd`** is the trusted server. It gets facts from the sandbox service,
  renders them, and serves the web UI and the hub service to the clients. It
  keeps the review drafts and the other state of the user. It has no
  credentials. It must run on a workstation that the sandbox does not control
  (milestone 2). **Until then, `wdd` runs on the sandbox node**
  (`-insecure-same-node`, milestone 1), and the sandbox can change all of it:
  see [Milestone 1](#milestone-1-wdd-on-the-sandbox-node).
- **The laptop and the phone** are the devices of the user. On the laptop are
  the browser, a terminal, `aix`, the VS Code extension, and the editors. The
  laptop holds the credentials of the user: the git credentials and the GitHub
  login, the ssh keys, and the Tailscale identity of the laptop. **The laptop
  is trusted.**
- **The tailnet** connects them. Tailscale gives each connection the identity
  of the node and of its user.

## The design

1. **The sandbox gives facts.** The sandbox service sends git objects, the
   state of the checkouts, terminal lines, history, and the comments of the
   agents. It does only actions that change the sandbox: input to a session, a
   new worktree, a new commit message. It never sends HTML or JavaScript.
2. **`wdd` renders.** `wdd` treats each byte from the sandbox as hostile. It
   makes the diffs with its own git and delta config, runs the terminal
   emulator, and makes the pages of the web UI and the view models of the hub
   service. All code of the pages is in the `wdd` binary.
3. **The clients show what `wdd` made.** First, web browsers with the web UI
   of `wdd`; later, the SwiftUI apps. A client talks only to `wdd`.
4. **`aix` does the actions that need credentials**, on the laptop: a push, a
   fetch from GitHub, and a pending review. The user types the command. The
   web UI shows no `aix` commands (D26).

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
2. **`aix` takes its targets only from the laptop**: the ssh host, `wdd` (the
   `hub` line), and the GitHub repos from its config file
   (`~/.config/aix/config`), or with no host in the config, the name of the
   user's LLM sandbox VM from the workstations service of corp. The sandbox
   cannot change either. No argument, flag, or environment variable of `aix`
   can name another host or repo. `aix` connects to no host that the sandbox
   supplies. The VS Code extension does not give `aix` a host: it checks that
   its window is on the sandbox of `aix` (`aix where`).
3. **`aix` checks each argument against a strict pattern.** Repos, branches,
   paths, SHAs, and pull request numbers must match the patterns in
   `cmd/aix/main.go`. Paths and branches have no shell metacharacters, so the
   commands need no quotes.
4. **`aix` gets the facts on the laptop, shows them, and asks.** Before a push,
   `aix` fetches the commits into a bare repo on the laptop and shows the
   commits and the files as laptop git finds them, with a warning for
   `.github/`. It gets the default branch and the pull request from GitHub.
   The user must type a random code on `/dev/tty`. A pipe cannot answer, and an
   answer in a paste cannot know the code. With `-json`, `aix` writes the plan
   and the code for the VS Code extension and reads the code from stdin; the
   extension gives it only after the user clicks in a modal dialog. Do not add
   a flag that skips the question.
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
   posted comments on `wdd`; that sends only their ids.)
9. **No deep links.** The pages have no `zed://`, `vscode://`, or `webdiff://`
   links. Do not let a page open an app.

## Rule 2: the sandbox gives data, never code

The pages of the web UI run in a browser on the laptop or the phone, on the
origin of `wdd`. Markup or script from the sandbox on that origin could call
the hub service with the identity of the device, and send requests from the
network position of the device: to hosts of the tailnet that the sandbox
cannot reach, to the LAN, and to sites where the browser has logins.

1. **The sandbox service sends facts, not markup.** Do not add an RPC that
   returns HTML, JavaScript, CSS, or a URL for a client to open.
2. **`wdd` treats each byte from the sandbox as hostile (S4).** It sets a size
   and time limit on each call. It never runs sandbox config, hooks, filters,
   textconv, or diff drivers: it fetches into its own mirrors with its own git
   config (`core.hooksPath=/dev/null`, `transfer.fsckObjects`, no system
   config), and the delta config is the config of `wdd`. It never connects to
   a host or URL that the sandbox supplies. The pull request poll uses only the
   hosts of the config of `wdd`, for a repo and a branch that `internal/prs`
   checks.
3. **The web UI writes sandbox text only as text (D23).** The Go code writes it
   escaped. `app.js` writes it with `textContent` and the CSSOM. Terminal rows
   come as styled runs, not as HTML. The only `innerHTML` is HTML that `wdd`
   made (the file view). The CSP is the strict CSP of safeweb, with inline
   styles only.
4. **Raw files do not run (D24).** The raw file view serves only PNG, JPEG,
   GIF, WebP, and BMP as such, other text as `text/plain`, and other files as
   a download, all with `Content-Security-Policy: sandbox`.
5. **Links are built from checked parts.** A link that the web UI makes is a
   route of `wdd` with checked parts, or a GitHub URL of a repo and a number
   that `wdd` checked. `file://` links of a terminal open only a file of a
   checkout in the file view.
6. **Other sites cannot use the hub service (D25).** The hub service is on the
   API mux of safeweb, which refuses form posts; a Connect call needs a JSON
   or proto content type. The hub service and the GET routes that make a
   change (`/agent/`) refuse a request with `Sec-Fetch-Site` `cross-site` or
   `same-site`.

## Rule 3: listeners only on Tailscale or loopback, with an identity check

- **The sandbox service** listens on loopback (`-sandbox-api-listen`, for a
  `wdd` on the same node, and for development), or on the Tailscale IPs of the
  sandbox (`-sandbox-api-port`) with the node allowlist `-hub-nodes`
  (`tsauth.Allowlist`). The loopback listener accepts only a request with a
  loopback `Host` (`internal/loopback`), so that a web page in a browser on
  the same host cannot use it (DNS rebinding). The sandbox service gives the
  agents nothing that they cannot do themselves.
- **The agent API** is on a Unix socket, `~/.cache/webdiff/agent.sock`, mode
  0600. Only the user of the sandbox, which the agents are, can open it.
- **`wdd`** listens with HTTPS from `tailscale cert` on the Tailscale IPs of
  its node (`-port`), and redirects plain HTTP to it (`-http-redirect-port`).
  Each request goes through `tsauth.Allowlist`: a WhoIs on the local
  `tailscaled`, and only the stable node IDs of `-clients`. The sandbox and the
  workstation are untagged nodes of the same user, so "a node of the owner" is
  not sufficient (S3). `wdd` refuses to start with the sandbox node
  (`-sandbox-node`) in `-clients`, or on the sandbox node with no
  `-insecure-same-node`. The development listener (`-dev-listen`) is on
  loopback only, with the loopback `Host` check.
- Never listen on `0.0.0.0`, `::`, or a LAN address. Do not use `tsnet` or
  another node identity. Do not use Tailscale Serve or Funnel, a reverse proxy,
  or a port forward in front of a listener. Do not add an extra listener, for
  example a debug port or a metrics endpoint.
- Outbound connections from the sandbox and from `wdd` are permitted.
  Examples are maintner, the read-only git proxy, and GitHub without
  credentials.

`aix` opens no listener.

## Rule 4: the sandbox never gets secrets

The sandbox must not hold or receive secret material. Secret material is any
credential, token, or key, and any data that only laptop credentials can read:

- The sandbox service and `wdd` need no credentials. Do not add a feature that
  needs a token on the sandbox or on `wdd`. Put such a feature in `aix`, and
  obey Rule 1.
- `wdd` sends to the sandbox only what the user wrote for the sandbox: input,
  comments that the user sends to an agent, commit messages, and branch
  names (S5). The review drafts of the user stay on `wdd` until the user sends
  them (F6).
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

## Milestone 1: wdd on the sandbox node

Until `wdd` runs on its own workstation (milestone 2), it runs on the sandbox
node with `-insecure-same-node`. Then the sandbox can change the `wdd` binary,
its data (the drafts, the selections, the branch issues), its listeners, and
the certificate of the node. Thus, in milestone 1:

- **The web UI is only as trusted as the sandbox.** A changed `wdd` can serve
  any script on its origin. Rule 2 then protects only against a bug in `wdd`,
  not against a sandbox that changes `wdd`. A page can send requests from the
  network position of the browser. Use a browser profile with no logins for
  the web UI, and do not let it open apps.
- **`aix review` reads the drafts from a `wdd` that the sandbox controls.**
  `aix` still checks each comment as hostile, shows it, and asks (Rule 1).
- Rules 1, 3, and 4 apply in full. The node allowlist of `wdd` still stops
  other devices.

Milestone 2 removes these limits: `wdd` on a workstation that runs nothing
that the sandbox controls (S10), and that the sandbox cannot connect to (S2).

## Known limits

- **Rex Remote Control on the iPhone (an experiment, since 2026-12-19).**
  With Remote Control on in Rex for iOS, each process on each Rex server that
  the app connects to can make the app do any of its actions. That breaks
  Rule 1 for the phone: the sandbox can open URLs on the phone, paste the
  clipboard of the phone into a sandbox pane (iOS asks first unless Rex may
  paste from other apps), type into panes of other servers that the app
  connects to, and close sessions. Rex has no setting that limits the
  actions or asks before each one. robo uses it only to show a pane and to
  scroll (docs/robo/README.md). While it is on, the iPhone app must connect
  to no Rex server other than the sandbox, and "Paste from Other Apps" must
  be "Ask". Never turn it on in the Mac app. A test with harmless values
  (2026-12-19) did each of these with no question: keys into a pane, a
  read and write of text that Rex itself copied, a web URL, an app link,
  and a pane close. A paste of text that another app copied (a password
  from 1Password) made iOS ask; tap "Don't Allow" when the question comes
  without a paste of your own (`~/investigations/2026-12-18-rex-remote-trust`).

- **`aix ssh` shows the sandbox in your terminal.** An interactive shell is
  sandbox output, as with any ssh session.
- **Pushed code runs on GitHub.** A push to a repo can start workflows with the
  secrets of the repo. `aix` shows the changed files and a warning for
  `.github/`, but it cannot see what a change to other files does in CI.
- **The sandbox can lie in its facts**: a branch name, a count, the author of
  a comment. `wdd` shows them as claims of the sandbox. The diff that the user
  reviews comes from git objects in the mirror of `wdd`, with their SHAs, and
  `aix push` checks that HEAD on the sandbox is the SHA that `aix` shows.

## How the code obeys the rules

- **Listeners (rule 3).** `startSandboxAPI` and `startAgentSocket` in
  `cmd/webdiff`; `serve` in `cmd/wdd/main.go`; `internal/tsauth`;
  `internal/loopback`.
- **Hostile facts (rule 2).** `internal/wdd/git.go` and `mirror.go` (the git
  config of `wdd`), the limits of each call in `internal/wdd`, and
  `internal/prs` (the checks of the repo and the branch of a query).
- **Pages (rule 2).** `internal/wdd/web`: `web.Handler` (safeweb, the CSP, and
  `sameOrigin`), the escaped writers, and `app.js` with `textContent`.
  `cmd/webdiff/split_web_test.go` and `internal/wdd/hostile_test.go` test
  hostile text.
- **Reviews (rule 1).** `aix review` reads `ListComments` of `wdd` with
  `hubAPI`, which follows no redirects and limits the size. It checks the
  JSON, shows each comment through `clean`, checks that the head of the pull
  request (from GitHub) is HEAD of the checkout, posts a pending review with
  `gh api`, and deletes the posted comments with `DeleteComments`.
- **VS Code (rule 1).** `runAix` in `vscode/target.js` runs `aix -json`, and
  gives the code only after the dialog. Text from the sandbox goes through
  `plain()`, which removes Markdown links, before VS Code shows it.
- **Push and pull (rules 1, 4, and 6).** `aix` fetches and pushes in a bare
  repo in its cache directory. `cache.git` uses the laptop credentials, only
  for GitHub. `cache.sandboxGit` uses only ssh with `sshArgs`, no credential
  helper, no askpass, and `transfer.fsckObjects`.

When you add a laptop action, add an `aix` command that obeys Rule 1. The VS
Code extension, and later the Mac app, can run it with `-json`. Do not add a
laptop server, a proxy, a URL handler, or a browser extension. Keep `aix`
small, and keep it on the standard library.
