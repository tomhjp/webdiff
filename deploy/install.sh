#!/usr/bin/env bash
# One-time setup of webdiff on this host: the config, the user services
# webdiff and wdd (see deploy/common.sh), and linger. It is safe to run it
# again. Use redeploy.sh after a change.
#
#   deploy/install.sh [code dir]
#
# The code dir is the directory that contains the git repos. The default
# is the parent directory of this checkout.
set -euo pipefail
# shellcheck source=deploy/common.sh
. "$(dirname "$0")/common.sh"

code_dir="$(cd "${1:-$repo_root/..}" && pwd)"

if [ ! -e "$env_file" ]; then
	mkdir -p "$conf_dir"
	self=$(tailscale status --json | jq -r .Self.ID)
	cat >"$env_file" <<EOF2
# Config of webdiff and wdd (deploy/common.sh). Run deploy/redeploy.sh
# after a change.

# The directory that contains the git repos.
CODE_DIR=$code_dir
# Flags of the sandbox service (the agent of new sessions, the branch
# prefix, the repos that are developed on main).
SANDBOX_FLAGS="-agent=pi -branch-prefix=tomhjp/"
# The HTTPS port of wdd on the Tailscale IPs of this node, and the port
# that redirects plain HTTP to it.
WDD_PORT=443
WDD_REDIRECT_PORT=80
# The stable node IDs (tailscale status --json) of the clients that can
# use wdd, for example the laptop and the phone. Separate them with
# commas.
WDD_CLIENTS=
# This node. wdd refuses it as a client.
WDD_SANDBOX_NODE=$self
# Other flags of wdd: the sources of the pull requests, and the branch
# issues of the webdiff of before the split.
WDD_FLAGS="-maintner=http://maintner.corp.ts.net -git-proxy=git://rogitproxy.corp.ts.net -import-branch-issues=$conf_dir/branch-issues.json"
EOF2
	echo "wrote $env_file: set WDD_CLIENTS, then run deploy/install.sh again"
	exit 1
fi

build
write_units

# Linger lets the user services run with no login session, so that they
# stay up after a logout and start at boot.
sudo loginctl enable-linger "$USER"
systemctl --user enable "${units[@]}" >/dev/null
systemctl --user restart "${units[@]}"
sleep 2
status
