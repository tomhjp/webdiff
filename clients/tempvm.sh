#!/bin/sh
# tempvm.sh builds, tests, and runs the clients on a tempvm Mac, from a
# Linux host with no Xcode (docs/split/README.md, E3). Run it from any
# directory.
#
#   tempvm.sh test            swift test of WebdiffKit; the snapshot PNGs
#                             come back to $OUT (default /tmp/webdiff-clients)
#   tempvm.sh build           xcodegen, then xcodebuild of both apps
#   tempvm.sh e2e <root.tgz>  run webdiff (-web-ui=false) and wdd on the
#                             Mac, on the test root in root.tgz; a setup.sh
#                             in it runs first
#   tempvm.sh ios [<checkout>] run the iOS app in the simulator against the
#                             wdd of e2e, and take a screenshot; with a
#                             checkout ("worktrees/<name>"), open its diff
#   tempvm.sh mac [<checkout>] the same for the macOS app
#   tempvm.sh delete          delete the VM
#
# The VM has the handle $VM (default darwin-handle-webdiff). It stays
# for 3 hours with no connection.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
top=$(cd "$here/.." && pwd)
VM=${VM:-darwin-handle-webdiff}
OUT=${OUT:-/tmp/webdiff-clients}
mkdir -p "$OUT"
vm() {
	ssh -o BatchMode=yes -- "$VM@tempvm" --ttl=3h -- "$@" 2>&1 |
		sed -e '/^\[/d' -e '/client_global_hostkeys/d' -e '/^Attaching/d' -e '/^To attach/d' -e '/^Or reconnect/d' \
			-e '/^This VM stays/d' -e '/now stays alive/d' -e '/^To clone/d' -e '/^Run .\/get/d' -e '/^VM ready/d' -e '/^Creating/d' -e '/booting\.\.\.$/d'
}
sync() {
	tar czf - -C "$here" --exclude .build --exclude '*.xcodeproj' --exclude DerivedData . |
		ssh -o BatchMode=yes -- "$VM@tempvm" -- 'rm -rf clients && mkdir clients && tar xzf - -C clients' 2>/dev/null
}
xcodegen() {
	vm 'test -x xcodegen/bin/xcodegen || (curl -sSL -o xg.zip https://github.com/yonaskolb/XcodeGen/releases/latest/download/xcodegen.zip && unzip -q -o xg.zip)'
}
case "${1:-}" in
test)
	vm true
	sync
	if [ -n "${SAMPLE:-}" ]; then
		ssh -o BatchMode=yes -- "$VM@tempvm" -- 'cat > sample.pb' < "$SAMPLE" 2>/dev/null
		sample=WEBDIFF_SAMPLE_DIFF=\$HOME/sample.pb
	else
		sample=
	fi
	vm "rm -rf snapshots; cd clients/WebdiffKit && $sample WEBDIFF_SNAPSHOTS=\$HOME/snapshots swift test 2>&1 | grep -E 'error|warning: |✔|✘|passed|failed' | grep -v '^.*Test run started' | tail -30"
	ssh -o BatchMode=yes -- "$VM@tempvm" -- 'tar czf - -C snapshots .' 2>/dev/null | tar xzf - -C "$OUT" && ls "$OUT"
	;;
build)
	vm true
	sync
	xcodegen
	vm 'cd clients && ../xcodegen/bin/xcodegen generate -q && for s in WebdiffiOS WebdiffMac; do
		if [ $s = WebdiffiOS ]; then d="generic/platform=iOS Simulator"; else d="platform=macOS"; fi
		echo "== $s"; xcodebuild -project Webdiff.xcodeproj -scheme $s -destination "$d" -derivedDataPath ../dd -jobs 2 build 2>&1 | grep -E "error:|warning: .*\.swift|BUILD" | sort -u | tail -20; done'
	;;
