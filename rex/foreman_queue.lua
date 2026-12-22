-- foreman's queue as a block Rex draws: every dispatched agent and every open PR of mine, by what
-- it waits on, with what the selected one holds beside them. rex/foreman.lua declares it where the
-- server has block types in Lua. The engine is foreman's commands; README's "The queue block" says
-- what the keys and the methods do.
--
-- A block handles one key, timer or call at a time, so nothing here waits for foreman to read: each
-- read is a job (load below) that a tick collects.

local agents = require("foreman_agents")

local TICK, POLL, PRS, SAID = 0.25, 5, 300, 10 -- seconds
local WIDE = 100 -- columns from which the reading pane sits beside the list

local style = rex.tui.style
local plain = style{}
local bold, dim = style{ bold = true }, style{ fg = "bright_black" }
local red, yellow, green = style{ fg = "red" }, style{ fg = "yellow" }, style{ fg = "green" }

local Queue = rex.block_type{ name = "com.ricardsmf.foremanqueue.queue", title = "Foreman: Queue" }

local HELP = {
  "↑ ↓  j k     pick", "enter        go to its session, resuming a closed one", "space →      read it; ← or esc puts it away",
  "ctrl+u ctrl+d  scroll what you read", "y n          answer the prompt it waits on: enter, or esc",
  "f            type a reply to the agent", "x            mark reviewed", "o            its ticket or PR in a browser beside",
  "K twice      close its session, or drop a closed one", "c            list or fold the closed agents",
  "ctrl+r       read everything again", "?            these keys",
}

local function say(self, text)
  self.cache.said, self.cache.said_at = text, rex.time.monotonic()
  self:redraw()
end

local function first_line(text) return (tostring(text):match("[^\n]+")) or "it failed" end

-- Jobs ---------------------------------------------------------------------------------------------

-- Rex stops what a handler started when the handler returns, and holds every key while one waits. So
-- a job runs in a process group of its own (set -m), which outlives the handler, and leaves what it
-- printed in files, the .done one last.
local DETACH = [[umask 077; mkdir -p "$JOB_DIR"; set -m
{ "$0" -lc "$1" > "$JOB.out" 2> "$JOB.err"; echo $? > "$JOB.part"; mv "$JOB.part" "$JOB.done"; } < /dev/null > /dev/null 2>&1 &]]

local JOBS = (os.getenv("HOME") or "") .. "/.local/state/foreman/blocks"
local function job_dir(self) return JOBS .. "/" .. self.id:gsub("[^%w-]", "-") end

-- Runs command through the login shell, and hands what it printed to done(out, err) at a later tick.
-- One job a name: a newer one replaces the older, whose result is dropped.
local function load(self, name, command, env, done)
  env = env or {}
  env.FOREMAN_BIN = rex.settings.command or "foreman"
  self.cache.job_count = self.cache.job_count + 1
  env.JOB_DIR = job_dir(self)
  env.JOB = env.JOB_DIR .. "/" .. self.cache.job_count
  local r, err = rex.exec({ "/bin/sh", "-c", DETACH, os.getenv("SHELL") or "/bin/sh", command }, { env = env, timeout = 5 })
  if not r or not r.ok then done(nil, r and r.stderr or tostring(err)) return end
  local old = self.cache.jobs[name]
  if old then old.done = nil self.cache.jobs[old.file] = old end
  self.cache.jobs[name] = { file = env.JOB, done = done, at = rex.time.monotonic() }
end

local function take(path)
  local f = io.open(path, "rb")
  if not f then return nil end
  local text = f:read("*a")
  f:close()
  os.remove(path)
  return text
end

