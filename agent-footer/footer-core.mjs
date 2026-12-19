// footer-core: the git stats and the line layout of the agent footers.
// The pi footer (pi-footer.ts) and the Claude Code status line
// (claude-statusline.mjs) use this module.
//
//   ~/ai/webdiff (main)
//   3 commits +120 -4 ●                         $1.23 42% opus-5-5 high
//
// The left side is the size of the branch: the commits after the
// merge-base of HEAD and the main branch, and the line counts of the
// working tree (with untracked files) against that merge-base. "●"
// shows that there are uncommitted changes. The right side is the
// estimated session cost, the context fullness, and the last "/"
// segment of the model ID without the "claude-" prefix, then the
// thinking level.
//
// When the line is too wide, the layout first shortens the thinking
// level, then drops the commit count, then truncates the diff stats.
//
// fg(color, text) colors text. The colors are "dim", "muted",
// "success", "error", and "warning". All text is ASCII, "●", or "…",
// so the width of a string is its length.

import { execFile } from "node:child_process";
import { open } from "node:fs/promises";
import { join } from "node:path";

const MAX_UNTRACKED = 500;
const MAX_UNTRACKED_BYTES = 4 << 20;
const MAIN_REFS = [
	"refs/remotes/origin/main",
	"refs/remotes/origin/master",
	"refs/heads/main",
	"refs/heads/master",
];

function git(cwd, args) {
	return new Promise((resolve, reject) => {
		execFile(
			"git",
			["--no-optional-locks", ...args],
			{ cwd, maxBuffer: 64 << 20, timeout: 20_000 },
			(err, stdout) => (err ? reject(err) : resolve(stdout)),
		);
	});
}

function numstat(out) {
	const s = { files: 0, ins: 0, del: 0 };
	for (const line of out.split("\n")) {
		const f = line.split("\t");
		if (f.length < 3) continue;
		s.files++;
		// A binary file has "-" for both counts.
		s.ins += Number.parseInt(f[0], 10) || 0;
		s.del += Number.parseInt(f[1], 10) || 0;
	}
	return s;
}

// untrackedStat counts the untracked files that are not ignored, and
// their lines, as "git diff" would show them as new files.
async function untrackedStat(top) {
	const s = { files: 0, ins: 0, del: 0 };
	const out = await git(top, ["ls-files", "-z", "--others", "--exclude-standard"]);
	const paths = out.split("\0").filter(Boolean);
	s.files = paths.length;
	const buf = Buffer.alloc(MAX_UNTRACKED_BYTES);
	for (const p of paths.slice(0, MAX_UNTRACKED)) {
		let fh;
		try {
			fh = await open(join(top, p), "r");
			const { bytesRead } = await fh.read(buf, 0, buf.length, 0);
			const data = buf.subarray(0, bytesRead);
			if (data.subarray(0, 8000).includes(0)) continue; // binary
			let lines = 0;
			for (const b of data) if (b === 10) lines++;
			if (bytesRead > 0 && data[bytesRead - 1] !== 10) lines++;
			s.ins += lines;
		} catch {
			// The file can be gone, or be a directory (a nested repo).
		} finally {
			await fh?.close();
		}
	}
	return s;
}

// gitStats returns { branch, commits, ins, del, dirty } for the repo
// of cwd, or undefined if cwd is not in a repo with commits.
export async function gitStats(cwd) {
	let top;
	try {
		top = (await git(cwd, ["rev-parse", "--show-toplevel"])).trim();
		await git(top, ["rev-parse", "--verify", "-q", "HEAD"]);
	} catch {
		return undefined;
	}
	const [head, branch] = await Promise.all([
		git(top, ["rev-parse", "HEAD"]).then((s) => s.trim()),
		git(top, ["rev-parse", "--abbrev-ref", "HEAD"]).then((s) => s.trim()),
	]);
	let base = head;
	for (const ref of MAIN_REFS) {
		try {
			base = (await git(top, ["merge-base", "HEAD", ref])).trim();
			break;
		} catch {
			// Try the next ref.
		}
	}
	const flags = ["diff", "--numstat", "-M", "--no-ext-diff", "--no-textconv"];
	const [all, uncommitted, untracked, commits] = await Promise.all([
		git(top, [...flags, base, "--"]).then(numstat),
		git(top, [...flags, "HEAD", "--"]).then(numstat),
		untrackedStat(top),
		base === head
			? Promise.resolve(0)
			: git(top, ["rev-list", "--first-parent", "--count", `${base}..HEAD`]).then((s) => Number.parseInt(s, 10) || 0),
	]);
	return {
		branch: branch === "HEAD" ? head.slice(0, 7) : branch,
		commits,
		ins: all.ins + untracked.ins,
		del: all.del,
		dirty: uncommitted.files + untracked.files > 0,
	};
}

