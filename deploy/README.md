# Deploying webdiff

On the sandbox, webdiff is two user services (milestone 1 of
[docs/split](../docs/split/README.md)):

- `webdiff`: the sandbox service on `127.0.0.1:9419`, and the agent API on
  `~/.cache/webdiff/agent.sock`. It runs in the code dir (the directory that
  contains the repos).
- `wdd`: the web UI and the hub service, with HTTPS from `tailscale cert` on
  port 443 of the Tailscale IPs, and a redirect from port 80. Only the client
  nodes of the config can connect. It also listens on `127.0.0.1:9420` for
  `wdd ctl` on this host. It runs with `-insecure-same-node` until it moves to
  its own workstation (milestone 2): see `docs/security.md`.

Both binaries go to `~/.local/share/webdiff/bin`. `wdd` keeps its data in
`~/.local/share/wdd`, and the sandbox service in `~/.cache/webdiff`.

## Prerequisites

Go, `jq`, Tailscale with MagicDNS and HTTPS certificates on the tailnet, sudo
(for `setcap` and `loginctl enable-linger`), Rex, and delta with a git config
that uses it (`core.pager = delta`) for the look of the diffs.

## First time setup

```
deploy/install.sh [code dir]
```

The first run writes the config, `~/.config/webdiff/env`, and stops. Set
`WDD_CLIENTS` (the stable node IDs of the laptop and the phone, from
`tailscale status --json`), and run it again. It builds both binaries, writes
the units `~/.config/systemd/user/{webdiff,wdd}.service`, enables linger, and
starts both services. The default code dir is the parent directory of this
checkout.

## Updates

```
deploy/redeploy.sh
```

It builds both binaries from the checkout, writes the units again from the
config, and restarts both services. Run it also after a change of the config.
At the end it runs `deploy/restart-wk.sh`.

## wk

```
deploy/restart-wk.sh
```

It installs `wk` (`go install ./cmd/wk`, to `~/go/bin`), and starts each
`wk diff` and `wk nav` that runs an older binary again, in the same Rex
pane, with the same view (`internal/wkdiff/restart.go`). Run it after each
change to wk. A wk from before the restart support does not restart: the
script tells you which panes to close and open again.

## Logs

```
journalctl --user -f -u webdiff -u wdd
```
