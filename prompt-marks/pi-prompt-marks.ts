/**
 * prompt-marks: jump between your prompts in pi with F1 and F2, also in
 * pi's regular mode, so that Rex for iOS keeps its smooth scrolling.
 *
 * pi marks each message with OSC 133 A (a prompt mark). In fullscreen
 * mode pi draws its own transcript and jumps between the marks itself
 * (TuiAltScreen.scrollToPrompt). In regular mode the transcript is in the
 * terminal's scrollback, so the terminal app must do the jump, and pi
 * takes the marks out: a terminal reads 133;A as a new shell prompt, and
 * Rex then drops the "working" status of the program (OSC 7501).
 *
 * In regular mode this extension:
 *
 *   - puts the marks on your messages and on the final answer of each
 *     turn again, as "133;A;aid=pi". pi takes out only the bare marks,
 *     so these get to the terminal. pi marks an assistant message only
 *     while it has no tool calls: a message with tool calls is a step,
 *     not the answer. So the jumps go prompt, answer, prompt, answer.
 *   - sends pi's last "working" or "blocked" status again right after a
 *     write with a mark, so that the status stays. (webdiff ignores the
 *     short removal: its reason is "prompt".)
 *
 * F1 and F2 go to the previous and the next mark. In fullscreen mode
 * they call pi's own jump. In regular mode the Rex app that owns the pane
 * (the app that you typed from) must scroll, with client.perform, which
 * needs Remote Control in the app. The function keys of the iOS key bar
 * (Settings › Keyboard › Shortcut Groups) send F1 and F2 to pi, not to the
 * Rex keymap, so this works from the key bar.
 *
 * A key press scrolls the app to the bottom, so the app's own jump
 * (client.prompt.previous) would always find the same mark. So the
 * extension does the jump: pi's regular mode writes its rendered lines to
 * the terminal as they are, so it knows the row of each mark from the
 * bottom. It keeps the mark of the last jump, and the next F1 goes to the
 * mark before it. The key press puts the app at the bottom, so the app
 * gets one client.scroll.lines up to the mark, which puts the mark at the
 * top of the view. One round trip to the app, so that the view is at the
 * bottom for as short a time as possible. A jump starts again from the bottom when the marks change (a
 * new message), or after a minute.
 *
 * install.sh adds this file to the "extensions" of the pi settings.
 */

import { execFile } from "node:child_process";
import { appendFileSync } from "node:fs";
import { AssistantMessageComponent, type ExtensionAPI, UserMessageComponent } from "@earendil-works/pi-coding-agent";

const BARE_MARK = "\x1b]133;A\x07";
const KEPT_MARK = "\x1b]133;A;aid=pi\x07";
const STATUS_RE = /\x1b\]7501;state=[^\x07\x1b]*(?:\x07|\x1b\\)/g;
const RESEND_RE = /state=(?:working|blocked)/;

// The state is global, so that /reload does not patch twice.
type State = {
	regular: boolean;
	lastStatus?: string;
	tui?: { scrollToPrompt?: (direction: number) => void; requestRender?: (force?: boolean) => void };
	stdoutWrapped?: boolean;
	originalRenders: Map<object, (width: number) => string[]>;
	/** The lines of the last frame of the TUI, with the marks. */
	lastLines?: string[];
	/** The app that owns the pane, and its session, and when it was read. */
	owner?: { client: string; session: string; at: number };
	/** The last jump: the line of its mark, the lines of all marks then, and when. */
	jump?: { line: number; marks: string; at: number };
	/** From the first version, which patched only the user messages. */
	originalRender?: (width: number) => string[];
};
const KEY = Symbol.for("webdiff.prompt-marks");
const g = globalThis as unknown as Record<symbol, State>;
const state: State = (g[KEY] ??= {
	regular: false,
	originalRenders: new Map(),
});
state.originalRenders ??= new Map();
if (state.originalRender && !state.originalRenders.has(UserMessageComponent.prototype)) {
	state.originalRenders.set(UserMessageComponent.prototype, state.originalRender);
}

// ZONE_PREFIX is the OSC 133 A, B, and C marks at the start of a line,
// as pi writes them. pi takes them out before it writes the line.
const ZONE_PREFIX = /^(?:\x1b\](?:133;[ABC])(?:\x07|\x1b\\))+/;

// answerTextRow returns the row of an assistant message (an
// AssistantMessageComponent) to mark: the blank row before its first text
// block, so that a jump shows the answer and not the thinking (in
// italics) before it. It returns -1 while the message has no text yet: a
// mark that moved later from the first row to the text could be on a row
// above the screen, and pi then draws the whole transcript again.
function answerTextRow(message: any, width: number): number {
	const children: Array<{ render(width: number): string[] }> | undefined = message?.contentContainer?.children;
	const slots: Array<{ kind: string; markdown: unknown }> | undefined = message?.markdownSlots;
	if (!Array.isArray(children) || !Array.isArray(slots)) return 0;
	const texts = new Set(slots.filter((slot) => slot.kind === "text").map((slot) => slot.markdown));
	let row = 0;
	for (const child of children) {
		if (texts.has(child)) return Math.max(0, row - 1);
		row += child.render(width).length;
	}
	return -1;
}

// keepMarks moves the bare mark on the first line of a component of cls
// to the row that markRow gives (or takes it out for -1), and in regular
// mode makes it one that pi keeps. Fullscreen mode finds the bare marks
// itself.
function keepMarks(cls: { prototype: unknown }, markRow?: (component: unknown, width: number) => number) {
	const proto = cls.prototype as { render(width: number): string[] };
	if (!state.originalRenders.has(proto)) state.originalRenders.set(proto, proto.render);
	const originalRender = state.originalRenders.get(proto)!;
	proto.render = function (this: unknown, width: number): string[] {
		const lines = originalRender.call(this, width);
		const prefix = lines.length ? ZONE_PREFIX.exec(lines[0])?.[0] : undefined;
		if (!prefix?.includes(BARE_MARK)) return lines;
		const row = markRow ? Math.min(markRow(this, width), lines.length - 1) : 0;
		if (row === 0 && !state.regular) return lines;
		const out = lines.slice();
		out[0] = prefix.replace(BARE_MARK, "") + lines[0].slice(prefix.length);
		if (row < 0) return out;
		out[row] = state.regular ? KEPT_MARK + out[row].replace(ZONE_PREFIX, "") : BARE_MARK + out[row];
		return out;
	};
}
keepMarks(UserMessageComponent);
keepMarks(AssistantMessageComponent, answerTextRow);

// wrapStdout sends the last working or blocked status again after each
// write that has a mark.
function wrapStdout() {
	if (state.stdoutWrapped) return;
	state.stdoutWrapped = true;
	const write = process.stdout.write.bind(process.stdout) as (chunk: unknown, ...rest: unknown[]) => boolean;
	process.stdout.write = function (chunk: unknown, ...rest: unknown[]): boolean {
		const text = typeof chunk === "string" ? chunk : Buffer.isBuffer(chunk) ? chunk.toString("utf8") : undefined;
		if (text) {
			const reports = text.match(STATUS_RE);
			if (reports) state.lastStatus = reports[reports.length - 1];
		}
		const ok = write(chunk, ...rest);
		if (text?.includes(KEPT_MARK) && state.lastStatus && RESEND_RE.test(state.lastStatus)) {
			write(state.lastStatus);
		}
		return ok;
	} as typeof process.stdout.write;
}

function rex(args: string[]): Promise<string> {
	const bin = process.env.REX_BIN_DIR ? `${process.env.REX_BIN_DIR}/rex` : "rex";
	return new Promise((resolve, reject) => {
		execFile(bin, args, { timeout: 5_000 }, (err, stdout, stderr) => {
			if (err) reject(new Error((stderr || err.message).trim()));
			else resolve(stdout);
		});
	});
}

// debug appends a line to $PI_PROMPT_MARKS_LOG, if it is set.
function debug(entry: Record<string, unknown>) {
	const file = process.env.PI_PROMPT_MARKS_LOG;
	if (file) appendFileSync(file, JSON.stringify(entry) + "\n");
}

// plain returns line without escape sequences.
function plain(line: string): string {
	return line.replace(/\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, "").trim();
}

// JUMP_RESET_MS is how long a jump position is kept.
const JUMP_RESET_MS = 60_000;

// jumpTarget returns the line to put at the top of the view, or -1 for
// the bottom. lines are the rendered lines, bottomTop the line at the top
// of the terminal's screen (the view at the bottom), and from the line of
// the last jump (or -1 to start at the view at the bottom).
// markLines returns the lines that have a mark.
function markLines(lines: string[]): number[] {
	const marks: number[] = [];
	lines.forEach((line, i) => {
		if (line.includes(KEPT_MARK)) marks.push(i);
	});
	return marks;
}

