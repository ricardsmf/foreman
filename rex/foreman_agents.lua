-- What the blocks written in Lua share (needs_you.lua, foreman_queue.lua): running foreman, reading
-- what an agent's pane asks, pressing a key there, showing its session and hearing Rex's events.

local M = {}

-- How many events of any session have come that may change what the agents show. A count, which each
-- block's timer compares with the last it saw: a plugin runs its rex.on handlers one at a time, so one
-- that ran foreman would hold up the rest.
local heard = 0
for _, name in ipairs{ "terminal.program_status_changed", "terminal.program_status_removed", "terminal.ports_changed",
  "terminal.child_exited", "block_created", "block_closed", "session_created", "session_destroyed" } do
  rex.on(name, function() heard = heard + 1 end)
end
function M.heard() return heard end

-- As in foreman.lua: through the login shell, with every value in the environment. What it printed,
-- else nil and why.
function M.run(command, env)
  local r, err = rex.exec({ os.getenv("SHELL") or "/bin/sh", "-lc", command }, { env = env, timeout = 15 })
  if not r then return nil, tostring(err) end
  if not r.ok then
    local why = r.stderr:gsub("%s+$", "")
    return nil, why ~= "" and why or "it failed: " .. command
  end
  return r.stdout
end

-- The command setting runs another foreman, for a test or another install.
function M.foreman(args, env)
  env = env or {}
  env.FOREMAN_BIN = rex.settings.command or "foreman"
  return M.run('"$FOREMAN_BIN" ' .. args, env)
end

function M.asks(it)
  if it.state == "error" then return "failed" end
  if it.waitsFor == "question" then return "asks a question" end
  if it.waitsFor == "auth" then return "needs a sign-in" end
  return "waits on a prompt"
end

-- Whether it waits on a prompt, where enter is yes and esc is no. A blocked agent that names nothing
-- does, as the queue takes it; a question or a sign-in takes typing.
function M.on_prompt(it)
  return it.state == "blocked" and it.waitsFor ~= "question" and it.waitsFor ~= "auth"
end

-- The line without its box drawing (U+2500 to U+257F), and whether that was all it held: a rule.
local function undrawn(line)
  local rest, n = line:gsub("\226[\148\149][\128-\191]", "")
  return rest, n >= 3 and not rest:match("%S")
end

-- A solid rule or a box's top (─━┌┐ and ═╭╮), which Claude Code starts a prompt with; dashed rules
-- split one.
local function top_rule(line)
  local rest, n = line:gsub("\226\148[\128\129\140\144]", "")
  local rest2, n2 = rest:gsub("\226\149[\144\173\174]", "")
  return n + n2 >= 3 and not rest2:match("%S")
end

-- What a pane's non-blank lines ask: from the last solid rule, else the last 12, which the seen
-- token covers. foreman wait has its own version, queue.PaneAsks.
local function asked(lines)
  local from = math.max(1, #lines - 11)
  for i = #lines, 1, -1 do
    if top_rule(lines[i]) then from = i break end
  end
  local out = {}
  for i = from, #lines do
    local text, rule = undrawn(lines[i])
    if not rule then out[#out + 1] = text end
  end
  return out
end

-- What foreman screen printed of the agent's pane: its non-blank lines, on a prompt what that asks
-- alone, and the seen token that stands for them.
function M.read_screen(it, out)
  local pane = { key = it.key, lines = {} }
  for line in (out .. "\n"):gmatch("(.-)\n") do
    local token = line:match("^seen (%S+): foreman reply")
    if token then pane.seen = token
    elseif line:match("%S") then pane.lines[#pane.lines + 1] = line end
  end
  if M.on_prompt(it) then pane.lines = asked(pane.lines) end
  return pane
end

M.SCREEN = 'screen --lines 60 "$KEY"'

function M.screen(it)
  local out, err = M.foreman(M.SCREEN, { KEY = it.key })
  if not out then return nil, err end
  return M.read_screen(it, out)
end

-- Presses key in the agent's pane, only while the pane, read again, still shows what pane does.
-- What to say of it.
function M.press(it, pane, key, did)
  local now, err = M.screen(it)
  if not now then return err end
  if now.seen ~= pane.seen then return it.key .. "'s pane changed, so nothing was pressed" end
  -- An agent host's session is HOST/session:…, and its pane is on that host's server.
  local host, session = (it.session or ""):match("^([^/]+)/(.+)$")
  local _, why = M.run('rex ' .. (host and '-S "$HOST_LABEL" ' or "") .. 'send-key -s "$SESSION" -b "$PANE" "$KEY"',
    { HOST_LABEL = host, SESSION = session or it.session, PANE = it.pane, KEY = key })
  return why or ("Pressed " .. did .. " in " .. it.key .. "'s pane")
end

-- The client that owns block, else nil and why. With no session named, Rex lists the blocks of the one
-- block is in.
local function owner(block)
  local listed, err = rex.session.list_blocks{}
  for _, b in ipairs(listed and listed.blocks or {}) do
    if b.block_id == block.id and b.owner and not b.owner:match("^client:[0-]+$") then return b.owner end
  end
  return nil, err and tostring(err)
end

-- Shows the session in the app block is in. Why it couldn't, else nil.
function M.show(block, session, key)
  if not (session or ""):match("^session:") then
    return key .. " runs on another host: open it from foreman's own queue"
  end
  -- A block's key handler has no client in scope for rex.client.queue, so ask the app that owns the
  -- block.
  local client, why = owner(block)
  if not client then return "no Rex app to show " .. key .. " in" .. (why and ": " .. why or "") end
  local _, err = rex.call("client.perform",
    { client_id = client, action = "session.select", args = { session_id = session }, origin = "key" })
  return err and tostring(err) or nil
end

return M
