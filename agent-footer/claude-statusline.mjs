#!/usr/bin/env node
// claude-statusline: the Claude Code status line. It shows the same two
// lines as the pi footer (see footer-core.mjs). Claude Code gives the
// session as JSON on stdin and the terminal width in COLUMNS.
//
// install.sh adds it as the "statusLine" of ~/.claude/settings.json.

import { gitStats, statsLine, whereLine } from "./footer-core.mjs";

// RESERVED is the number of columns that Claude Code keeps for its
// margins: 2 at the left and 2 at the right. It truncates a longer line.
const RESERVED = 4;

const COLORS = {
	dim: "\x1b[38;5;242m",
	muted: "\x1b[38;5;246m",
	success: "\x1b[32m",
	error: "\x1b[31m",
	warning: "\x1b[33m",
};

function fg(color, text) {
	return `${COLORS[color] ?? ""}${text}\x1b[0m`;
}

let input = "";
for await (const chunk of process.stdin) input += chunk;
const s = JSON.parse(input || "{}");

const cwd = s.workspace?.current_dir ?? s.cwd ?? process.cwd();
const width = Math.max(10, (Number.parseInt(process.env.COLUMNS ?? "", 10) || 80) - RESERVED);
const git = await gitStats(cwd).catch(() => undefined);

let level;
if (s.effort?.level) level = s.thinking?.enabled === false ? "off" : s.effort.level;

process.stdout.write(
	[
		whereLine({
			width,
			cwd,
			branch: git?.branch,
			name: s.session_name,
			fg,
		}),
		statsLine({
			width,
			git,
			cost: s.cost?.total_cost_usd ?? 0,
			percent: s.context_window?.used_percentage ?? (s.context_window?.current_usage ? null : 0),
			model: s.model?.id,
			level,
			fg,
		}),
	].join("\n") + "\n",
);
