#!/usr/bin/env bash
# split-dev.sh runs the sandbox service and wdd of the split
# (docs/split/README.md) on this host, next to the webdiff service of
# today, so that the SwiftUI clients and aix can use them. It is for tests
# before there is a workstation for wdd: wdd runs on the sandbox node with
# -insecure-same-node, so the sandbox can read and change all of its state.
#
#   deploy/split-dev.sh install   write the config and the units, build, start
#   deploy/split-dev.sh deploy    build from this checkout and restart both
#   deploy/split-dev.sh status    the state of both units, and the URLs
#   deploy/split-dev.sh logs      follow the logs of both units
#   deploy/split-dev.sh stop      stop both units
#   deploy/split-dev.sh uninstall stop and remove the units (the data stays)
#
# The two services:
#
#   webdiff-split-sandbox  webdiff -web-ui=false from this checkout: only the
#                          sandbox service, on 127.0.0.1:9419, and the agent
#                          socket. It has its own cache dir, so its private
#                          indexes, export repos, history, and review comments
#                          do not mix with the webdiff of today. It does not
#                          pull the repos (-pull=false). The Rex sessions are
#                          the same.
#   webdiff-split-wdd      wdd on the Tailscale IPs of this node, with HTTPS
#                          from tailscale cert, for the nodes in WDD_CLIENTS,
#                          and on 127.0.0.1:9420 for wdd ctl on this host.
#
# The config is ~/.config/webdiff-split/env. Change it, then run deploy.
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
export PATH=/usr/local/go/bin:$PATH
conf_dir="${XDG_CONFIG_HOME:-$HOME/.config}/webdiff-split"
env_file="$conf_dir/env"
state_dir="${XDG_DATA_HOME:-$HOME/.local/share}/webdiff-split"
bin_dir="$state_dir/bin"
unit_dir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
units=(webdiff-split-sandbox webdiff-split-wdd)

build() {
	mkdir -p "$bin_dir"
	# Build to a temporary name, so that a failed build leaves the
	# running binaries as they are.
	(cd "$repo_root" && go build -o "$bin_dir/webdiff.new" ./cmd/webdiff && go build -o "$bin_dir/wdd.new" ./cmd/wdd)
	mv "$bin_dir/webdiff.new" "$bin_dir/webdiff"
	mv "$bin_dir/wdd.new" "$bin_dir/wdd"
	echo "built from $(cd "$repo_root" && git rev-parse --short HEAD)$(cd "$repo_root" && git diff --quiet HEAD -- || echo '+changes')"
}

write_env() {
	mkdir -p "$conf_dir"
	if [ -e "$env_file" ]; then
		return
	fi
	self=$(tailscale status --json | jq -r .Self.ID)
	cat >"$env_file" <<EOF
# Config of deploy/split-dev.sh. Run "deploy/split-dev.sh deploy" after a change.

# The directory of the repos, as for the webdiff service of today.
CODE_DIR=$HOME/ai
# Flags of the sandbox service (the agent of new sessions, the branch prefix).
SANDBOX_FLAGS="-agent=pi -branch-prefix=tomhjp/ -develop-on-main=webdiff"
# The port of wdd on the Tailscale IPs of this node.
WDD_PORT=8443
# The stable node IDs (tailscale status --json) of the clients that can use
# wdd: the Mac and the iPhone. Separate them with commas.
WDD_CLIENTS=
# This node. wdd refuses it as a client.
WDD_SANDBOX_NODE=$self
# Other flags of wdd: the sources of the pull requests, and the branch
# issues of the webdiff of today.
WDD_FLAGS="-maintner=http://maintner.corp.ts.net -git-proxy=git://rogitproxy.corp.ts.net -import-branch-issues=$HOME/.config/webdiff/branch-issues.json"
EOF
	echo "wrote $env_file"
}

write_units() {
	# shellcheck disable=SC1090
	. "$env_file"
	if [ -z "${WDD_CLIENTS:-}" ]; then
		echo "set WDD_CLIENTS in $env_file" >&2
		exit 1
	fi
	mkdir -p "$unit_dir"
	# systemd puts the words of an unbraced \$VAR in separate arguments.
	cat >"$unit_dir/webdiff-split-sandbox.service" <<EOF
[Unit]
Description=webdiff split: the sandbox service (deploy/split-dev.sh)
After=default.target

[Service]
Type=simple
EnvironmentFile=$env_file
# A cache dir of its own: see deploy/split-dev.sh.
Environment=XDG_CACHE_HOME=$state_dir/cache
WorkingDirectory=$CODE_DIR
ExecStart=$bin_dir/webdiff -web-ui=false -sandbox-api-listen=127.0.0.1:9419 -pull=false \$SANDBOX_FLAGS
Restart=on-failure
RestartSec=2

[Install]
WantedBy=default.target
EOF
	# -dev-listen is for wdd ctl on this host. It has no identity check,
	# but the sandbox can already change all of this wdd.
	cat >"$unit_dir/webdiff-split-wdd.service" <<EOF
[Unit]
Description=webdiff split: wdd (deploy/split-dev.sh)
After=default.target webdiff-split-sandbox.service

[Service]
Type=simple
EnvironmentFile=$env_file
ExecStart=$bin_dir/wdd serve -sandbox http://127.0.0.1:9419 -data $state_dir/wdd -port \${WDD_PORT} -clients \${WDD_CLIENTS} -sandbox-node \${WDD_SANDBOX_NODE} -insecure-same-node -dev-listen 127.0.0.1:9420 \$WDD_FLAGS
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
EOF
	systemctl --user daemon-reload
}

status() {
	systemctl --user --no-pager status "${units[@]}" | grep -E '●|Active:|Main PID' || true
	# shellcheck disable=SC1090
	. "$env_file"
	host=$(tailscale status --json | jq -r '.Self.DNSName' | sed 's/\.$//')
	echo
	echo "clients:  https://$host:$WDD_PORT"
	echo "aix:      hub https://$host:$WDD_PORT"
	echo "agents:   curl --unix-socket $state_dir/cache/webdiff/agent.sock http://agent/api/review/diff?path=\$PWD"
	echo "here:     $bin_dir/wdd ctl home   (wdd on 127.0.0.1:9420)"
}

case "${1:-}" in
install)
	write_env
	write_units
	build
	systemctl --user enable "${units[@]}" >/dev/null
	systemctl --user restart "${units[@]}"
	sleep 2
	status
	;;
deploy)
	build
	write_units
	systemctl --user restart "${units[@]}"
	sleep 2
	status
	;;
status)
	status
	;;
logs)
	journalctl --user -f -u webdiff-split-sandbox -u webdiff-split-wdd
	;;
stop)
	systemctl --user stop "${units[@]}"
	;;
uninstall)
	systemctl --user disable --now "${units[@]}" || true
	rm -f "$unit_dir/webdiff-split-sandbox.service" "$unit_dir/webdiff-split-wdd.service"
	systemctl --user daemon-reload
	echo "removed the units; the config ($conf_dir) and the data ($state_dir) stay"
	;;
*)
	sed -n '2,28p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac
