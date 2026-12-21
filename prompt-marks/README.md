# prompt-marks

A pi extension: F1 and F2 jump to the previous and next prompt or
answer (your messages, and the final answer of each turn), in both of
pi's modes, also from the key bar of Rex for iOS. In pi's regular mode
the transcript stays in the terminal's scrollback, so Rex for iOS keeps
its smooth scrolling.

| Mode | How it jumps |
|---|---|
| fullscreen | pi's own jump (`scrollToPrompt`), to each marked message |
| regular | The extension knows the row of each mark, and scrolls the Rex app that owns the pane to it (`client.perform` of `client.scroll.lines`). Needs Remote Control in the app. |

## Why an extension

pi marks each message with OSC 133 `A`. In regular mode pi takes the marks
out, because a terminal reads `133;A` as a new shell prompt, and Rex then
drops the "working" status of the program (OSC 7501). Without marks, Rex
has nothing to jump to. Tested in Rex (2026-12-20):

| Mark | Rex drops "working" | Rex for iOS jumps to it |
|---|---|---|
| `133;A` | yes | yes |
| `133;P` | yes | yes |
| `133;A;k=s`, `133;P;k=s` (secondary) | no | no |

So the extension:

- puts `133;A;aid=pi` on the first line of each user message and of each
  final answer (pi takes out only bare marks). pi marks an assistant
  message only while it has no tool calls, so the steps of a turn (with
  tool calls) have no marks, and a jump goes prompt, answer, prompt,
  answer;
- in an answer, moves the mark from the first line (the thinking, in
  italics) to the blank line before the first text block, in both modes,
  so that a jump shows the answer. An answer gets its mark when its text
  starts: a mark that moved later from a line above the screen would make
  pi draw the whole transcript again;
- sends pi's last "working" or "blocked" report again right after each
  write with a mark, in the same moment. Rex reports a removal with the
  reason "prompt" and then the status again; webdiff ignores such a
  removal.

The key bar of Rex for iOS sends its keys to the program, not to the Rex
keymap. So F1 and F2 go to pi, and the extension asks the app to scroll.

A key press also scrolls the app to the bottom. So the app's own jump
(`client.prompt.previous`) always found the same mark, the last one above
the bottom screen (tested 2026-12-20). The extension does the jump
itself: pi's regular mode writes its rendered lines to the terminal as
they are, and `previousViewportTop` of pi's TUI is the line at the top of
the screen, so the extension knows how many rows each mark is above it.
It keeps the mark of the last jump, and the next F1 goes to the mark
before it (F2: after it; past the last one, to the bottom).

The app shows the bottom between the key press and the scroll, and Rex
has no setting to stop that, nor a button that runs an action without a
key. So the extension makes that time short: one `client.scroll.lines`
from the bottom (the key press put the app there), and the owner of the
pane is read when the session starts and kept for a minute, so a jump is
one call and one round trip to the app. It starts
again from the bottom when the marks change (a new message), or after a
minute. The command palette's **Jump to Previous Prompt** (and **wk:
Previous Prompt**) does not type a key, so the app's own jump works
there.

`PI_PROMPT_MARKS_LOG=<file>` logs each jump: the line it came from, the
target line, and the text after the mark.

## Install

```
prompt-marks/install.sh
```

It adds `pi-prompt-marks.ts` to `extensions` in
`~/.pi/agent/settings.json`. Start pi again (or `/reload`). On iOS, add
the function keys to the key bar: Settings › Keyboard › Shortcut Groups.

Limits:

- The jump needs Remote Control in the app (the app refuses otherwise,
  and pi shows a warning).
- When a session starts or reloads in regular mode, pi draws the
  transcript again once, so that the old messages get their marks.
- While an assistant message streams, it has a mark until a tool call
  shows. pi then draws the line again without it. Not seen in tests (the
  mark of a step did not get to the terminal), but if a step leaves a
  mark behind, a jump also stops there.
- Rex has no API to read the marks, so the tests read pi's output
  (`script`): one mark for each prompt and each final answer, and no
  full redraw other than the one at the start. With the log, 9 F1 and 3
  F2 in a pi with 4 turns went answer, prompt, answer, prompt to the
  first prompt and stayed there, then forward again.
