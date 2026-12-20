#!/bin/bash
# A probe: does Rex for iOS send terminal.url_clicked when you tap an
# OSC 8 link with a custom scheme? Each tap that reaches the server shows
# below and goes to /tmp/wk-linkprobe.log.
link() { printf '\e]8;;%s\e\\%s\e]8;;\e\\' "$1" "$2"; }
printf '\e[1mwk link probe\e[0m\r\n\r\n'
printf 'Tap each link. Taps that reach the server show at the bottom.\r\n\r\n'
for i in $(seq 1 3); do
  printf '  '; link "wk:f/$i" "[wk:f/$i] tap me — custom scheme wk:"; printf '\r\n\r\n'
done
printf '  '; link "wk://f/9" "[wk://f/9] custom scheme with //"; printf '\r\n\r\n'
printf '  a whole line as a link:\r\n'
link "wk:row/42" "$(printf '%*s' 46 '' | tr ' ' '=')"; printf '\r\n\r\n'
for i in $(seq 1 60); do printf '  filler %02d: ' $i; link "wk:row/$i" "line $i is a link"; printf '\r\n'; done
printf '\r\n--- events ---\r\n'
rex events -s "$REX_SESSION" --json | grep --line-buffered -E 'url_clicked|selection_copied' | tee -a /tmp/wk-linkprobe.log | sed -u 's/$/\r/'
