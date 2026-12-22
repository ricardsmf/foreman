-- The menus of foreman_queue.lua's block: a ticket's status and assignee, and the worktrees to clean
-- up. One takes the block's place, and every key, until it closes. foreman_queue.lua hands it what they
-- share, as kit.

local style = rex.tui.style
local plain = style{}
local bold, dim = style{ bold = true }, style{ fg = "bright_black" }
local yellow, green = style{ fg = "yellow" }, style{ fg = "green" }

return function(kit)
  local M = {}

  local function close(self, menu)
    if self.cache.menu == menu then self.cache.menu = nil end
    self:redraw()
  end

  -- Reads the menu's items: what command prints, through items.
  local function fill(self, menu, command, env, items)
    menu.loading = true
    kit.load(self, "menu", command, env, function(out, err)
      if self.cache.menu ~= menu then return end
      local got = out and kit.decode(out)
      if not got then close(self, menu) kit.say(self, kit.first_line(err or "foreman printed no list")) return end
      menu.items, menu.at, menu.loading = items(got), 1, false
    end)
    self:redraw()
  end

  -- Changes the ticket, and shows it as Jira has it after. The menu stays on a failure.
  local function change(self, menu, command, env)
    menu.busy = true
    kit.say(self, "Changing " .. menu.key .. "…")
    kit.load(self, "change " .. menu.key, command, env, function(out, err)
      menu.busy = false
      local got = out and kit.decode(out)
      if not got then kit.say(self, kit.first_line(err or "foreman printed no answer")) return end
      if got.ticket then kit.replace(self, got.ticket) end
      close(self, menu)
      kit.say(self, got.said)
    end)
  end

  function M.status(self, it)
    local menu = { title = "Status of " .. it.key, about = it.title, key = it.key, items = {}, at = 1 }
    self.cache.menu = menu
    menu.choose = function(item) change(self, menu, '"$FOREMAN_BIN" status --json "$KEY" "$TO"', { KEY = it.key, TO = item.id }) end
    fill(self, menu, '"$FOREMAN_BIN" status --json "$KEY"', { KEY = it.key }, function(got)
      for _, c in ipairs(got.choices) do
        if c.name:lower() == (it.status or ""):lower() then c.note = (c.note and c.note .. "  " or "") .. "(now)" end
      end
      return got.choices
    end)
  end

  function M.assign(self, it)
    local menu = { title = "Assignee of " .. it.key, about = it.title, key = it.key, items = {}, at = 1 }
    self.cache.menu = menu
    -- Jira is asked for the one picked by name, and foreman takes them by id from what it answers.
    menu.choose = function(item)
      local someone = item.id ~= "" and item.note ~= "me"
      change(self, menu, '"$FOREMAN_BIN" assign --json --find "$FIND" "$KEY" "$TO"',
        { KEY = it.key, TO = someone and item.id or item.id == "" and "none" or "me", FIND = someone and item.name or "" })
    end
    menu.find = function(text)
      menu.query = text
      fill(self, menu, '"$FOREMAN_BIN" assign --json --find "$FIND" "$KEY"', { KEY = it.key, FIND = text }, function(got) return got.choices end)
    end
    menu.find("")
  end

  function M.cleanup(self)
    local menu = { title = "Clean up worktrees", about = "whose ticket is done, PR is closed, or task's session is closed", items = {}, at = 1, ticks = true }
    self.cache.menu = menu
    menu.choose = function()
      local names, env = {}, {}
      for i, item in ipairs(menu.items) do
        if item.picked then names[#names + 1], env["KEY_" .. i] = '"$KEY_' .. i .. '"', item.name end
      end
      if #names == 0 then kit.say(self, "Nothing is ticked: space ticks a row") return end
      menu.busy = true
      kit.say(self, "Removing " .. #names .. "…")
      kit.load(self, "cleanup", '"$FOREMAN_BIN" cleanup ' .. table.concat(names, " "), env, function(out, err)
        close(self, menu)
        local last = (out or ""):match("([^\n]+)%s*$")
        kit.say(self, last or kit.first_line(err))
        kit.list_agents(self)
      end)
    end
    fill(self, menu, '"$FOREMAN_BIN" cleanup --json', nil, function(got)
      local items = {}
      for _, c in ipairs(got.candidates) do
        items[#items + 1] = { name = c.key, note = table.concat(c.notes, " · ") .. "  " .. c.dir, picked = c.picked }
      end
      if got.failed and #got.failed > 0 then kit.say(self, "Couldn't check " .. #got.failed .. ": " .. got.failed[1])
      elseif #items == 0 then
        close(self, menu)
        kit.say(self, "No worktrees to clean up: every dispatched ticket, PR and task is still open")
      end
      return items
    end)
  end

  function M.key(self, name)
    local menu = self.cache.menu
    if name == "esc" then close(self, menu) return end
    if menu.loading or menu.busy then return end
    local step = ({ down = 1, j = 1, up = -1, k = -1, pagedown = 10, pageup = -10 })[name]
    local item = menu.items[menu.at]
    if step then menu.at = math.max(1, math.min(#menu.items, menu.at + step))
    elseif name == "enter" and item then menu.choose(item)
    elseif name == "space" and menu.ticks and item then item.picked = not item.picked
    elseif name == "a" and menu.ticks then
      local all = true
      for _, i in ipairs(menu.items) do all = all and i.picked end
      for _, i in ipairs(menu.items) do i.picked = not all end
    elseif name == "/" and menu.find then
      local text = self:input{ title = "Find someone", text = menu.query or "" }
      if text then menu.find(text) end
    end
    self:redraw()
  end

  -- The menu as lines of pieces, h of them at most.
  function M.lines(self, w, h)
    local menu = self.cache.menu
    local out = { { { bold, menu.title }, { dim, "  " .. (menu.about or "") } }, {} }
    if menu.loading then out[3] = { { dim, "Loading…" } } return out end
    if #menu.items == 0 then out[3] = { { dim, "nothing to pick" } } return out end
    local name_w, room = 0, math.max(1, h - 2)
    for _, item in ipairs(menu.items) do name_w = math.max(name_w, math.min(32, rex.text.width(item.name))) end
    menu.top = math.max(menu.at - room, math.min(menu.top or 0, menu.at - 1, math.max(0, #menu.items - room)))
    for i = menu.top + 1, math.min(#menu.items, menu.top + room) do
      local item, here = menu.items[i], i == menu.at
      local line = { { here and yellow or plain, here and "▌ " or "  " } }
      if menu.ticks then line[#line + 1] = { item.picked and green or dim, item.picked and "[x] " or "[ ] " } end
      line[#line + 1] = { here and bold or plain, kit.fit(item.name, name_w) .. "  " }
      line[#line + 1] = { dim, item.note or "" }
      out[#out + 1] = line
    end
    return out
  end

  function M.foot(self)
    local menu = self.cache.menu
    if menu.ticks then return "enter removes the ticked  space tick  a all  esc back" end
    return "enter set  ↑↓ pick  " .. (menu.find and "/ find  " or "") .. "esc back"
  end

  return M
end
