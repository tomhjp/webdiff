-- wk: Rex actions and keys for the wk diff viewer (docs/wk/README.md
-- in the webdiff repo). Install:
--
--   wk rex-lua > ~/.config/rex/wk.lua
--   echo 'require("wk").setup{}' >> ~/.config/rex/init.lua
--   rex config reload
--
-- The wk binary must be on the PATH of the Rex server, or set
-- settings.bin.

local M = {}

local TERM = "com.superlogical.terminal"
local LABEL = "wk-diff"
local MODE = "wkdiff"

local function must(res, err)
  if err ~= nil then error(err, 0) end
  return res
end

-- run runs wk where this config is (the machine of the viewer) and
-- returns its stdout.
local function run(bin, argv)
  local cmd = { bin }
  for _, a in ipairs(argv) do table.insert(cmd, a) end
  local r, err = rex.exec(cmd, { timeout = 15 })
  if r == nil then error(err, 0) end
  if not r.ok then error((r.stderr:gsub("%s+$", "")), 0) end
  return r.stdout
end

local function index(bin, block, after)
  local out = run(bin, { "diff-index", "-after", tostring(after or 0), "-timeout", "8s", block })
  return rex.json.decode(out)
end

-- The block with a label in the session, if there is one.
local function find_block(label)
  for _, b in ipairs(must(rex.session.list_blocks{}).blocks or {}) do
    if b.label == label and b.creator_name == TERM then
      return b.block_id
    end
  end
  return nil
end

local function viewer_block() return find_block(LABEL) end

-- is_ios reports whether the app that ran the action is Rex for iOS.
local function is_ios(ctx)
  if not ctx.client_id then return false end
  local r = rex.call("client.inspect", { client_id = ctx.client_id })
  local c = r and (r.client or r) or {}
  return (c.info or {}).platform == "ios"
end

local function cwd_of(block)
  local p = must(rex.block.call(TERM, "process", { block_id = block }))
  local cwd = (p.foreground or {}).cwd or (p.child or {}).cwd
  if cwd then cwd = cwd:gsub("^file://", "") end
  return cwd
end

-- queue asks the app that ran the action to do one of its actions. With
-- no app (rex do from a script), it does nothing.
local function queue(action, args)
  pcall(rex.client.queue, action, args)
end

-- jump queues a scroll to a row from the top of the scrollback.
local function jump(row)
  queue("client.scroll.top")
  if row and row > 0 then
    queue("client.scroll.lines", { count = row })
  end
end

