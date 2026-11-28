# Security model

All changes to webdiff must obey these rules. Read this document before you
change code that runs on the laptop, code that reads data from the sandbox on
the laptop, or code that opens a network listener.

## Parts and trust

- **The sandbox** is the VM where the agents run. On it are `webdiff` in
  server mode, the repos and worktrees, and the agent sessions. Agents have
  full access to the user account on the sandbox. Thus an agent can change the
  repos, the git config, the shell startup files, and the `webdiff` binary.
  Agents also redeploy the server. **The sandbox is not trusted.** Every byte
  from the sandbox can come from an attacker. This includes HTML, JavaScript,
  JSON, HTTP status codes and redirects, git objects and refs, remote URLs,
  branch names, ssh output, stderr, and the text in a terminal.
- **The laptop** is the computer of the user. On it are the browser,
  `webdiff client`, `webdiff github`, the VS Code extension, the `webdiff://`
  URL handler, and the editors. The laptop holds the credentials of the user:
  the git credentials and the GitHub login, the ssh keys, and the Tailscale
  identity of the laptop. **The laptop is trusted.**
- **The tailnet** connects the two. Tailscale gives each connection the
  identity of the node and of its user.

## Rule 1: the laptop controls the sandbox, but the sandbox does not control the laptop

The laptop can request pages and APIs from the sandbox and show them. The
sandbox must never cause an action on the laptop, or an action that uses the
credentials of the laptop. An action is anything that changes state or makes
a request: a push, a fetch from GitHub, a GitHub API call, a new process, an
ssh connection, a file write, or an HTTP request to a different host.

To obey this rule:

1. **Only the user starts an action.** An action starts only from a user
   gesture in a UI that the laptop renders. Examples are the VS Code command
   palette and a dialog of the extension, or a page that `webdiff client`
   makes itself. A page, a script, or a link that the sandbox serves must not
   start an action.
2. **Sandbox content must not reach laptop endpoints.** If the laptop serves
   endpoints that do actions, sandbox content must not be able to call them.
   A page that comes from the sandbox through a proxy on the same origin can
   call every endpoint on that origin. Put such endpoints on a different
   origin. Give them a CSRF token that only laptop-rendered pages have, and
   stop framing with `frame-ancestors 'none'`. A check of the `Origin` header
   does not help when the sandbox serves the page. Do not use cookies for this:
   cookies do not separate ports.
3. **No secure contexts for laptop origins.** Browsers treat `localhost`,
   `*.localhost`, and loopback addresses as secure contexts, where a page can
   install a service worker that stays and controls later pages of the origin.
   If sandbox content gets onto such an origin once, for example through a
   port that VS Code forwards, it can control the laptop pages of that origin
   later. Use a plain host name from `/etc/hosts` (for example `webdiff` for
   `127.0.0.1`). The browser decides from the name in the URL, not from the
   address.
4. **The laptop selects the target and applies the policy.** The sandbox can
   suggest values, for example the GitHub repo, the branch, or the name of the
   main branch. The laptop must check each value against configuration on the
   laptop, or against data that the laptop gets from GitHub itself. Before the
   action, show the user the values that the laptop checked.
5. **Do not follow the sandbox to other hosts.** Laptop code must not follow
   HTTP redirects from the sandbox. Git must not follow them either
   (`http.followRedirects=false`). Laptop code must not request a URL or
   connect to a host that the sandbox supplies.
6. **No credentials go to the sandbox.** Git operations against the sandbox
   must not use credential helpers. ssh connections to the sandbox must turn
   off agent, X11, and port forwarding.
7. **Sandbox text is only text.** Show data from the sandbox as plain text.
   Do not render it as Markdown or as HTML in laptop UI. This is important for
   VS Code notifications, which can contain links.
8. **Do not send laptop data back to the sandbox.** Responses and errors from
   laptop actions (git, `gh`, GitHub API) must stay in laptop UI. Do not send
   them to a page that the sandbox controls.
9. **Treat deep links as hostile.** Pages from the sandbox contain `vscode://`,
   `zed://`, and `webdiff://` links. Agent output and Markdown files can also
   contain such links. A sandbox script can open them without a click. A URL
   handler on the laptop must pin the host and validate all input, as the
   `webdiff://` handler does (`deploy/install-url-handler.sh`). Do not select
   "always allow" when the browser asks to open one of these apps.

## Rule 2: the sandbox serves only on Tailscale, with the identity of the node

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