-- Hands over the jobs that ended. One that ran for GIVE_UP seconds is a hung network call.
local GIVE_UP = 300
local function collect(self)
  local ended = {}
  for name, job in pairs(self.cache.jobs) do
    job.code = take(job.file .. ".done")
    if job.code or rex.time.monotonic() - job.at > GIVE_UP then ended[#ended + 1] = name end
  end
  for _, name in ipairs(ended) do
    local job = self.cache.jobs[name]
    self.cache.jobs[name] = nil
    local out, err = take(job.file .. ".out"), take(job.file .. ".err")
    if job.done then
      if not job.code then job.done(nil, "no answer after " .. GIVE_UP .. " seconds")
      elseif tonumber(job.code) == 0 then job.done(out or "")
      else job.done(nil, err and err:match("%S") and err or "foreman failed") end
      self:redraw()
    end
  end
end

-- Items --------------------------------------------------------------------------------------------

local GROUPS = { "needs you", "review", "working", "waiting", "idle", "closed" }

local function id_of(it) return it.kind .. " " .. it.key end

-- The rows: the agents as last listed and the PRs as last loaded, by group. An agent whose work is
-- in a PR is known only with the PRs, so what they said of it holds until its report changes.
local function arrange(self)
  local by = {}
  for _, g in ipairs(GROUPS) do by[g] = {} end
  for _, it in ipairs(self.cache.agents or {}) do
    local held = self.cache.held[it.key]
    if held and it.group == "review" and held.reportAt == it.reportAt then
      it.group, it.inPr = it.state == "closed" and "closed" or "idle", held.inPr
    end
    table.insert(by[it.group] or by.idle, it)
  end
  for _, it in ipairs(self.cache.prs or {}) do table.insert(by[it.group] or by.waiting, it) end
  local items, closed = {}, #by.closed
  for _, g in ipairs(GROUPS) do
    if g == "closed" and not self.state.closed then
      if closed > 0 then items[#items + 1] = { kind = "fold", key = "closed", group = g, count = closed } end
    else
      for _, it in ipairs(by[g]) do items[#items + 1] = it end
    end
  end
  self.cache.items = items
end

local function current(self)
  local items = self.cache.items or {}
  for i, it in ipairs(items) do
    if id_of(it) == self.state.at then return it, i end
  end
  -- The row left the list: the one now in its place, rather than the top.
  local i = math.max(1, math.min(#items, self.cache.index or 1))
  return items[i], i
end

-- What the reading pane shows of the row: what a blocked agent's pane asks, a finished one's
-- report, else the end of the screen; a PR as gh prints it.
local function read(self, again)
  local it = current(self)
  if not it then self.cache.detail = nil return end
  local id = id_of(it)
  local detail = self.cache.detail
  local stamp = id .. " " .. tostring(it.state) .. " " .. tostring(it.reportAt) .. " " .. tostring(it.status)
  local live = it.state == "blocked" or it.state == "working" or it.state == "error"
  if detail and detail.stamp == stamp and not (again and live) then return end
  if not detail or detail.id ~= id then self.cache.detail = { id = id, stamp = stamp, lines = { "Reading…" } } end
  local command, parse
  local function text(out)
    local lines = {}
    out = out:gsub("%s+$", "")
    out = out:gsub("\r", "")
    out = out:gsub("\t", "  ")
    for line in (out .. "\n"):gmatch("(.-)\n") do lines[#lines + 1] = line end
    return { lines = lines }
  end
  if it.kind == "fold" then
    self.cache.detail = { id = id, stamp = stamp, lines = { "c, or enter, lists the closed agents." } }
    return
  elseif it.kind == "pr" then
    command, parse = 'gh pr view "$URL"', text
  elseif live or not it.report then
    if it.state == "closed" then
      self.cache.detail = { id = id, stamp = stamp, lines = { "It wrote no report, and its session is closed.", "enter resumes it." } }
      return
    end
    command, parse = '"$FOREMAN_BIN" ' .. agents.SCREEN, function(out) return agents.read_screen(it, out) end
  else
    command, parse = '"$FOREMAN_BIN" report "$KEY"', text
  end
  load(self, "detail", command, { KEY = it.key, URL = it.url }, function(out, err)
    local now = current(self)
    if not now or id_of(now) ~= id then return end
    local got = out and parse(out) or { lines = { first_line(err) } }
    got.id, got.stamp, got.prompt = id, stamp, out ~= nil and it.kind ~= "pr" and agents.on_prompt(it)
    self.cache.detail = got
  end)
end

local function decode(out)
  local ok, list = pcall(rex.json.decode, out)
  if not ok or type(list) ~= "table" then return nil end
  return list
end

local function list_agents(self)
  if self.cache.jobs.agents then return end
  load(self, "agents", '"$FOREMAN_BIN" agents --json', nil, function(out, err)
    self.cache.listed = rex.time.monotonic()
    local list = out and decode(out)
    if not list then self.cache.err = "foreman agents: " .. first_line(err or "it printed no list") return end
    self.cache.agents, self.cache.err = list, nil
    arrange(self)
    read(self, true)
  end)
end

local function list_prs(self)
  if self.cache.jobs.prs then return end
  load(self, "prs", '"$FOREMAN_BIN" agents --json --prs', nil, function(out, err)
    self.cache.prs_at = rex.time.monotonic()
    local list = out and decode(out)
    if not list then say(self, "PRs: " .. first_line(err or "foreman printed no list")) return end
    local prs, held = {}, {}
    for _, it in ipairs(list) do
      if it.kind == "pr" then prs[#prs + 1] = it
      elseif it.inPr then held[it.key] = { reportAt = it.reportAt, inPr = it.inPr } end
    end
    self.cache.prs, self.cache.held = prs, held
    if self.cache.agents then arrange(self) read(self) end
  end)
end

local function start(self)
  self.cache.jobs, self.cache.job_count, self.cache.held = {}, 0, {}
  -- What this block left before a restart, and what blocks closed for a day did.
  rex.exec({ "/bin/sh", "-c", 'rm -rf "$JOB_DIR"; find "$JOBS" -mindepth 1 -maxdepth 1 -mtime +0 -exec rm -rf {} +' },
    { env = { JOB_DIR = job_dir(self), JOBS = JOBS }, timeout = 5 })
  self:every(TICK, function()
    local now = rex.time.monotonic()
    if now - (self.cache.listed or -POLL) >= POLL then list_agents(self) end
    if now - (self.cache.prs_at or -PRS) >= PRS then list_prs(self) end
    collect(self)
    if self.cache.said and now - self.cache.said_at >= SAID then
      self.cache.said, self.cache.confirm = nil, nil
      self:redraw()
    end
  end)
end
Queue.create = start
Queue.restore = start

Queue.on["terminal.program_status_changed"] = function(self) if self.cache.jobs then list_agents(self) end end

local function pick(self, i)
  local items = self.cache.items or {}
  if #items == 0 then return end
  i = math.max(1, math.min(#items, i))
  self.state.at, self.cache.index, self.cache.scroll, self.cache.confirm = id_of(items[i]), i, 0, nil
  read(self)
  self:redraw()
end

-- Runs one of foreman's commands on the row, says how it ended, and lists again.
local function act(self, name, command, env, prs)
  load(self, name, command, env, function(out, err)
    say(self, first_line(out or err))
    list_agents(self)
    if prs then list_prs(self) end
  end)
end

-- Keys ---------------------------------------------------------------------------------------------

local keys = Queue.keys
-- A key on the row, when there is one that isn't the fold.
local function on_row(name, run)
  keys[name] = function(self)
    if name ~= "K" then self.cache.confirm = nil end
    local it = current(self)
    if it and it.kind ~= "fold" then run(self, it) end
  end
end

local function step(by)
  return function(self) local _, i = current(self) pick(self, i + by) end
end
keys["down"], keys["up"], keys["j"], keys["k"] = step(1), step(-1), step(1), step(-1)

local function fold(self)
  self.state.closed = not self.state.closed
  if self.cache.agents then arrange(self) end
  local _, i = current(self)
  pick(self, i)
end
keys["c"] = fold

local function scroll(by)
  return function(self) self.cache.scroll = math.max(0, (self.cache.scroll or 0) + by) self:redraw() end
end
keys["ctrl+d"], keys["ctrl+u"] = scroll(10), scroll(-10)

local function open_reading(self)
  if self.state.reading then scroll(10)(self) else self.state.reading, self.cache.scroll = true, 0 self:redraw() end
end
keys["space"], keys["right"] = open_reading, open_reading
local function close_reading(self) self.state.reading, self.cache.help, self.cache.scroll = false, false, 0 self:redraw() end
keys["left"], keys["esc"] = close_reading, close_reading
keys["?"] = function(self) self.cache.help = not self.cache.help self:redraw() end
keys["ctrl+r"] = function(self)
  self.cache.detail = nil
  list_agents(self)
  list_prs(self)
  say(self, "Reading the agents and the PRs…")
end

-- The agent on a PR: the one fixing it, else its ticket's, named in the PR's title.
local function agent_on(self, pr)
  local ticket = (pr.title or ""):match("%f[%w]%u[%u%d]+%-%d+")
  local found
  for _, it in ipairs(self.cache.agents or {}) do
    if it.key == "fix:" .. pr.key then return it end
    if it.key == ticket then found = it end
  end
  return found
end

local function browse(self, it)
  say(self, "Opening " .. it.key .. "…")
  load(self, "page", '"$FOREMAN_BIN" page "$WHAT"', { WHAT = it.url or it.key, REX_BLOCK = self.id },
    function(out, err) say(self, first_line(out or err)) end)
  -- Opened, what someone did on it is read.
  if it.kind == "pr" and it.news then
    act(self, "reviewed", '"$FOREMAN_BIN" reviewed --pr "$KEY"', { KEY = it.key }, true)
  end
end
on_row("o", browse)

keys["enter"] = function(self)
  local it = current(self)
  if not it then return end
  if it.kind == "fold" then fold(self) return end
  if it.kind == "pr" then
    local on = agent_on(self, it)
    if not on then browse(self, it) return end
    it = on
  end
  if it.state ~= "closed" then
    local err = agents.show(self, it.session, it.key)
    if err then say(self, err) end
    return
  end
  say(self, "Resuming " .. it.key .. "…")
  load(self, "resume", '"$FOREMAN_BIN" resume "$KEY"', { KEY = it.key }, function(out, err)
    local session = out and out:match("%S*session:%S+")
    say(self, session and (agents.show(self, session, it.key) or ("Resumed " .. it.key)) or first_line(err or out))
    list_agents(self)
  end)
end

on_row("x", function(self, it)
  if it.group ~= "needs you" and it.group ~= "review" then say(self, it.key .. " has nothing waiting for you") return end
  say(self, "Marking " .. it.key .. " reviewed…")
  act(self, "reviewed", '"$FOREMAN_BIN" reviewed ' .. (it.kind == "pr" and "--pr " or "") .. '"$KEY"', { KEY = it.key }, it.kind == "pr")
end)

on_row("K", function(self, it)
  if it.kind == "pr" then say(self, "A PR has no agent session to close") return end
  local closed = it.state == "closed"
  local confirm = it.key .. (closed and " drop" or " close")
  if self.cache.confirm ~= confirm then
    say(self, closed and "K again drops " .. it.key .. " from the queue; its worktree and report stay"
      or "K again closes " .. it.key .. "'s session." .. (it.state == "working" and " It is still working." or ""))
    self.cache.confirm, self.cache.confirm_working = confirm, it.state == "working"
    return
  end
  self.cache.confirm = nil
  -- --now only for a second K that was told it is working.
  act(self, "close", '"$FOREMAN_BIN" close ' .. (closed and "--drop " or self.cache.confirm_working and "--now " or "") .. '"$KEY"', { KEY = it.key })
end)

-- What a reply is refused for, nil when the agent takes one.
local function no_reply(it)
  if it.kind == "pr" or it.state == "closed" then return "No open agent session to reply to" end
  if agents.on_prompt(it) then return it.key .. " waits on a prompt: y or n answers it, enter goes there" end
end

on_row("f", function(self, it)
  local why = no_reply(it)
  if why then say(self, why) return end
  -- While it works its screen never holds still, so what it showed can't be held to.
  local detail = self.cache.detail
  local seen = it.state ~= "working" and (detail and detail.id == id_of(it) and detail.seen or it.seen) or nil
  if it.state ~= "working" and not seen then say(self, it.key .. "'s pane isn't read yet") return end
  local text = self:input{ title = "Reply to " .. it.key }
  if not text or not text:match("%S") then return end
  say(self, "Sending to " .. it.key .. "…")
  act(self, "reply", '"$FOREMAN_BIN" reply ' .. (seen and '--seen "$SEEN" ' or "--now ") .. '"$KEY" "$TEXT"',
    { SEEN = seen, KEY = it.key, TEXT = text })
end)

local function press(key, did)
  return function(self, it)
    if it.kind == "pr" or not agents.on_prompt(it) then say(self, it.key .. " shows no prompt to answer here") return end
    local detail = self.cache.detail
    if not detail or detail.id ~= id_of(it) or not detail.prompt or not detail.seen or detail.answered then
      say(self, it.key .. "'s prompt isn't read yet")
    elseif self.cache.shown ~= detail then
      say(self, self.cache.reads and "The prompt doesn't fit here: enter goes there" or "space shows the prompt to answer")
    else
      -- A second press waits for the pane to be read again.
      detail.answered = true
      say(self, agents.press(it, detail, key, did))
      list_agents(self)
    end
  end
end
on_row("y", press("enter", "enter"))
on_row("n", press("escape", "esc"))

-- Methods ------------------------------------------------------------------------------------------

-- What scripts and other blocks may do. None presses a key in a pane: y and n are mine.
Queue.methods.list = {
  description = "List what the queue shows: each agent and PR with its group, key, title and state.",
  run = function(self)
    local out = {}
    for _, it in ipairs(self.cache.items or {}) do
      if it.kind ~= "fold" then
        out[#out + 1] = { key = it.key, kind = it.kind, group = it.group, title = it.title, state = it.state, waits_for = it.waitsFor }
      end
    end
    return { items = rex.json.array(out) }
  end,
}

Queue.methods.select = {
  description = "Put the cursor on the agent or PR with this key, and read it.",
  args = { key = "string" },
  run = function(self, args)
    for i, it in ipairs(self.cache.items or {}) do
      if it.key:lower() == args.key:lower() then pick(self, i) return { key = it.key } end
    end
    error("nothing in the queue has the key " .. args.key, 0)
  end,
}

Queue.methods.dispatch = {
  description = "Start an agent: on a task, a ticket or a PR to review. It answers at once; a notification says how the dispatch ended.",
  args = { task = "string?", ticket = "string?", pr = "string?", repo = "string?", agent = "string?" },
  run = function(self, args)
    if not (args.task or args.ticket or args.pr) then error("dispatch takes a task, a ticket or a pr", 0) end
    if args.ticket and args.pr then error("dispatch takes a ticket or a pr, not both", 0) end
    local command, env = '"$FOREMAN_BIN" dispatch --notify', {}
    for _, name in ipairs{ "ticket", "pr", "repo", "agent" } do
      if args[name] then
        command = command .. " --" .. name .. ' "$FOREMAN_' .. name:upper() .. '"'
        env["FOREMAN_" .. name:upper()] = args[name]
      end
    end
    if args.task then command, env.FOREMAN_TASK = command .. ' -- "$FOREMAN_TASK"', args.task end
    -- A name of its own: a second dispatch doesn't replace one under way.
    self.cache.dispatches = (self.cache.dispatches or 0) + 1
    act(self, "dispatch " .. self.cache.dispatches, command, env)
    return { started = true }
  end,
}

Queue.methods.reply = {
  description = "Paste text in an agent's pane and press enter. With seen, the token foreman screen printed, only while the pane still shows that. Refused while the agent waits on a prompt.",
  args = { key = "string", text = "string", seen = "string?" },
  run = function(self, args)
    for _, it in ipairs(self.cache.agents or {}) do
      if it.key:lower() == args.key:lower() then
        local why = no_reply(it)
        if why then error(why, 0) end
      end
    end
    local out, err = agents.foreman('reply ' .. (args.seen and '--seen "$SEEN" ' or "") .. '"$KEY" "$TEXT"',
      { SEEN = args.seen, KEY = args.key, TEXT = args.text })
    if not out then error(first_line(err), 0) end
    return { sent = true }
  end,
}

Queue.methods.refresh = {
  title = "Foreman Queue: Read Again",
  description = "Read the agents and the PRs again.",
  run = function(self) keys["ctrl+r"](self) return {} end,
}

-- Drawing ------------------------------------------------------------------------------------------

local function age(at)
  local t = at and rex.time.parse(at)
  if not t then return "" end
  local m = (rex.time.now() - t) / 60
  if m < 1 then return "now" elseif m < 60 then return math.floor(m) .. "m"
  elseif m < 60 * 24 then return math.floor(m / 60) .. "h" end
  return math.floor(m / 60 / 24) .. "d"
end

-- The row's mark, what it says of itself, and their colour.
local function label(it)
  if it.kind == "pr" then
    local what = it.news and "new: " .. it.news or it.waitsFor or it.status or ""
    if it.group == "needs you" then return "✗", what, red elseif it.group == "review" then return "✓", what, green end
    return "○", what, dim
  end
  if it.state == "blocked" or it.state == "error" then return "●", agents.asks(it), red end
  if it.state == "working" then return "●", it.doing or "working", yellow end
  local what = it.kept and "worktree kept: " .. it.kept or it.inPr and "in #" .. (it.inPr:match("#(%d+)") or it.inPr)
    or it.report and "done" or "no report"
  if it.group == "review" then return "✓", what, green end
  return it.group == "idle" and "○" or "◇", what, dim
end

local function oracles(it)
  local green_ones = 0
  for _, o in ipairs(it.oracles or {}) do if o.result == "green" then green_ones = green_ones + 1 end end
  return #(it.oracles or {}) > 0 and green_ones .. "/" .. #it.oracles .. " green" or nil
end

-- The list as lines, each a table of { style, text } pieces, with the row it belongs to.
local function list_lines(self)
  local out, _, at = {}, current(self)
  local function add(row, ...) out[#out + 1] = { row = row, ... } end
  local counts = {}
  for _, it in ipairs(self.cache.items) do counts[it.group] = (counts[it.group] or 0) + 1 end
  local mine = (counts["needs you"] or 0) + (counts["review"] or 0)
  add(nil, mine > 0 and { bold, "Your move  " .. mine } or { dim, "Nothing waits on you." })
  local heads = { working = "Agents at work", waiting = "Waiting on others", idle = "At rest", closed = "At rest" }
  local head
  for i, it in ipairs(self.cache.items) do
    if heads[it.group] and heads[it.group] ~= head then
      head = heads[it.group]
      add(nil)
      add(nil, { bold, head })
    end
    local here = i == at
    local bar = { here and yellow or plain, here and "▌" or " " }
    local title = { here and bold or plain, it.title or "" }
    if it.kind == "fold" then
      add(i, bar, { here and bold or dim, "▸ " .. it.count .. " closed" })
    else
      local mark, what, colour = label(it)
      local when = age(it.reportAt or it.since)
      if it.group == "needs you" or it.group == "review" then
        local facts = { what, oracles(it), when ~= "" and when or nil }
        local said = {}
        for n = 1, 3 do if facts[n] then said[#said + 1] = facts[n] end end
        add(i, bar, { colour, mark .. " " }, { bold, it.key }, { colour, "  " .. table.concat(said, "  ·  ") })
        add(i, bar, { plain, "  " }, title)
      elseif it.group == "working" then
        add(i, bar, { colour, mark .. " " }, title)
        add(i, bar, { dim, "  " .. it.key .. "  " .. what .. (oracles(it) and "  ·  " .. oracles(it) or "") })
      else
        add(i, bar, { colour, mark .. " " }, { dim, it.key .. "  " }, title, { dim, "  " .. what })
      end
    end
  end
  return out
end

-- Prints pieces from x, cut at w columns.
local function put(frame, x, y, w, pieces)
  for _, piece in ipairs(pieces) do
    if w <= 0 then return end
    local text = rex.text.truncate(piece[2], w)
    frame:print(x, y, piece[1](text))
    local used = rex.text.width(text)
    x, w = x + used, w - used
  end
end

local function draw_list(self, frame, w, h)
  local lines = list_lines(self)
  local _, at = current(self)
  local first, last
  for n, line in ipairs(lines) do
    if line.row == at then first, last = first or n, n end
  end
  local top = self.cache.top or 0
  if first then
    -- The first row brings its heading along.
    if at == 1 then first = 1 end
    top = math.max(math.min(top, first - 1), last - h)
  end
  top = math.max(0, math.min(top, #lines - h))
  self.cache.top = top
  for y = 1, math.min(h, #lines - top) do put(frame, 1, y, w, lines[top + y]) end
end

-- The reading pane. shown is the prompt when all of it is in view, which y and n ask for.
local function draw_reading(self, frame, x, w, h)
  local it, detail = current(self), self.cache.detail
  if not it then return end
  put(frame, x, 1, w, { { bold, it.kind == "fold" and "Closed agents" or it.key }, { dim, "  " .. (it.title or "") } })
  if not detail or detail.id ~= id_of(it) then return end
  local lines = {}
  for _, line in ipairs(detail.lines) do
    local head = not detail.seen and line:match("^#+%s+(.*)")
    for _, part in ipairs(rex.text.wrap(head or line, w)) do lines[#lines + 1] = { { head and bold or plain, part } } end
  end
  local room = h - 2
  local top = math.max(0, math.min(self.cache.scroll or 0, #lines - room))
  -- A working agent's screen is read from its end.
  if detail.seen and not detail.prompt then top = math.max(0, #lines - room - (self.cache.scroll or 0)) else self.cache.scroll = top end
  for y = 1, math.min(room, #lines - top) do put(frame, x, 2 + y, w, lines[top + y]) end
  self.cache.reads = true
  if detail.prompt and #lines <= room then self.cache.shown = detail end
end

function Queue:draw(frame)
  local w, h, cache = frame.width, frame.height, self.cache
  cache.shown, cache.reads = nil, false
  if cache.help then
    for y, line in ipairs(HELP) do if y < h then put(frame, 1, y, w, { { plain, line } }) end end
    put(frame, 1, h, w, { { dim, "? or esc closes" } })
    return
  end
  if not cache.items then
    put(frame, 1, 1, w, { cache.err and { red, cache.err } or { dim, "Reading the agents…" } })
    return
  end
  local body = h - 1
  if w >= WIDE then
    local left = math.floor(w * 0.45)
    draw_list(self, frame, left - 1, body)
    for y = 1, body do frame:print(left + 1, y, dim("│")) end
    draw_reading(self, frame, left + 3, w - left - 2, body)
  elseif self.state.reading then draw_reading(self, frame, 1, w, body)
  else draw_list(self, frame, w, body) end

  local it = current(self)
  local foot
  if cache.said then foot = { yellow, cache.said }
  elseif cache.err then foot = { red, cache.err }
  elseif not it or it.kind == "fold" then foot = { dim, "enter lists them  ? keys" }
  else
    foot = { dim, "enter go  " .. (it.kind == "pr" and "o open" or agents.on_prompt(it) and "y yes  n no" or "f reply")
      .. ((it.group == "needs you" or it.group == "review") and "  x reviewed" or "") .. "  space read  ? keys" }
  end
  put(frame, 1, h, w, { foot })
end
