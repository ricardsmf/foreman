-- The two views of foreman_queue.lua's block that look at the days: today, and the stats of what the
-- agents used. foreman_queue.lua hands it what they share, as kit.

local LOAD = 60 -- seconds between two loads of the view shown

local style = rex.tui.style
local plain = style{}
local bold, dim = style{ bold = true }, style{ fg = "bright_black" }
local yellow, green = style{ fg = "yellow" }, style{ fg = "green" }

return function(kit)
  local D = {}

  local VIEWS = { today = "Today", stats = "Stats" }
  D.views = VIEWS

  local PERIODS = { 1, 7, 30 }
  local function days(self) return self.state.days or 1 end
  local function by(self) return self.state.by or "ticket" end
  local function period(n) return n == 1 and "today" or n .. " days" end

  local function shown(self) return self.state.view end
  local function list_of(self) return (self.cache.lists or {})[shown(self)] end

  local SECTIONS = { { "inProgress", "in progress" }, { "upNext", "up next" }, { "done", "done since yesterday" } }

  -- Today's three lists as one, each row with its list.
  local function today_rows(got)
    local out = {}
    for _, section in ipairs(SECTIONS) do
      for _, it in ipairs(got[section[1]] or {}) do
        it.group, it.sort = section[2], it.kind
        -- A ticket up next is one to dispatch, as on the board.
        it.kind = section[1] == "upNext" and "issue" or "day"
        out[#out + 1] = it
      end
    end
    return out
  end

  local function stat_rows(got)
    for _, it in ipairs(got.rows or {}) do it.kind, it.key, it.group = "stat", it.name, period(got.days) end
    return got.rows or {}
  end

  function D.load(self, view)
    if view == "today" and self.cache.jobs.today then return end
    local command = view == "today" and '"$FOREMAN_BIN" today --json' or '"$FOREMAN_BIN" stats --json --days "$DAYS" --by "$BY"'
    kit.load(self, view, command, { DAYS = tostring(days(self)), BY = by(self) }, function(out, err)
      local got = out and kit.decode(out)
      self.cache.loaded = self.cache.loaded or {}
      self.cache.loaded[view] = rex.time.monotonic()
      if not got then kit.say(self, kit.first_line(err or "foreman printed no list")) return end
      self.cache.lists = self.cache.lists or {}
      self.cache.lists[view] = { all = view == "today" and today_rows(got) or stat_rows(got), got = got }
      -- A dispatch's timeline may have grown.
      for id in pairs(self.cache.texts or {}) do if id:match("^day ") then self.cache.texts[id] = nil end end
      if shown(self) == view then kit.read(self) end
    end)
  end

  function D.tick(self, now)
    local view = shown(self)
    if VIEWS[view] and now - ((self.cache.loaded or {})[view] or -LOAD) >= LOAD then
      -- Counted from when it was asked: a load that takes long isn't asked for on every tick.
      self.cache.loaded = self.cache.loaded or {}
      self.cache.loaded[view] = now
      D.load(self, view)
    end
  end

  function D.rows(self) local list = list_of(self) return list and list.all or {} end

  -- Figures -----------------------------------------------------------------------------------------

  local function money(c) return c > 0 and c < 0.005 and "<$0.01" or ("$%.2f"):format(c) end

  local function count(n)
    local unit = ""
    if n >= 999500 then n, unit = n / 1e6, "M" elseif n >= 1000 then n, unit = n / 1e3, "k" end
    if unit == "" then return ("%d"):format(n) end
    local text = ("%.1f"):format(n)
    if text:sub(-2) == ".0" then text = text:sub(1, -3) end
    return text .. unit
  end

  local function worked(seconds)
    local m = math.floor(seconds / 60 + 0.5)
    if seconds <= 0 then return "0m" elseif m < 1 then return "<1m" elseif m < 60 then return m .. "m" end
    return ("%dh %02dm"):format(math.floor(m / 60), m % 60)
  end

  local function tokens(t) return t["in"] + t.out + t.cacheRead + t.cacheWrite end

  local function some(n, what) return n .. " " .. what .. (n == 1 and "" or "s") end

  -- Lines -------------------------------------------------------------------------------------------

  -- The title without the tags it starts with, as the board has it.
  local function title_of(it)
    local title = it.title or ""
    local rest = title:match("^%[[^%]]*%]%s*(.+)")
    while rest do title, rest = rest, rest:match("^%[[^%]]*%]%s*(.+)") end
    return title
  end

  function D.summary(self)
    local list = list_of(self)
    if not list then return self.cache.jobs[shown(self)] and (shown(self) == "stats" and "counting…" or "loading…") or "" end
    if shown(self) == "stats" then return "by " .. list.got.by end
    return #(list.got.inProgress or {}) .. " in progress  ·  " .. #(list.got.upNext or {}) .. " up next  ·  " .. #(list.got.done or {}) .. " done"
  end

  local function today_lines(self, w, at)
    local rows, out, head, key_w = D.rows(self), {}, nil, 0
    if #rows == 0 then return { { { dim, "Nothing in progress, up next or done since yesterday." } } } end
    for _, it in ipairs(rows) do key_w = math.max(key_w, math.min(20, rex.text.width(it.key))) end
    for i, it in ipairs(rows) do
      if it.group ~= head then
        if head then out[#out + 1] = {} end
        head = it.group
        out[#out + 1] = { { bold, head:sub(1, 1):upper() .. head:sub(2) } }
      end
      local here, sign, colour = i == at, "○", dim
      if it.what then sign, colour = "✓", green elseif it.kind == "day" then sign, colour = kit.mark(self, it.key) end
      local says = it.what and it.what .. "  " .. kit.age(it.at) or it.state or (it.status or ""):lower()
      local says_w = math.min(rex.text.width(says), math.max(12, math.floor(w / 3)))
      out[#out + 1] = { row = i, { here and yellow or plain, here and "▌" or " " }, { colour, sign .. " " },
        { here and bold or plain, kit.fit(title_of(it), math.max(8, w - 7 - says_w - key_w)) .. "  " },
        { colour, kit.fit(says, says_w) .. "  " }, { dim, kit.fit(it.key, key_w) } }
    end
    return out
  end

  local function stats_lines(self, w, at)
    local periods = {}
    for _, n in ipairs(PERIODS) do
      periods[#periods + 1] = { n == days(self) and bold or dim, period(n) }
      periods[#periods + 1] = { plain, "   " }
    end
    local out, list = { periods }, list_of(self)
    if not list then out[2] = { { dim, "Counting…" } } return out end
    local got, t = list.got, list.got.total
    out[2] = { { bold, money(t.cost) }, { dim, " · " .. count(tokens(t)) .. " tokens · " .. worked(t.agentSeconds) .. " worked · "
      .. some(got.ticketsDone, "ticket") .. " done, " .. some(got.prsMerged, "PR") .. " merged" } }
    out[3] = {}
    if #list.all == 0 then out[4] = { { dim, "No agent of foreman's worked in these days." } } end
    local name_w = 0
    for _, it in ipairs(list.all) do name_w = math.max(name_w, math.min(22, rex.text.width(it.key))) end
    for i, it in ipairs(list.all) do
      local here = i == at
      out[#out + 1] = { row = i, { here and yellow or plain, here and "▌ " or "  " },
        { here and bold or plain, kit.fit(title_of(it), math.max(8, w - 31 - name_w)) },
        { plain, ("%9s  %6s  %7s  "):format(money(it.cost), count(tokens(it)), worked(it.agentSeconds)) }, { dim, kit.fit(it.key, name_w) } }
    end
    return out
  end

  function D.lines(self, w, at)
    if shown(self) == "stats" then return stats_lines(self, w, at) end
    if not list_of(self) then return { { { dim, "Loading…" } } } end
    return today_lines(self, w, at)
  end

  function D.fact(self, it)
    if it.kind == "stat" then return dim, it.repo or "" end
    return it.what and green or dim, it.what or it.state or it.status or ""
  end

  -- Reading -----------------------------------------------------------------------------------------

  function D.read(self)
    local it = kit.current(self)
    if not it or it.kind ~= "stat" then kit.read_text(self) return end
    self.cache.settle = nil
    local lines = { "Cost: " .. money(it.cost) .. " at API prices", "Tokens: " .. count(tokens(it)), "  " .. count(it["in"]) .. " in", "  " .. count(it.out) .. " out",
      "  " .. count(it.cacheRead) .. " cache read", "  " .. count(it.cacheWrite) .. " cache write", "Agent time: " .. worked(it.agentSeconds) }
    if (it.unpriced or 0) > 0 then
      lines[#lines + 1] = ""
      lines[#lines + 1] = count(it.unpriced) .. " of the tokens are on models foreman has no price for; the cost leaves them out."
    end
    self.cache.detail = { id = kit.id_of(it), lines = lines }
  end

  -- Keys --------------------------------------------------------------------------------------------

  local function recount(self)
    if self.cache.lists then self.cache.lists.stats = nil end
    self.cache.detail = nil
    D.load(self, "stats")
    self:redraw()
  end

  function D.period(self, step)
    local at = 1
    for i, n in ipairs(PERIODS) do if n == days(self) then at = i end end
    local to = PERIODS[math.max(1, math.min(#PERIODS, at + step))]
    if to ~= days(self) then self.state.days = to recount(self) end
  end

  function D.group(self)
    self.state.by = by(self) == "ticket" and "repo" or "ticket"
    recount(self)
  end

  return D
end
