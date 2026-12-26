-- rcode: "Open in VS Code" for the pane with focus, in Rex for Mac.
-- Printed by "rcode lua". Save it as ~/.config/rex/rcode.lua on the Mac
-- and add require("rcode") to ~/.config/rex/init.lua on the Mac.
--
-- Rex for Mac runs the actions of its own config (its home server), also
-- for a pane of a remote host. Then ctx.server is the label of that host,
-- rex.block.call and rex.exec.session go to that host, and rex.exec runs
-- here, on the Mac.
--
-- The remote host is not trusted. It gives only paths, and rcode checks
-- them. The ssh host for VS Code comes from this Mac (rcode open
-- -server). The action runs only when you press its key or choose it in
-- the palette.

local RCODE = "@RCODE@"
local TERMINAL = "com.superlogical.terminal"

-- The working directory of a terminal: what the shell reported (pwd), or
-- else the directory of its foreground program.
local function pane_dir(block_id)
  local p = rex.block.call(TERMINAL, "pwd", { block_id = block_id })
  if p and type(p.pwd) == "string" and p.pwd ~= "" then return p.pwd end
  local proc = rex.block.call(TERMINAL, "process", { block_id = block_id })
  local fg = proc and (proc.foreground or proc.child)
  return fg and fg.cwd
end

rex.action{
  name = "rcode_open",
  title = "Open in VS Code",
  description = "Open what \"code\" asked for in this pane, or else the pane's directory, in VS Code on this Mac (Remote-SSH for a remote host).",
  category = "Editor",
  keywords = "vscode code editor remote ssh rcode",
  run = function(ctx)
    if not ctx.block_id then error("no pane has focus") end
    local argv = { RCODE, "open" }
    if ctx.server then
      argv[#argv + 1] = "-server"
      argv[#argv + 1] = ctx.server
      -- The request that "code" made in this pane, if any. rcode must be
      -- on the remote host's PATH.
      local r = rex.exec.session({ "rcode", "pending", "-block", ctx.block_id },
        { block = ctx.block_id, timeout = 5 })
      if r and r.ok and r.output then
        local line = r.output:match("{.*}")
        if line then
          argv[#argv + 1] = "-request"
          argv[#argv + 1] = line
        end
      end
    end
    local dir = pane_dir(ctx.block_id)
    if dir then
      argv[#argv + 1] = "-cwd"
      argv[#argv + 1] = dir
    end
    local res = rex.exec(argv)
    if not res.ok then
      error((res.stderr ~= "" and res.stderr or res.stdout):gsub("%s+$", ""))
    end
    return (res.stdout:gsub("%s+$", ""))
  end,
}

rex.bind("cmd+shift+o", "rcode_open")