e2e)
	[ $# -ge 2 ] || { echo "usage: tempvm.sh e2e <root.tgz>" >&2; exit 2; }
	(cd "$top" && GOOS=darwin GOARCH=arm64 go build -o "$OUT/darwin/webdiff" ./cmd/webdiff && GOOS=darwin GOARCH=arm64 go build -o "$OUT/darwin/wdd" ./cmd/wdd)
	vm 'pkill -f "bin/webdiff -web-ui" ; pkill -f "bin/wdd serve" ; sleep 1; rm -rf e2e && mkdir -p e2e/bin e2e/root e2e/cache e2e/wdd'
	tar czf - -C "$OUT/darwin" webdiff wdd | ssh -o BatchMode=yes -- "$VM@tempvm" -- 'tar xzf - -C e2e/bin' 2>/dev/null
	ssh -o BatchMode=yes -- "$VM@tempvm" -- 'tar xzf - -C e2e/root' < "$2" 2>/dev/null
	vm 'cd e2e/root && if [ -x setup.sh ]; then ./setup.sh; fi && (XDG_CACHE_HOME=$HOME/e2e/cache nohup ../bin/webdiff -web-ui=false -sandbox-api-listen=127.0.0.1:9419 -terminal=tmux -pr-poll=0 > ../webdiff.log 2>&1 < /dev/null &) &&
		for i in $(seq 60); do grep -q "Sandbox service on" ../webdiff.log && break; sleep 1; done &&
		(nohup ../bin/wdd serve -sandbox http://127.0.0.1:9419 -dev-listen 127.0.0.1:9420 -data $HOME/e2e/wdd > ../wdd.log 2>&1 < /dev/null &) && sleep 2 && tail -3 ../webdiff.log ../wdd.log && ../bin/wdd ctl home | head -20'
	;;
ios)
	vm true
	open=${2:-}
	vm "D='iPhone 18 Pro'; xcrun simctl boot \"\$D\" 2>/dev/null; xcrun simctl bootstatus \"\$D\" -b >/dev/null 2>&1
		APP=\$(find dd/Build/Products -name WebdiffiOS.app -path '*iphonesimulator*' | head -1)
		xcrun simctl install \"\$D\" \"\$APP\" && xcrun simctl terminate \"\$D\" net.ts.webdiff 2>/dev/null
		SIMCTL_CHILD_WEBDIFF_HUB_URL=http://127.0.0.1:9420 SIMCTL_CHILD_WEBDIFF_OPEN='$open' xcrun simctl launch \"\$D\" net.ts.webdiff && sleep ${WAIT:-6} && xcrun simctl io \"\$D\" screenshot /tmp/ios.png >/dev/null 2>&1; xcrun simctl terminate \"\$D\" net.ts.webdiff"
	name=ios-$(echo "${open:-home}" | tr / -).png
	ssh -o BatchMode=yes -- "$VM@tempvm" -- 'cat /tmp/ios.png' > "$OUT/$name" 2>/dev/null
	echo "$OUT/$name"
	;;
mac)
	vm true
	open=${2:-}
	vm "pkill -x WebdiffMac || true; APP=\$(find dd/Build/Products -name WebdiffMac.app | head -1)
		(WEBDIFF_HUB_URL=http://127.0.0.1:9420 WEBDIFF_OPEN='$open' nohup \"\$APP/Contents/MacOS/WebdiffMac\" > /tmp/mac.log 2>&1 &) && sleep ${WAIT:-6} &&
		osascript -e 'tell application \"System Events\" to set frontmost of (first process whose name is \"WebdiffMac\") to true' && sleep 1 &&
		screencapture -x /tmp/mac.png; tail -3 /tmp/mac.log"
	name=mac-$(echo "${open:-home}" | tr / -).png
	ssh -o BatchMode=yes -- "$VM@tempvm" -- 'cat /tmp/mac.png' > "$OUT/$name" 2>/dev/null
	echo "$OUT/$name"
	;;
delete)
	ssh -o BatchMode=yes -- "$VM@tempvm" --delete 2>&1 | grep -i deleted
	;;
*)
	sed -n '2,20p' "$0"
	exit 2
	;;
esac