function M.setup(settings)
  settings = settings or {}
  local bin = settings.bin or "wk"
  local key = settings.key
  if key == nil then key = "alt+cmd+d" end

  rex.action{
    name = "wk_diff",
    title = "wk: Open Diff",
    description = "Show the diff of the checkout of this pane beside it",
    category = "wk",
    keywords = "diff review git changes",
    args = { placement = "string?", layout = "string?", mode = "string?" },
    run = function(ctx, args)
      -- mode "nav" is the navigator of the changes, which opens the diff
      -- of a file in the scrollback, so that the app scrolls it (iOS).
      -- "tui" is the full-screen view, which draws and scrolls the diff
      -- itself, and takes taps (the Mac). "scroll" is the whole diff in
      -- the scrollback.
      local ios = is_ios(ctx)
      local mode = args.mode or settings.mode or (ios and "nav" or "tui")
      local existing = viewer_block()
      if existing then
        must(rex.session.focus_block{ block_id = existing })
        if mode == "scroll" then queue("client.mode.enter", { name = MODE }) end
        return { block_id = existing }
      end
      local cwd = cwd_of(ctx.block_id)
      local placement = args.placement or settings.placement or "split"
      local cmd = { bin, "diff", "-agent", ctx.block_id }
      if mode == "nav" then cmd = { bin, "nav", "-agent", ctx.block_id } end
      if mode == "tui" then table.insert(cmd, "-tui") end
      if ctx.client_id then
        -- With Remote Control on in the app, wk shows the panes that
        -- it opens, and scrolls a new diff to the top.
        table.insert(cmd, "-client")
        table.insert(cmd, ctx.client_id)
      end
      if args.layout and mode ~= "nav" then
        table.insert(cmd, "-layout")
        table.insert(cmd, args.layout)
      end
      local node = rex.layout.block{
        flavor = TERM .. ".shell",
        label = LABEL,
        options = { command = cmd, cwd = cwd },
      }
      local id
      if placement == "tab" then
        local w = must(rex.session.new_window{ window_label = "diff", layout = node })
        id = (w.block_ids or {})[1]
      else
        local s = must(rex.session.new_split{
          anchor_id = ctx.block_id,
          direction = "horizontal",
          side = "after",
          ratio = settings.ratio or 0.5,
          focus = true,
          layout = node,
        })
        id = s.block_ids[1]
      end
      if id then rex.session.focus_block{ block_id = id } end
      if mode == "scroll" then
        -- Wait for the first render, then show the top.
        if id then pcall(index, bin, id, 0) end
        jump(0)
        queue("client.mode.enter", { name = MODE })
      end
      return { block_id = id }
    end,
  }

  -- wk_work is "wk <name>" from the command palette: it asks for the
  -- name, runs wk in the directory of the pane, and shows the new
  -- session. A person ran the action, so the app switches without
  -- Remote Control (rex.client.queue).
  rex.action{
    name = "wk_work",
    title = "wk: Start Work…",
    description = "Open a worktree and a session for a topic, a branch, an issue, or a pull request; or a session to ask questions in a repo",
    category = "wk",
    keywords = "worktree branch issue pull request pr new session start work",
    args = { name = "string?", agent = "string?" },
    run = function(ctx, args)
      local name = args.name
      if name == nil or name == "" then
        name = rex.ui.input{
          title = "Start work",
          placeholder = "topic, branch, issue or PR; empty, corp, oss, tb: ask only",
          confirm = "Start",
        }
      end
      -- Cancel stops. An empty name is a session to ask questions in the
      -- repo of the pane, with no worktree and no diff (as corp, oss,
      -- tailscale, and tb are, in their repos).
      if name == nil then return end
      name = name:gsub("^%s+", ""):gsub("%s+$", "")
      local cwd = os.getenv("HOME")
      if ctx.block_id then
        local ok, dir = pcall(cwd_of, ctx.block_id)
        if ok and dir then cwd = dir end
      end
      local cmd = { bin, "-json", "-switch=false" }
      local agent = args.agent or settings.agent
      if agent then
        table.insert(cmd, "-agent")
        table.insert(cmd, agent)
      end
      if ctx.client_id then
        -- For the panes that wk opens (see wk_diff).
        table.insert(cmd, "-client")
        table.insert(cmd, ctx.client_id)
      end
      table.insert(cmd, "--")
      table.insert(cmd, name)
      -- wk runs gh, git, and rex. The server's PATH is small, so give
      -- wk settings.path, or the directory of wk (go install puts gh
      -- there too) and the PATH of a login shell.
      local path = settings.path
      if path == nil then
        local ok, login = pcall(rex.exec.login_path)
        path = (bin:match("^(.*)/[^/]+$") or ".") .. ":" .. ((ok and login) or "/usr/local/bin:/usr/bin:/bin")
      end
      local env = { PATH = path }
      local r, err = rex.exec(cmd, { timeout = 120, cwd = cwd, env = env })
      if r == nil then error(err, 0) end
      if not r.ok then
        local msg = r.stderr:gsub("%s+$", "")
        error(msg:match("wk: (.*)$") or msg, 0)
      end
      local res = rex.json.decode(r.stdout)
      queue("session.select", { session_id = res.session_id })
      return res
    end,
  }

  -- wk_prompt_previous and wk_prompt_next scroll to the previous or the
  -- next prompt mark (OSC 133 A). pi marks each user and assistant
  -- message. In the scrollback (pi in its regular mode), the app does
  -- the jump, with no Remote Control because a person ran the action. A
  -- program on the alternate screen (pi in fullscreen mode) draws its
  -- own transcript, so the action sends it args.key instead: pi binds the
  -- same keys to its own jump (tui.altScreen.previousPrompt and
  -- nextPrompt in ~/.pi/agent/keybindings.json). In a wk diff pane, the
  -- keys go to the previous and the next file, so the action sends the
  -- key to wk diff in both modes.
  local function is_diff_pane(id)
    for _, b in ipairs(must(rex.session.list_blocks{}).blocks or {}) do
      if b.block_id == id then
        return b.creator_name == TERM and (b.label == LABEL or b.label == "wk-file")
      end
    end
    return false
  end
  local function prompt_action(name, title, client_action, key)
    rex.action{
      name = name,
      title = title,
      category = "wk",
      keywords = "prompt message jump scroll pi agent",
      args = { key = "string?" },
      run = function(ctx, args)
        if ctx.block_id then
          local m = rex.block.call(TERM, "modes", { block_id = ctx.block_id })
          if (m and m.screen == "alternate") or is_diff_pane(ctx.block_id) then
            must(rex.block.call(TERM, "input", {
              block_id = ctx.block_id,
              parts = { { key = args.key or key } },
            }))
            return
          end
        end
        queue(client_action)
      end,
    }
  end
  prompt_action("wk_prompt_previous", "wk: Previous Prompt", "client.prompt.previous", "ctrl+shift+up")
  prompt_action("wk_prompt_next", "wk: Next Prompt", "client.prompt.next", "ctrl+shift+down")

  rex.action{
    name = "wk_diff_files",
    title = "wk: Go to File in Diff",
    category = "wk",
    keywords = "diff file jump",
    run = function(ctx, args)
      local id = viewer_block()
      if not id then error("no wk-diff pane in this session", 0) end
      local idx = index(bin, id, 0)
      local items = {}
      for i, f in ipairs(idx.files or {}) do
        local detail = ""
        if f.added > 0 then detail = "+" .. f.added end
        if f.removed > 0 then detail = detail .. " −" .. f.removed end
        local dir, name = f.path:match("^(.*/)([^/]*)$")
        table.insert(items, {
          id = tostring(i),
          title = name or f.path,
          subtitle = dir,
          detail = f.status .. " " .. detail,
          icon = "document",
        })
      end
      local pick = rex.ui.pick{ title = "Go to file", placeholder = "Filter files", items = items }
      if pick == nil then return end
      local f = idx.files[tonumber(pick)]
      must(rex.session.focus_block{ block_id = id })
      jump(f.row)
    end,
  }

  rex.action{
    name = "wk_diff_refresh",
    title = "wk: Render Diff Again",
    category = "wk",
    run = function(ctx, args)
      local id = viewer_block()
      if not id then error("no wk-diff pane in this session", 0) end
      local before = index(bin, id, 0).generation
      must(rex.block.call(TERM, "write", { block_id = id, data = args.key or "r" }))
      pcall(index, bin, id, before)
      jump(0)
    end,
  }

  rex.action{
    name = "wk_diff_close",
    title = "wk: Close Diff",
    category = "wk",
    run = function(ctx, args)
      for _, label in ipairs({ "wk-file", LABEL }) do
        local id = find_block(label)
        if id then rex.call("block.close", { block_id = id }) end
      end
      queue("client.mode.exit")
    end,
  }

  -- The keys of the viewer. They are active only in the mode, which
  -- wk_diff enters. Escape leaves it. Keys that the mode does not bind
  -- go to wk diff (g, f, t: the fuzzy finders; T: the full-screen view;
  -- u/b/c scope; l layout).
  rex.mode(MODE, { exclusive = false })
  local function b(k, action, a) rex.bind(MODE .. "/" .. k, action, a) end
  b("j", "client.scroll.lines", { count = 1 })
  b("k", "client.scroll.lines", { count = -1 })
  b("down", "client.scroll.lines", { count = 1 })
  b("up", "client.scroll.lines", { count = -1 })
  b("shift+j", "client.scroll.lines", { count = 5 })
  b("shift+k", "client.scroll.lines", { count = -5 })
  b("ctrl+d", "client.scroll.pages", { count = 0.5 })
  b("ctrl+u", "client.scroll.pages", { count = -0.5 })
  b("space", "client.scroll.pages", { count = 1 })
  b("shift+space", "client.scroll.pages", { count = -1 })
  b("shift+g", "client.scroll.bottom")
  b("]", "client.prompt.next")
  b("[", "client.prompt.previous")
  b("n", "client.prompt.next")
  b("shift+n", "client.prompt.previous")
  b("r", "wk_diff_refresh")
  b("u", "wk_diff_refresh", { key = "u" })
  b("b", "wk_diff_refresh", { key = "b" })
  b("c", "wk_diff_refresh", { key = "c" })
  b("q", "wk_diff_close")

  if key then rex.bind(key, "wk_diff") end
  if settings.work_key then rex.bind(settings.work_key, "wk_work") end

  -- Keys for the previous and the next prompt, for the key bar of Rex
  -- for iOS (Settings › Keyboard › Shortcut Groups: function keys).
  -- prompt_keys = false turns them off.
  local pk = settings.prompt_keys
  if pk == nil then pk = { previous = "f1", next = "f2" } end
  if pk then
    if pk.previous then rex.bind(pk.previous, "wk_prompt_previous", { key = pk.previous }) end
    if pk.next then rex.bind(pk.next, "wk_prompt_next", { key = pk.next }) end
  end
end

return M
