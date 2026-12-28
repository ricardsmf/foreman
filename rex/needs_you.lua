-- The agents that need me, in a narrow strip beside whatever I am working on: a Rex block type in
-- Lua, which rex/foreman.lua declares where the server has them. Each row is an agent of foreman
-- agents --json's "needs you" group, and under the rows is what the selected one's pane asks.
--
-- Rex runs this file in a process of its own, away from init.lua. It documents none of this API
-- yet; this is what 1.1.0-preview.4 does. README's "The needs you strip" says what the keys do.

-- Seconds: how often it looks at whether Rex's events ask for a read, the least between two such reads,
-- and between two that nothing asked for.
local TICK, SOON, POLL = 0.25, 1, 5

local agents = require("foreman_agents")
local foreman, asks, on_prompt = agents.foreman, agents.asks, agents.on_prompt

local style = rex.tui.style
local bold, dim = style{ bold = true }, style{ fg = "bright_black" }
local red, yellow, green = style{ fg = "red", bold = true }, style{ fg = "yellow", bold = true }, style{ fg = "green" }
local selected = style{ reverse = true }

local Strip = rex.block_type{ name = "com.ricardsmf.needsyou.strip", title = "Foreman: Needs You" }

local function current(self)
  local items = self.cache.items or {}
  for i, it in ipairs(items) do
    if it.key == self.state.key then return it, i end
  end
  return items[1], 1
end

local function read_pane(self)
  local it = current(self)
  if not it then self.cache.pane = nil return end
  local pane, err = agents.screen(it)
  -- The selection may have moved while foreman ran.
  local now = current(self)
  if now and now.key == it.key then self.cache.pane = pane or { key = it.key, lines = { err } } end
end

