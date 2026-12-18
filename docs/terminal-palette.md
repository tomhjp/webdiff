# Terminal colour palette

By default the web UI uses a built-in colour scheme. To match your terminal's actual palette, make the palette file that `wdd` reads (its `-palette` flag), then restart `wdd`:

```
webdiff palette > ~/.config/webdiff/palette.css
```

Run this outside tmux/screen — multiplexers strip the OSC escape sequences the command uses to query colour values from the terminal.
