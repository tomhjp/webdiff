#!/bin/bash
# rexshot.sh: a screenshot of robo diff as a real Rex terminal shows it.
#
# usage: rexshot.sh COLS ROWS DIR OUT.png [robo diff flags...]
#
# It runs robo diff in a new Rex session on this host, sets the terminal
# size, reads the screen and scrollback as Rex's own HTML (the format
# method of the terminal block), and takes a screenshot of the top with
# a headless Chromium. Environment:
#   ROBO       the robo binary (default: robo on PATH)
#   SHOT_H     the height of the screenshot in pixels (default 900)
#   SHOT_KEYS  keys to type into robo diff before the screenshot
#   SHOT_KEEP  keep the session (its IDs are in /tmp/rexshot.ids)
#   CHROME     a headless Chromium (default: the Playwright one)
set -e
cols=$1 rows=$2 dir=$3 out=$4; shift 4
here=$(cd "$(dirname "$0")" && pwd)
robo=${ROBO:-robo}
chrome=${CHROME:-$(ls -d ~/.cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell | tail -1)}
json=$(rex new "robo-shot-$$" --cwd "$dir" --json -- "$robo" diff -log /tmp/robo.log "$@")
S=$(echo "$json" | python3 -c 'import json,sys;print(json.load(sys.stdin)["session_id"])')
B=$(echo "$json" | python3 -c 'import json,sys;print(json.load(sys.stdin)["initial_windows"][0]["block_ids"][0])')
sleep 0.5
# The CLI client that made the block owns its size, so take the block
# and resize it in one connection.
rex do -s "$S" "$here/resize.lua" b="$B" c="$cols" r="$rows" >/dev/null
sleep "${SHOT_WAIT:-1}"
if [ -n "$SHOT_KEYS" ]; then
	rex block call -s "$S" -b "$B" write "{\"data\":\"$SHOT_KEYS\"}" >/dev/null
	sleep 1
fi
rex block call -s "$S" -b "$B" format '{"format":"html","max_bytes":900000}' > /tmp/rexshot.json
echo "$S $B" > /tmp/rexshot.ids
[ -n "$SHOT_KEEP" ] || rex kill "$S" >/dev/null 2>&1 || true
python3 - <<'PY'
import json
base=['#1d1f21','#cc6666','#b5bd68','#f0c674','#81a2be','#b294bb','#8abeb7','#c5c8c6',
      '#969896','#d54e53','#b9ca4a','#e7c547','#7aa6da','#c397d8','#70c0b1','#eaeaea']
lv=[0,95,135,175,215,255]
cols=base+['#%02x%02x%02x'%(lv[r],lv[g],lv[b]) for r in range(6) for g in range(6) for b in range(6)]
cols+=['#%02x%02x%02x'%((8+10*i,)*3) for i in range(24)]
css=':root{'+';'.join('--vt-palette-%d:%s'%(i,c) for i,c in enumerate(cols))+'}'
h=json.load(open('/tmp/rexshot.json')).get('content','')
open('/tmp/rexshot.html','w').write('<html><head><meta charset="utf-8"><style>'+css+
  ' body{margin:0;background:#1d1f21;color:#c5c8c6} div{font:13px/1.35 "DejaVu Sans Mono",monospace}</style></head><body>'+h+'</body></html>')
PY
"$chrome" --no-sandbox --hide-scrollbars --window-size=$((cols * 8 + 24)),${SHOT_H:-900} \
	--screenshot="$out" file:///tmp/rexshot.html >/dev/null 2>&1
