/**
 * context: tells the agent which GitHub issue or pull request the branch
 * of the checkout is for, so that it refers to the issue in commit
 * messages.
 *
 * "wk <issue>" and "wk <pull request>" record the issue or the pull
 * request in the git config of the branch (not in a file of the checkout,
 * so git ignores it). Before each run of the agent, this extension runs
 * "wk context" in the working directory, and puts its text in the
 * <branch_context> section of the system prompt. Pi sends the section
 * again only when it changes (for example after a checkout of another
 * branch). If wk is not on the PATH, or the branch has no context, the
 * section is not there.
 *
 * install.sh adds this file to the "extensions" of the pi settings.
 */

import { execFile } from "node:child_process";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

const SECTION = "branch_context";
const TIMEOUT_MS = 3_000;

function wkContext(cwd: string): Promise<string> {
	const bin = process.env.WK_BIN || "wk";
	return new Promise((resolve) => {
		execFile(bin, ["context"], { cwd, timeout: TIMEOUT_MS }, (err, stdout) => {
			resolve(err ? "" : stdout.trim());
		});
	});
}

export default function (pi: ExtensionAPI) {
	pi.on("before_agent_start", async (event, ctx) => {
		const text = await wkContext(ctx.cwd);
		const sections = event.systemPromptOptions.sections;
		if (text) sections[SECTION] = text;
		else delete sections[SECTION];
	});
}
