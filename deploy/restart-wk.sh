#!/usr/bin/env bash
# restart-wk.sh installs wk from this checkout (go install ./cmd/wk), and
# starts again each wk diff and wk nav that runs an older binary. Run it
# after each change to wk; redeploy.sh runs it too.
#
# It sends SIGUSR1. wk then starts the new binary in its place (exec),
# in the same Rex block, and keeps the state of the view: the diff and
# the file of a file pane, the file pane and the open changes of the
# navigator (internal/wkdiff/restart.go). A wk from before restart.go
# stops on SIGUSR1, so the script does not signal it: it tells you to
# close and open that pane again.
set -euo pipefail
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH=/usr/local/go/bin:$PATH

marker=wk-restart-on-sigusr1-v1 # wkdiff.RestartMarker

cd "$repo_root"
go install ./cmd/wk
bin_dir=$(go env GOBIN)
if [ -z "$bin_dir" ]; then
	bin_dir="$(go env GOPATH)/bin"
fi
bin="$bin_dir/wk"
if ! grep -qa "$marker" "$bin"; then
	echo "restart-wk: $bin does not have $marker" >&2
	exit 1
fi

restarted=()
old=0
for pid in $(pgrep -u "$(id -u)" -x wk || true); do
	exe=$(readlink "/proc/$pid/exe" 2>/dev/null) || continue
	# Only a process of the binary of go install, that was replaced
	# since it started (Linux adds " (deleted)" to the link).
	[ "$exe" = "$bin (deleted)" ] || continue
	mapfile -d '' -t args <"/proc/$pid/cmdline" || continue
	case "${args[1]:-}" in
	diff | nav) ;;
	*) continue ;;
	esac
	case " ${args[*]} " in
	*" -print "* | *" -print=true "*) continue ;;
	esac
	if ! grep -qa "$marker" "/proc/$pid/exe"; then
		echo "pid $pid (wk ${args[1]} in $(readlink "/proc/$pid/cwd" 2>/dev/null)): too old to restart; close and open its pane again"
		old=$((old + 1))
		continue
	fi
	kill -USR1 "$pid"
	restarted+=("$pid")
done

# The process ID stays the same after exec. Wait until each one runs
# the new binary.
failed=0
for pid in "${restarted[@]}"; do
	ok=false
	for _ in $(seq 50); do
		if [ ! -e "/proc/$pid" ]; then
			break
		fi
		if [ "$(readlink "/proc/$pid/exe" 2>/dev/null)" = "$bin" ]; then
			ok=true
			break
		fi
		sleep 0.1
	done
	if $ok; then
		echo "pid $pid: restarted"
	else
		echo "pid $pid: did not restart (see \$XDG_RUNTIME_DIR/wk/wk.log)" >&2
		failed=$((failed + 1))
	fi
done
echo "restart-wk: ${#restarted[@]} restarted, $failed failed, $old too old"
[ "$failed" = 0 ]
