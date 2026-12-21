#!/usr/bin/env python3
"""tapprobe.py: what does Rex for iOS tell a program when you tap or
select text in a scrollback pane?

    tapprobe.py LOG [mouse]

It prints 150 numbered lines, then logs to LOG each input byte sequence
from the terminal (mouse reports, if "mouse" turns on mouse reporting with
modes 1000 and 1006), and the selection_copied and url_clicked events of
its block (from "rex events"). It never prints after the lines, so the
scrollback stays where you scroll it.
"""

import json
import os
import subprocess
import sys
import termios
import threading
import time
import tty

log_path = sys.argv[1]
mouse = len(sys.argv) > 2 and sys.argv[2] == "mouse"
block = os.environ.get("REX_BLOCK", "")


def log(kind, data):
    with open(log_path, "a") as f:
        f.write(json.dumps({"t": round(time.time(), 3), "mouse": mouse, "kind": kind, "data": data}) + "\n")


def events():
    p = subprocess.Popen(["rex", "events", "-s", block, "--json"], stdout=subprocess.PIPE, text=True)
    for line in p.stdout:
        if "selection_copied" in line or "url_clicked" in line:
            try:
                ev = json.loads(line)
                inner = ev["payload"]["event"]["payload"]
                if inner.get("block_id") != block:
                    continue
                log(inner.get("name"), inner.get("payload"))
            except Exception as e:  # noqa: BLE001
                log("error", repr(e) + " " + line[:300])


threading.Thread(target=events, daemon=True).start()
out = []
for i in range(1, 151):
    out.append("%4d │ line %03d: tap or select me %s\r\n" % (i, i, "(mouse reporting ON)" if mouse else "(no mouse reporting)"))
sys.stdout.write("".join(out))
if mouse:
    sys.stdout.write("\x1b[?1000h\x1b[?1006h")
sys.stdout.flush()
log("start", {"block": block})
tty.setraw(0)
try:
    while True:
        b = os.read(0, 256)
        if not b:
            break
        log("input", repr(b))
finally:
    if mouse:
        sys.stdout.write("\x1b[?1000l\x1b[?1006l")
