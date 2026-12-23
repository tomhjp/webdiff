#!/usr/bin/env bash
# Build webdiff and wdd from this checkout and restart both services (see
# deploy/common.sh). Run it after each change, once install.sh did the
# one-time setup.
set -euo pipefail
# shellcheck source=deploy/common.sh
. "$(dirname "$0")/common.sh"

build
write_units
systemctl --user restart "${units[@]}"
sleep 2
status
echo
# wk is not a service: install it, and start again the wk panes that run
# an older binary.
"$(dirname "$0")/restart-wk.sh"
