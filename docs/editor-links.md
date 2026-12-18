# Opening a checkout in Zed, VS Code, or a shell

The web UI of `wdd` has no editor buttons (D26 of
[split/README.md](split/README.md)): `aix` is a part of the native clients,
which come later. Each repo and worktree still has a button that copies its
path. Type an [aix](aix.md) command with the path in a terminal on the laptop:

```
aix open zed /home/ubuntu/ai/wt/corp/fix
aix open code /home/ubuntu/ai/wt/corp/fix/main.go:12
aix ssh /home/ubuntu/ai/wt/corp/fix
```

`aix open` opens the checkout, or a file at a line, in the editor with its SSH
remote link. If a window for the checkout is already open, the file opens in
that window. `aix ssh` opens a shell in the checkout, in the terminal where you
run it. The ssh host comes from the config of `aix` on the laptop, not from the
page. `aix` accepts only a path with letters, digits, and `._/@+-`.

The pages have no `zed://`, `vscode://`, or `webdiff://` links (see
[security.md](security.md)). A prompt from the browser to open Zed or VS Code
from a page of webdiff is a sign of a problem: do not allow it.