`webdiff client` on the laptop follows the same idea. It listens only on the
Tailscale IPs of the laptop. It accepts only connections from the laptop
itself, and only the host names that it listens on.

## Rule 3: the sandbox never gets secrets

The sandbox must not hold or receive secret material. Secret material is any
credential, token, or key, and any data that only laptop credentials can read:

- webdiff in server mode needs no credentials. Do not add a feature that
  needs a token on the sandbox. Put such a feature on the laptop, and obey
  Rule 1.
- Laptop code must not send credentials to the sandbox. Examples are cookies
  or `Authorization` headers for other sites, ssh agent access, and tokens in
  URLs or in error text.
- Laptop code must not copy data to the sandbox that the sandbox cannot read
  itself. An example is a branch of a private repo that the laptop fetched
  with laptop credentials. The laptop must select the repo, not the sandbox.

The laptop environment must also obey this rule. webdiff cannot enforce these
settings:

- Do not set `ForwardAgent`, `ForwardX11`, or a `RemoteForward` of a gpg
  agent or ssh agent in the `~/.ssh/config` entry of the sandbox.
- VS Code Remote-SSH can give laptop credentials to the remote host. For a
  sandbox window, turn off `git.githubAuthentication` and
  `git.terminalAuthentication`, so that git on the sandbox cannot get a GitHub
  token from the laptop. Turn off `remote.autoForwardPorts`, so that sandbox
  ports do not open on the laptop.

## How the code obeys the rules

- **Server listener (rule 2).** `main` listens on each Tailscale IP of the
  node, and `ownerAuth.middleware` wraps the whole handler.
- **`webdiff client` (rule 1).** The proxy origin (`http://webdiff:8080/`) has
  no endpoints that do actions. The actions server (`client_actions.go`) is on
  a second port (`:8081`), so on a different origin. Both accept only the host
  name in `-hostname`, which cannot be a secure-context host
  (`checkClientHostname`). The default listen address is `127.0.0.1:8080`. A GET shows only a page. An action
  needs a POST with the Origin of the actions server, a same-origin
  `Sec-Fetch-Site`, and the token of the process. The pages send CSP
  `frame-ancestors 'none'`, `X-Frame-Options: DENY`, and
  `Cross-Origin-Opener-Policy: same-origin`. Their buttons work only after
  the page has had the focus for 800 ms. The client refuses wildcard
  addresses in `-listen`. Actions: "send to github" (`/github/send`) and
  review comments to a pull request (`/github/review`). The review page
  shows each comment that it will post, and marks the comments that the
  sandbox says agents wrote. The sandbox page sends the comments to the
  review page with a form; that POST only shows the page.
- **Target selection (rule 1).** `githubSender` accepts only GitHub repos that
  the laptop selects: the github.com remotes of the checkouts in `-repos-dir`
  (default `~/ai` on the laptop), and `-github-repos`. Do not sync that
  directory with the sandbox. It gets the default branch of the repo from GitHub with
  `git ls-remote --symref` and refuses to send to it, and to `main` and
  `master`. Repo owners and names must match `[A-Za-z0-9_.-]+` and cannot be
  `.` or `..`.
- **Requests to the sandbox (rules 1 and 3).** `sandboxHTTP` does not follow
  redirects. Errors do not contain response bodies. `cacheRepo.sandboxGit`
  runs git with no credential helper, no askpass, no `http.extraHeader`, no
  redirects, and only the protocol of the checkout. `sshArgs` turns off agent,
  X11, and port forwarding, environment forwarding, and shared connections,
  for webdiff and for git (`GIT_SSH_COMMAND`). The top directory that the
  sandbox reports must contain the directory of the checkout.
- **Deep links (rule 1).** Through the client, the editor links open the
  `/open` page of the actions server. That page makes the link from the
  `-ssh-host` of the client, and accepts only plain absolute paths. The user
  must click it. Raw links in sandbox pages still depend on the prompt of the
  browser, so do not let the browser always open these apps from the sandbox.
- **VS Code extension (rules 1 and 3).** The user starts each action from the
  command palette. `webdiff github` uses the same repo allowlist, with
  `webdiff.githubRepos` in place of `-github-repos`. Text from the
  sandbox goes through `plain()`, which removes Markdown links, before VS
  Code shows it. In a Remote-SSH window, the extension shows a warning if the
  VS Code settings of rule 3 are on.

When you add a laptop action, put it on the actions server, with a GET page
that shows the action and a POST that `checkPost` accepts. Do not add
endpoints to the proxy origin.
