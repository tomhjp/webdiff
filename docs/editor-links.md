# Opening a checkout in Zed, VS Code, or a shell

Every repo and worktree — on the home page rows and in the diff page toolbar —
has three buttons, with the Zed, VS Code, and Ghostty icons. Each one copies a
[aix](aix.md) command:

```
aix open zed /home/ubuntu/ai/wt/corp/fix
aix open code /home/ubuntu/ai/wt/corp/fix
aix ssh /home/ubuntu/ai/wt/corp/fix
```

Paste the command in a terminal on the laptop. `aix open` opens the checkout in
the editor with its SSH remote link. `aix ssh` opens a shell in the checkout,
in the terminal where you run it. The ssh host comes from the config of `aix`
on the laptop, not from the page.

On the diff page, the heading of each changed file also has Zed and VS Code
buttons. Their commands open that file at its first change, for example
`aix open code /home/ubuntu/ai/wt/corp/fix/main.go:12`. If a window for the
checkout is already open, the file opens in that window. If not, the editor
opens the file by itself.

A path with characters other than letters, digits, and `._/@+-` gets no
buttons, because `aix` does not accept it. All the buttons are hidden below
900px, because a phone has no terminal.

The page has no `zed://`, `vscode://`, or `webdiff://` links. The sandbox is
not trusted (see [security.md](security.md)), and a page from the sandbox can
open such a link with no click. Because webdiff never uses these links, a
prompt from the browser to open Zed or VS Code from a sandbox page is a sign of
a problem: do not allow it.

The three marks are traced from the apps' own icons into `cmd/webdiff/assets/icons.svg` as a
`<symbol>` sprite, inlined once per page and referenced with `<use>`. They're a
few KB of path data each, which is too much to repeat on every home page row.
