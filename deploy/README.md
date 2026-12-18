# Deploying webdiff

Run as a user systemd unit listening on port 80 over tailscale.

## First time setup

Check out the repo and run:

```
deploy/install.sh
```

Installs a user unit to `~/.config/systemd/user/webdiff.service`, enables linger,
then enables and starts the service.

By default it assumes you check out all repos into the same directory, including
webdiff, but if you want to serve repos from a different folder, pass it as an
arg:

```
deploy/install.sh ~/code
```

## Updates

```
deploy/redeploy.sh
```

## The split, for tests

`deploy/split-dev.sh` runs the sandbox service and `wdd` of the split
(`docs/split/README.md`) as two more user services, `webdiff-split-sandbox`
and `webdiff-split-wdd`, next to the `webdiff` service. Run `install` one
time, then `deploy` after each change. `status` shows the URLs, `logs` follows
both logs, and `uninstall` removes the units.