export function jumpTarget(lines: string[], bottomTop: number, from: number, direction: number): number {
	const marks = markLines(lines);
	const pos = from >= 0 ? from : bottomTop;
	if (direction < 0) {
		const before = marks.filter((m) => m < pos);
		return before.length ? before[before.length - 1] : (marks[0] ?? -1);
	}
	const after = marks.find((m) => m > pos);
	return after === undefined || after >= bottomTop ? -1 : after;
}

// appJump moves the view of the Rex app that owns this pane to the
// previous (direction < 0) or the next mark.
async function appJump(direction: number): Promise<void> {
	const block = process.env.REX_BLOCK;
	if (!block) throw new Error("not in a Rex pane");
	const lines = state.lastLines;
	if (!lines) throw new Error("no frame yet");
	// The line at the top of the terminal's screen. It is not always
	// lines.length - rows: blank rows stay at the bottom when pi's output
	// gets shorter.
	const viewportTop = (state.tui as { previousViewportTop?: unknown } | undefined)?.previousViewportTop;
	const bottomTop =
		typeof viewportTop === "number" ? viewportTop : Math.max(0, lines.length - (process.stdout.rows || 24));
	const now = Date.now();
	const last = state.jump;
	// Go on from the last jump, unless the marks changed (a new
	// message, or pi drew again) or it was long ago.
	const marks = markLines(lines).join(",");
	const from = last && last.marks === marks && now - last.at < JUMP_RESET_MS ? last.line : -1;
	const target = jumpTarget(lines, bottomTop, from, direction);
	state.jump = target < 0 ? undefined : { line: target, marks, at: now };
	debug({
		direction,
		from,
		target,
		bottomTop,
		lines: lines.length,
		text: target >= 0 ? plain(lines[target + 1] ?? "").slice(0, 60) : "(bottom)",
	});

	// The key press already put the app at the bottom.
	if (target < 0 || target >= bottomTop) return;
	const perform = (owner: { client: string; session: string }) =>
		rex([
			"api",
			"call",
			"client.perform",
			JSON.stringify({
				client_id: owner.client,
				action: "client.scroll.lines",
				session_id: owner.session,
				block_id: block,
				args: { count: target - bottomTop },
			}),
		]);
	const cached = state.owner && now - state.owner.at < OWNER_CACHE_MS ? state.owner : undefined;
	if (cached) {
		try {
			await perform(cached);
			return;
		} catch {
			// The app connected again, or another app owns the pane now.
		}
	}
	await perform(await readOwner(block));
}

// OWNER_CACHE_MS is how long the owner of the pane is kept.
const OWNER_CACHE_MS = 60_000;

// readOwner reads the app that owns the pane (the app that you typed
// from), and keeps it.
async function readOwner(block: string): Promise<{ client: string; session: string }> {
	const info = JSON.parse(await rex(["block", "inspect", block, "--json"]));
	const client = info?.block?.owner;
	if (!client) throw new Error("no Rex app owns this pane");
	state.owner = { client, session: info.session_id, at: Date.now() };
	return state.owner;
}

export default function (pi: ExtensionAPI) {
	pi.on("session_start", async (_event, ctx) => {
		if (!ctx.hasUI) return;
		// A widget with no lines, for the TUI object: it tells the mode,
		// and does the jump in fullscreen mode.
		ctx.ui.setWidget("prompt-marks", (tui: any) => {
			state.tui = tui;
			state.regular = typeof tui.scrollToPrompt !== "function";
			if (state.regular) {
				wrapStdout();
				// Keep the lines of each frame, for the jump.
				if (!tui[KEY]) {
					tui[KEY] = true;
					const render = tui.render.bind(tui);
					tui.render = (width: number) => {
						const lines = render(width);
						state.lastLines = lines;
						return lines;
					};
				}
				// Messages that pi drew before (a resumed session, or
				// before /reload) have no marks yet: draw them again.
				tui.requestRender?.(true);
				// Read the owner now, so that the first jump is fast.
				if (process.env.REX_BLOCK) readOwner(process.env.REX_BLOCK).catch(() => {});
			}
			return {
				render: () => [],
				invalidate() {},
			};
		});
	});

	const keys: Array<[string, number]> = [
		["f1", -1],
		["f2", 1],
	];
	for (const [key, direction] of keys) {
		pi.registerShortcut(key, {
			description: direction < 0 ? "Jump to the previous prompt" : "Jump to the next prompt",
			handler: async (ctx) => {
				if (state.tui?.scrollToPrompt) {
					state.tui.scrollToPrompt(direction);
					return;
				}
				try {
					await appJump(direction);
				} catch (err) {
					ctx.ui.notify(`prompt jump: ${(err as Error).message}`, "warning");
				}
			},
		});
	}
}
