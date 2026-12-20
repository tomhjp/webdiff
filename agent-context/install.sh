#!/bin/sh
# install.sh: give the branch context of wk to pi and Claude Code. It
# adds pi-context.ts to the "extensions" of ~/.pi/agent/settings.json,
# and claude-context.sh to the SessionStart hooks of
# ~/.claude/settings.json. Both point into this checkout. You can run it
# again: it changes a settings file only if it is different, and it keeps
# a backup of the old file.
set -eu

dir=$(cd "$(dirname "$0")" && pwd)

node - "$dir" <<'JS'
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
	const ext = path.join(dir, "pi-context.ts");
	s.extensions = s.extensions ?? [];
	if (!s.extensions.includes(ext)) s.extensions.push(ext);
});

update(path.join(os.homedir(), ".claude/settings.json"), (s) => {
	const command = path.join(dir, "claude-context.sh");
	s.hooks = s.hooks ?? {};
	const groups = (s.hooks.SessionStart = s.hooks.SessionStart ?? []);
	const has = groups.some((g) => (g.hooks ?? []).some((h) => h.command === command));
	if (!has) groups.push({ hooks: [{ type: "command", command, timeout: 5 }] });
});
JS
