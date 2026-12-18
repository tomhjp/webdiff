# common.sh has the parts of install.sh and redeploy.sh that both use.
# Source it; do not run it.
#
# On this host, webdiff is two user services (milestone 1 of
# docs/split/README.md):
#
#   webdiff  the sandbox service, on 127.0.0.1:9419, and the agent API
#            on ~/.cache/webdiff/agent.sock. It has no web UI.
#   wdd      the web UI and the hub service, with HTTPS from tailscale
#            cert on the Tailscale IPs of this node (port 443, and a
#            redirect from port 80), for the client nodes of the config
#            only. Also on 127.0.0.1:9420 for wdd ctl on this host.
#
# wdd runs on the sandbox node with -insecure-same-node: the sandbox can
# read and change all of its state until wdd moves to its own
# workstation (milestone 2).
#
# The config is ~/.config/webdiff/env. Change it, then run redeploy.sh.

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# go is not always on the PATH in a bare systemd or cron environment.
export PATH=/usr/local/go/bin:$PATH
conf_dir="${XDG_CONFIG_HOME:-$HOME/.config}/webdiff"
env_file="$conf_dir/env"
state_dir="${XDG_DATA_HOME:-$HOME/.local/share}/webdiff"
bin_dir="$state_dir/bin"
unit_dir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
units=(webdiff wdd)

# build builds webdiff and wdd from this checkout into $bin_dir. A failed
# build leaves the running binaries as they are.
build() {
	mkdir -p "$bin_dir"
	(cd "$repo_root" && go build -o "$bin_dir/webdiff.new" ./cmd/webdiff && go build -o "$bin_dir/wdd.new" ./cmd/wdd)
	# Ports 443 and 80 are privileged. setcap gives the capability to
	# the binary, so the service stays a normal user unit. A new
	# binary loses it, so set it at each build.
	sudo setcap cap_net_bind_service=+ep "$bin_dir/wdd.new"
	mv "$bin_dir/webdiff.new" "$bin_dir/webdiff"
	mv "$bin_dir/wdd.new" "$bin_dir/wdd"
	echo "built from $(cd "$repo_root" && git rev-parse --short HEAD)$(cd "$repo_root" && git diff --quiet HEAD -- || echo '+changes')"
}

# web_url is the URL of the web UI of wdd.
web_url() {
	local host
	host=$(tailscale status --json | jq -r '.Self.DNSName' | sed 's/\.$//')
	if [ "${WDD_PORT}" = 443 ]; then
		echo "https://$host"
	else
		echo "https://$host:$WDD_PORT"
	fi
}

write_units() {
	# shellcheck disable=SC1090
	. "$env_file"
	if [ -z "${WDD_CLIENTS:-}" ]; then
		echo "set WDD_CLIENTS in $env_file" >&2
		exit 1
	fi
	local url
	url=$(web_url)
	mkdir -p "$unit_dir"
	# systemd puts the words of an unbraced \$VAR in separate arguments.
	cat >"$unit_dir/webdiff.service" <<EOF
[Unit]
Description=webdiff: the sandbox service (deploy/redeploy.sh)
After=default.target

[Service]
Type=simple
EnvironmentFile=$env_file
# The code dir: a directory that contains the git repos.
WorkingDirectory=$CODE_DIR
ExecStart=$bin_dir/webdiff -sandbox-api-listen=127.0.0.1:9419 -web-url=$url \$SANDBOX_FLAGS
Restart=on-failure
RestartSec=2
KillMode=process

[Install]
WantedBy=default.target
EOF
	# -dev-listen is for wdd ctl on this host. It has no identity check,
	# but the sandbox can already change all of this wdd.
	cat >"$unit_dir/wdd.service" <<EOF
[Unit]
Description=wdd: the web UI of webdiff (deploy/redeploy.sh)
After=default.target webdiff.service

[Service]
Type=simple
EnvironmentFile=$env_file
ExecStart=$bin_dir/wdd serve -sandbox http://127.0.0.1:9419 -port \${WDD_PORT} -http-redirect-port \${WDD_REDIRECT_PORT} -clients \${WDD_CLIENTS} -sandbox-node \${WDD_SANDBOX_NODE} -insecure-same-node -dev-listen 127.0.0.1:9420 \$WDD_FLAGS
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
	echo
	echo "web UI:  $(web_url)/"
	echo "aix:     hub $(web_url)"
	echo "agents:  curl --unix-socket ~/.cache/webdiff/agent.sock http://agent/api/review/diff?path=\$PWD"
	echo "here:    $bin_dir/wdd ctl home   (wdd on 127.0.0.1:9420)"
}