local function refresh(self)
  if self.cache.loading then self.cache.again = true return end
  self.cache.loading = true
  repeat
    self.cache.again, self.cache.heard = false, agents.heard()
    local out, err = foreman("agents --json")
    local ok, list = pcall(rex.json.decode, out or "[]")
    if not ok then err = "foreman agents --json: " .. tostring(list) end
    if err then
      self.cache.err = err
    else
      local items = {}
      for _, a in ipairs(list or {}) do
        if a.group == "needs you" then items[#items + 1] = a end
      end
      self.cache.items, self.cache.err = items, nil
      read_pane(self)
    end
    self:redraw()
  until not self.cache.again
  self.cache.loading, self.cache.listed = false, rex.time.monotonic()
end

-- What the last key did, for the bottom line, until SAID seconds have passed.
local SAID = 10
local function say(self, text)
  self.cache.said, self.cache.said_at = text, rex.time.monotonic()
end

local function start(self)
  self:every(TICK, function()
    local since = rex.time.monotonic() - (self.cache.listed or -POLL)
    if since >= POLL or since >= SOON and agents.heard() ~= self.cache.heard then refresh(self) end
  end)
  self:after(0, function() refresh(self) end)
end
Strip.create = start
Strip.restore = start

local function move(self, by)
  local items = self.cache.items or {}
  if #items == 0 then return end
  local _, i = current(self)
  self.state.key = items[math.max(1, math.min(#items, i + by))].key
  self.cache.pane, self.cache.said = nil, nil
  self:redraw()
  read_pane(self)
  self:redraw()
end

local keys = Strip.keys
keys["down"] = function(self) move(self, 1) end
keys["up"] = function(self) move(self, -1) end
keys["j"], keys["k"] = keys["down"], keys["up"]
keys["ctrl+r"] = function(self) refresh(self) end

keys["enter"] = function(self)
  local it = current(self)
  if not it then return end
  local err = agents.show(self, it.session, it.key)
  if err then say(self, err) end
end

keys["r"] = function(self)
  local it, pane = current(self), self.cache.pane
  if not it then return end
  -- Pasted text would land in the prompt's menu.
  if on_prompt(it) then
    say(self, it.key .. " waits on a prompt: y or n answers it, enter goes there")
    return
  end
  if not pane or pane.key ~= it.key or not pane.seen then
    say(self, it.key .. "'s pane isn't read yet")
    return
  end
  -- What I answer is what was on screen when I pressed r, whatever is read while I type.
  local text = self:input{ title = "Reply to " .. it.key }
  if not text or not text:match("%S") then return end
  local _, err = foreman('reply --seen "$SEEN" "$KEY" "$TEXT"', { SEEN = pane.seen, KEY = it.key, TEXT = text })
  say(self, err or ("Sent to " .. it.key))
  refresh(self)
end

-- y and n press a key in the agent's pane, as the queue's do, and only on a prompt that is all on
-- the strip and still in the pane: this reads the pane again first.
local function press(self, key, did)
  local it, pane = current(self), self.cache.pane
  if not it then return end
  if not on_prompt(it) then
    say(self, it.key .. " " .. asks(it) .. ": r replies, enter goes there")
    return
  end
  if not pane or pane.key ~= it.key or not pane.seen or pane.answered then
    say(self, it.key .. "'s prompt isn't read yet")
    return
  end
  if self.cache.shown ~= pane then
    say(self, "the prompt doesn't fit: make the strip taller, or enter goes there")
    return
  end
  -- A second press waits for the pane to be read again.
  pane.answered = true
  say(self, agents.press(it, pane, key, did))
  refresh(self)
end
keys["y"] = function(self) press(self, "enter", "enter") end
keys["n"] = function(self) press(self, "escape", "esc") end

function Strip:draw(frame)
  local w, h = frame.width, frame.height
  local items, cache = self.cache.items, self.cache
  local function put(y, ...) if y <= h then frame:print(1, y, ...) end end
  cache.shown = nil
  if not items then
    put(1, cache.err and red(cache.err) or dim("Reading the agents…"))
    return
  end
  if #items == 0 then put(1, green("✓ "), dim("No agent needs you"))
  else put(1, yellow(#items .. (#items == 1 and " agent needs you" or " agents need you"))) end

  local it, at = current(self)
  local pane, lines = cache.pane, {}
  if it and pane and pane.key == it.key then
    -- Wrapped, not cut: y answers a command I must have been able to read to its end.
    for _, line in ipairs(pane.lines) do
      for _, part in ipairs(rex.text.wrap(line, w)) do lines[#lines + 1] = part end
    end
  end
  -- Between the heading and the last line, a prompt gets the room it needs before the other rows
  -- do; any other pane leaves the rows theirs.
  local room = h - 2
  local want = it and on_prompt(it) and #lines or math.min(#lines, 4)
  local rows = math.min(#items, math.max(1, room - want))
  local top = math.max(0, at - rows)
  for i = 1, rows do
    local row = items[top + i]
    local mark = row.state == "error" and "✗ " or "▲ "
    if top + i == at then
      local line = mark .. row.key .. "  " .. asks(row) .. "  " .. (row.title or "")
      put(1 + i, selected(rex.text.pad(rex.text.truncate(line, w), w)))
    else
      put(1 + i, red(mark), bold(row.key), "  ", yellow(asks(row)), "  ", dim(row.title or ""))
    end
  end

  room = room - rows
  if #lines > 0 and #lines <= room then cache.shown = pane end
  local y = 2 + rows + (#lines < room and 1 or 0)
  for i = math.max(1, #lines - room + 1), #lines do
    put(y, lines[i])
    y = y + 1
  end
  if h >= 3 then
    if cache.err then put(h, red(cache.err))
    elseif cache.said and rex.time.monotonic() - cache.said_at < SAID then put(h, yellow(cache.said))
    elseif it then put(h, dim("enter go  " .. (on_prompt(it) and "y yes  n no" or "r reply") .. "  ↑↓ select")) end
  end
end
