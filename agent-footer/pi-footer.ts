/**
 * footer: replaces the built-in footer with a smaller one.
 *
 *   ~/ai/webdiff (main)
 *   3 commits +120 -4 ●                         $1.23 42% opus-5-5 high
 *
 * The git stats and the layout are in footer-core.mjs, which the Claude
 * Code status line also uses. Read that file for what the parts mean.
 * install.sh adds this file to the "extensions" of the pi settings.
 *
 * Pi refreshes the git stats after each tool call, when the agent
 * settles, when the branch changes, and on a timer (for changes from
 * other processes).
 */

import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { truncateToWidth } from "@earendil-works/pi-tui";
// @ts-ignore: a plain JS module without types.
import { gitStats, statsLine, whereLine } from "./footer-core.mjs";

const POLL_MS = 15_000;
const DEBOUNCE_MS = 400;

// sessionCost adds the cost of all the entries of the session, as the
// built-in footer does.
function sessionCost(ctx: ExtensionContext): number {
	let cost = 0;
	for (const e of ctx.sessionManager.getEntries() as any[]) {
		let usage;
		if (e.type === "usage") usage = e.usage;
		else if (e.type === "message" && (e.message.role === "assistant" || e.message.role === "toolResult")) usage = e.message.usage;
		else if (e.type === "branch_summary" || e.type === "compaction") usage = e.usage;
		cost += usage?.cost?.total ?? 0;
	}
	return cost;
}

function sanitize(text: string): string {
	return text.replace(/[\r\n\t]/g, " ").replace(/ +/g, " ").trim();
}

export default function (pi: ExtensionAPI) {
	let timer: ReturnType<typeof setInterval> | undefined;
	let debounce: ReturnType<typeof setTimeout> | undefined;
	let running = false;
	let again = false;
	let git: unknown;
	let gitKey = "";
	let current: ExtensionContext | undefined;
	let requestRender: (() => void) | undefined;

	async function refresh() {
		const ctx = current;
		if (!ctx?.hasUI) return;
		if (running) {
			again = true;
			return;
		}
		running = true;
		try {
			const g = await gitStats(ctx.cwd);
			const key = JSON.stringify(g ?? null);
			if (key !== gitKey) {
				gitKey = key;
				git = g;
				requestRender?.();
			}
		} catch {
			// Keep the last stats if git fails for a moment.
		} finally {
			running = false;
			if (again) {
				again = false;
				void refresh();
			}
		}
	}

	function schedule() {
		clearTimeout(debounce);
		debounce = setTimeout(() => void refresh(), DEBOUNCE_MS);
	}

	function installFooter(ctx: ExtensionContext) {
		if (ctx.mode !== "tui") return;
		ctx.ui.setFooter((tui, theme, footerData) => {
			requestRender = () => tui.requestRender();
			const unsub = footerData.onBranchChange(() => {
				tui.requestRender();
				schedule();
			});
			const fg = (color: string, text: string) => theme.fg(color as any, text);
			return {
				dispose() {
					unsub();
					requestRender = undefined;
				},
				invalidate() {},
				render(width: number): string[] {
					const lines = [
						whereLine({
							width,
							cwd: ctx.sessionManager.getCwd(),
							branch: footerData.getGitBranch(),
							name: ctx.sessionManager.getSessionName(),
							fg,
						}),
						statsLine({
							width,
							git,
							cost: sessionCost(ctx),
							percent: ctx.getContextUsage()?.percent ?? null,
							model: ctx.model?.id,
							level: ctx.model?.reasoning ? (ctx.thinkingLevel ?? "off") : undefined,
							fg,
						}),
					];

					// Line 3: the statuses of other extensions, if any.
					const statuses = [...footerData.getExtensionStatuses().entries()]
						.sort(([a], [b]) => a.localeCompare(b))
						.map(([, text]) => sanitize(text));
					if (statuses.length > 0) {
						lines.push(truncateToWidth(statuses.join(" "), width, theme.fg("dim", "...")));
					}
					return lines;
				},
			};
		});
	}

	pi.on("session_start", async (_event, ctx) => {
		current = ctx;
		git = undefined;
		gitKey = "";
		installFooter(ctx);
		void refresh();
		clearInterval(timer);
		timer = setInterval(() => void refresh(), POLL_MS);
	});

	pi.on("tool_execution_end", async (_event, ctx) => {
		current = ctx;
		schedule();
	});

	pi.on("agent_settled", async (_event, ctx) => {
		current = ctx;
		schedule();
	});

	pi.on("session_shutdown", async () => {
		clearInterval(timer);
		clearTimeout(debounce);
		timer = undefined;
		current = undefined;
	});

	pi.registerCommand("diffstat", {
		description: "Refresh the git diff stats in the footer",
		handler: async (_args, ctx) => {
			current = ctx;
			await refresh();
		},
	});
}
