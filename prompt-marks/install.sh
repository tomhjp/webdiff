#!/bin/sh
# install.sh: use the prompt-marks extension in pi. It adds
# pi-prompt-marks.ts to the "extensions" of ~/.pi/agent/settings.json,
# where it points into this checkout. You can run it again: it changes the
# settings file only if it is different, and it keeps a backup of the old
# file.
set -eu

dir=$(cd "$(dirname "$0")" && pwd)

node - "$dir" <<'JS'
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const file = path.join(os.homedir(), ".pi/agent/settings.json");
const ext = path.join(process.argv[2], "pi-prompt-marks.ts");
const data = fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8")) : {};
data.extensions = data.extensions ?? [];
if (data.extensions.includes(ext)) {
	console.log(`${file}: no change`);
	process.exit(0);
}
data.extensions.push(ext);
if (fs.existsSync(file)) {
	const stamp = new Date().toISOString().replace(/[-:]/g, "").replace(/\..*/, "Z");
	fs.copyFileSync(file, `${file}.backup-${stamp}`);
}
fs.mkdirSync(path.dirname(file), { recursive: true });
fs.writeFileSync(file, JSON.stringify(data, null, 2) + "\n");
console.log(`${file}: updated`);
JS