// shortModel returns the last "/" segment of a model ID, without the
// "claude-" prefix: "opus-5-5".
export function shortModel(id) {
	if (!id) return "no model";
	const name = id.split("/").pop() ?? id;
	return name.replace(/^claude-/i, "") || name;
}

const SHORT_LEVELS = {
	minimal: "min",
	low: "l",
	medium: "m",
	high: "h",
	xhigh: "xh",
};

function homePath(dir) {
	const home = process.env.HOME;
	if (!home) return dir;
	if (dir === home) return "~";
	if (dir.startsWith(home + "/")) return "~" + dir.slice(home.length);
	return dir;
}

function truncate(s, width, ellipsis) {
	if (s.length <= width) return s;
	if (width <= ellipsis.length) return ellipsis.slice(0, Math.max(0, width));
	return s.slice(0, width - ellipsis.length) + ellipsis;
}

// whereLine returns line 1: "~/dir (branch) • session name".
export function whereLine({ width, cwd, branch, name, fg }) {
	let s = homePath(cwd);
	if (branch) s += ` (${branch})`;
	if (name) s += ` • ${name}`;
	return fg("dim", truncate(s.replace(/[\r\n\t]/g, " "), width, "..."));
}

// statsLine returns line 2. git is the result of gitStats. percent is
// the context fullness, or null if it is not known. level is the
// thinking level, or undefined if the model does not think.
export function statsLine({ width, git, cost, percent, model, level, fg }) {
	const left = (commits) => {
		if (!git) return [];
		const lines = [];
		if (git.ins) lines.push(["success", `+${git.ins}`]);
		if (git.del) lines.push(["error", `-${git.del}`]);
		const parts = [];
		if (commits || lines.length === 0) {
			parts.push(["muted", `${git.commits} ${git.commits === 1 ? "commit" : "commits"}`]);
		}
		parts.push(...lines);
		if (git.dirty) parts.push(["warning", "●"]);
		return parts;
	};
	let pctColor = "dim";
	if (percent != null && percent > 90) pctColor = "error";
	else if (percent != null && percent > 70) pctColor = "warning";
	const right = (short) => {
		let m = shortModel(model);
		if (level) m += ` ${short ? (SHORT_LEVELS[level] ?? level) : level}`;
		return [
			["dim", `$${(cost ?? 0).toFixed(2)}`],
			[pctColor, percent == null ? "?%" : `${Math.round(percent)}%`],
			["dim", m],
		];
	};
	const w = (parts) => parts.reduce((n, [, t]) => n + t.length, 0) + Math.max(0, parts.length - 1);
	const fits = (l, r) => w(l) + 1 + w(r) <= width;

	let l = left(true);
	let r = right(false);
	if (!fits(l, r)) r = right(true);
	if (!fits(l, r)) l = left(false);
	if (!fits(l, r)) {
		// Truncate the left parts to the space that is left.
		let room = width - w(r) - 1;
		const kept = [];
		for (const [c, t] of l) {
			const need = (kept.length ? 1 : 0) + t.length;
			if (need <= room) {
				kept.push([c, t]);
				room -= need;
				continue;
			}
			const avail = room - (kept.length ? 1 : 0);
			if (avail >= 2) kept.push([c, truncate(t, avail, "…")]);
			break;
		}
		l = kept;
	}
	const join = (parts) => parts.map(([c, t]) => fg(c, t)).join(" ");
	const pad = Math.max(l.length ? 1 : 0, width - w(l) - w(r));
	const line = join(l) + " ".repeat(pad) + join(r);
	// If the right side alone is too wide, cut the line at the width.
	return w(l) + pad + w(r) <= width ? line : fg("dim", truncate(l.map(([, t]) => t).concat(r.map(([, t]) => t)).join(" "), width, "…"));
}
