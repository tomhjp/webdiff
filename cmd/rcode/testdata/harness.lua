-- Runs the action rcode_open of "rcode lua" as Rex for Mac would for a pane
-- of the Rex host SERVER, with -dry-run, on any machine:
--
--   mkdir -p /tmp/rcodetest/rcode && echo "sandbox $(hostname)" > /tmp/rcodetest/rcode/hosts
--   rcode lua > /tmp/rcodetest/rcode.lua
--   rex do cmd/rcode/testdata/harness.lua server=sandbox block=$REX_BLOCK \
--     session=$(rex whoami --json | jq -r .session_id) --json
--
-- Here the host of the pane and the "Mac" are the same machine.
-- Load the action without binding keys, then run it as Rex for Mac would
-- for a pane of the host "sandbox". Add -dry-run so nothing opens.
local actions = {}
local real_action, real_bind, real_exec = rex.action, rex.bind, rex.exec
rex.action = function(a) actions[a.name] = a end
rex.bind = function() end
local wrapped = {}
for k, v in pairs(real_exec) do wrapped[k] = v end
setmetatable(wrapped, { __call = function(_, argv)
  argv[#argv + 1] = "-dry-run"
  local r, err = real_exec(argv, { env = { XDG_CONFIG_HOME = "/tmp/rcodetest" } })
  if not r then error("rex.exec: " .. tostring(err)) end
  return r
end })
rex.exec = wrapped
dofile("/tmp/rcodetest/rcode.lua")
return actions.rcode_open.run({ server = rex.args.server, block_id = rex.args.block, session_id = rex.args.session })
