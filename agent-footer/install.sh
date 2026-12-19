#!/bin/sh
# install.sh: use the agent footer in pi and Claude Code. It adds
# pi-footer.ts to the "extensions" of ~/.pi/agent/settings.json, and
# sets the "statusLine" of ~/.claude/settings.json to
# claude-statusline.mjs. Both point into this checkout, so a change here
# applies to new sessions (and to pi after /reload). You can run it
# again: it changes a settings file only if it is different, and it
# keeps a backup of the old file.
set -eu

dir=$(cd "$(dirname "$0")" && pwd)

node - "$dir" <<'EOF'
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const dir = process.argv[2];

function update(file, change) {
	let data = {};
	if (fs.existsSync(file)) data = JSON.parse(fs.readFileSync(file, "utf8"));
	const before = JSON.stringify(data);
	change(data);
	if (JSON.stringify(data) === before) {
		console.log(`${file}: no change`);
		return;
	}
	if (fs.existsSync(file)) {
		const stamp = new Date().toISOString().replace(/[-:]/g, "").replace(/\..*/, "Z");
		fs.copyFileSync(file, `${file}.backup-${stamp}`);
	}
	fs.mkdirSync(path.dirname(file), { recursive: true });
	fs.writeFileSync(file, JSON.stringify(data, null, 2) + "\n");
	console.log(`${file}: updated`);
}

update(path.join(os.homedir(), ".pi/agent/settings.json"), (s) => {
	const ext = path.join(dir, "pi-footer.ts");
	s.extensions = s.extensions ?? [];
	if (!s.extensions.includes(ext)) s.extensions.push(ext);
});

update(path.join(os.homedir(), ".claude/settings.json"), (s) => {
	s.statusLine = {
		type: "command",
		command: `node ${path.join(dir, "claude-statusline.mjs")}`,
		padding: 0,
		refreshInterval: 15,
	};
});
EOF
