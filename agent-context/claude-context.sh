#!/bin/sh
# claude-context.sh: the SessionStart hook of Claude Code. It prints the
# context of the branch of the checkout ("wk context"), which Claude Code
# adds to the context of the session. It prints nothing if wk is missing
# or the branch has no context. See pi-context.ts.
"${WK_BIN:-wk}" context 2>/dev/null || true
