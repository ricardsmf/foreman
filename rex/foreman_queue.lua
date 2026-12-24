-- foreman as a block Rex draws: the queue, every dispatched agent, every open PR of mine by what it
-- waits on and the reviews asked of me, with what the selected one holds beside them; the board's two views, which
-- foreman_board.lua has; today and the stats, in foreman_day.lua; and the menus of foreman_menu.lua. rex/foreman.lua declares it where the server has block types in Lua. The
-- engine is foreman's commands; README's "The block" says what the keys and the methods do.
--
-- A block handles one key, timer or call at a time, so nothing here waits for foreman to read: each
-- read is a job (load below) that a tick collects.

local agents = require("foreman_agents")

local TICK, POLL, PRS, SAID = 0.25, 5, 300, 10 -- seconds
local SOON, WATCH = 1, 240 -- seconds between two reads that events ask for, and one listener's life
local WIDE = 100 -- columns from which the reading pane sits beside the list

local style = rex.tui.style
local plain = style{}
local bold, dim = style{ bold = true }, style{ fg = "bright_black" }
local red, yellow, green = style{ fg = "red" }, style{ fg = "yellow" }, style{ fg = "green" }

local Queue = rex.block_type{ name = "com.ricardsmf.foremanqueue.queue", title = "Foreman" }

local HELP = {
  queue = {
    "enter        go to its session, resuming a closed one", "y n          answer the prompt it waits on: enter, or esc",
    "f            type a reply to the agent", "x            mark reviewed",
    ">            bring its change to the next stage, which the last line names; on a review you owe, have it drafted",
    "K twice      close its session, or drop a closed one", "c            list or fold the closed agents",
    "d            its diff beside", "r            its diff in codiff, beside the agent", "v            its screenshots and video",
    "p            the port it serves on, in a browser beside", "m            have a conflicting PR's base merged in",
    "T            have a PR's review threads addressed",
  },
  board = {
    "enter        dispatch an agent on it", "s            go to its agent's session",
    "/            filter: every word must match; esc clears it", "m            mine, or on PRs: my review requested, mine, all",
    "a            one assignee's or author's, then the next", "P            another project's tickets, or a JQL's; empty, the default's",
    "ctrl+w       change a ticket's status", "ctrl+y       change its assignee",
  },
  today = { "enter        go to its agent, dispatch one on a ticket up next, or open what is done", "s            go to its agent's session" },
  stats = { "← →          today, 7 days, 30 days", "g            by ticket, or by repo" },
  all = {
    "tab          the queue, the tickets, the PRs, today, the stats", "↑ ↓  j k     pick; pageup pagedown by ten",
    "space →      read it; ← or esc puts it away", "ctrl+u ctrl+d  scroll what you read",
    "o            its page in a browser beside", "t            a new task", "ctrl+x       clean up finished worktrees", "ctrl+r       read everything again", "?            these keys",
  },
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

-- A job still running after this long is a hung network call; a dispatch has its own limit.
local GIVE_UP, DISPATCH = 300, 660 -- seconds

-- Runs command through the login shell, and hands what it printed to done(out, err, more) at a later
-- tick: more has its exit code, and out and err whatever that was.
-- One job a name: a newer one replaces the older, whose result is dropped.
local function load(self, name, command, env, done, limit)
  env = env or {}
  env.FOREMAN_BIN = rex.settings.command or "foreman"
  self.cache.job_count = self.cache.job_count + 1
  env.JOB_DIR = job_dir(self)
  env.JOB = env.JOB_DIR .. "/" .. self.cache.job_count
  local r, err = rex.exec({ "/bin/sh", "-c", DETACH, os.getenv("SHELL") or "/bin/sh", command }, { env = env, timeout = 5 })
  if not r or not r.ok then done(nil, r and r.stderr or tostring(err), {}) return end
  local old = self.cache.jobs[name]
  if old then old.done = nil self.cache.jobs[old.file] = old end
  self.cache.jobs[name] = { file = env.JOB, done = done, at = rex.time.monotonic(), limit = limit or GIVE_UP }
end

local function take(path)
  local f = io.open(path, "rb")
  if not f then return nil end
  local text = f:read("*a")
  f:close()
  os.remove(path)
  return text
end

-- Hands over the jobs that ended.
local function collect(self)
  local ended = {}
  for name, job in pairs(self.cache.jobs) do
    job.code = take(job.file .. ".done")
    if job.code or rex.time.monotonic() - job.at > job.limit then ended[#ended + 1] = name end
  end
  for _, name in ipairs(ended) do
    local job = self.cache.jobs[name]
    self.cache.jobs[name] = nil
    local out, err = take(job.file .. ".out"), take(job.file .. ".err")
    if job.done then
      local more = { code = tonumber(job.code), out = out or "", err = err or "" }
      if not job.code then job.done(nil, "no answer after " .. job.limit .. " seconds", more)
      elseif more.code == 0 then job.done(more.out, nil, more)
      else job.done(nil, more.err:match("%S") and err or "foreman failed", more) end
      self:redraw()
    end
  end
end

-- Items --------------------------------------------------------------------------------------------

local GROUPS = { "needs you", "review", "owed", "working", "waiting", "idle", "closed" }

-- Today may list two dispatches of one key.
local function id_of(it) return it.kind .. " " .. it.key .. (it.dispatch and " " .. it.dispatch or "") end

-- The rows, by group, as foreman agents last listed them.
local function arrange(self)
  local by = {}
  for _, g in ipairs(GROUPS) do by[g] = {} end
  for _, it in ipairs(self.cache.listing or {}) do table.insert(by[it.group] or by.idle, it) end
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

local board, day, menu -- foreman_board.lua's, foreman_day.lua's and foreman_menu.lua's, made below of what they share

local VIEWS = { { "queue", "Queue" }, { "tickets", "Tickets" }, { "prs", "PRs" }, { "today", "Today" }, { "stats", "Stats" } }

local function on_board(self) return board.views[self.state.view] ~= nil end

-- What has the view, nil for the queue's own.
local function side_of(view) return board.views[view] and board or day.views[view] and day or nil end
local function side(self) return side_of(self.state.view) end

local function rows(self)
  local other = side(self)
  if other then return other.rows(self) end
  return self.cache.items or {}
end

-- Each view keeps its own cursor.
local function at_of(self) return side(self) and "at_" .. self.state.view or "at" end

local function current(self)
  local items = rows(self)
  for i, it in ipairs(items) do
    if id_of(it) == self.state[at_of(self)] then return it, i end
  end
  -- The row left the list: the one now in its place, rather than the top.
  local i = math.max(1, math.min(#items, self.cache.index or 1))
  return items[i], i
end

local function text(out)
  local lines = {}
  out = out:gsub("%s+$", "")
  out = out:gsub("\r", "")
  out = out:gsub("\t", "  ")
  for line in (out .. "\n"):gmatch("(.-)\n") do lines[#lines + 1] = line end
  return { lines = lines }
end

-- What the reading pane shows of the row: what a blocked agent's pane asks, a finished one's
-- report, else the end of the screen; a PR as gh prints it.
local function read(self, again)
  if side(self) then
    if not again then side(self).read(self) end
    return
  end
  local it = current(self)
  if not it then self.cache.detail = nil return end
  local id = id_of(it)
  local detail = self.cache.detail
  local stamp = id .. " " .. tostring(it.state) .. " " .. tostring(it.reportAt) .. " " .. tostring(it.status)
  local live = it.state == "blocked" or it.state == "working" or it.state == "error"
  if detail and detail.stamp == stamp and not (again and live) then return end
  if not detail or detail.id ~= id then self.cache.detail = { id = id, stamp = stamp, lines = { "Reading…" } } end
  local command, parse
  if it.kind == "fold" then
    self.cache.detail = { id = id, stamp = stamp, lines = { "c, or enter, lists the closed agents." } }
    return
  elseif it.kind == "pr" then
    command, parse = 'gh pr view "$URL"', text
  elseif live or not it.report then
    if it.state == "closed" then
      self.cache.detail = { id = id, stamp = stamp, lines = { "It wrote no report, and its session is closed.", "enter resumes it." } }
      return
    elseif it.state == "unreachable" then
      self.cache.detail = { id = id, stamp = stamp, lines = { it.host .. " doesn't answer, and no report has come from there." } }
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

-- Says what foreman did on the side of a read.
local function noted(self, more)
  local what = more.err and more.err:match("upkeep: ([^\n]+)")
  if what then say(self, what) end
end

-- Takes what foreman agents listed. A review's agent and its PR share a key, so what looks for an
-- agent by its key looks among the agents alone.
local function take_list(self, list)
  self.cache.listing, self.cache.agents, self.cache.err = list, {}, nil
  for _, it in ipairs(list) do if it.kind ~= "pr" then table.insert(self.cache.agents, it) end end
  arrange(self)
end

local function list_agents(self)
  if self.cache.jobs.agents then return end
  load(self, "agents", '"$FOREMAN_BIN" agents --json --last-prs --upkeep', nil, function(out, err)
    self.cache.listed = rex.time.monotonic()
    local list = out and decode(out)
    if not list then self.cache.err = "foreman agents: " .. first_line(err or "it printed no list") return end
    take_list(self, list)
    read(self, true)
  end)
end

local function list_prs(self)
  if self.cache.jobs.prs then return end
  load(self, "prs", '"$FOREMAN_BIN" agents --json --prs --upkeep', nil, function(out, err, more)
    self.cache.prs_at = rex.time.monotonic()
    local list = out and decode(out)
    if not list then say(self, "PRs: " .. first_line(err or "foreman printed no list")) return end
    take_list(self, list)
    read(self)
    noted(self, more)
  end)
end

-- A Lua block gets the events of its own session alone, so a script hears every session's and prints
-- a line for each. It ends by itself, so one whose block is gone doesn't stay.
local LISTEN = [[
for _, name in ipairs{ "terminal.program_status_changed", "terminal.program_status_removed", "terminal.ports_changed",
  "terminal.child_exited", "block_created", "block_closed", "session_created", "session_destroyed" } do
  rex.on(name, function() print(name) end)
end]]

-- Keeps the listener running, and reads the agents when it has printed more.
local function watch(self, now)
  local cache = self.cache
  local job = cache.jobs.watch
  if not job then
    -- One that fails at once is tried again a minute later; POLL covers for it.
    if now - (cache.watched or -60) < 60 then return end
    cache.watched, cache.heard = now, 0
    load(self, "watch", 'rex do --all --for "$WATCH" -e "$LISTEN"', { WATCH = WATCH .. "s", LISTEN = LISTEN }, function() end)
    return
  end
  local f = io.open(job.file .. ".out", "rb")
  if f then
    local size = f:seek("end")
    f:close()
    if size > cache.heard then cache.heard, cache.changed = size, true end
  end
  if cache.changed and not cache.jobs.agents and now - (cache.listed or 0) >= SOON then
    cache.changed = false
    list_agents(self)
  end
end

local function start(self)
  self.cache.jobs, self.cache.job_count = {}, 0
  -- What this block left before a restart, and what blocks closed for a day did.
  rex.exec({ "/bin/sh", "-c", 'rm -rf "$JOB_DIR"; find "$JOBS" -mindepth 1 -maxdepth 1 -mtime +0 -exec rm -rf {} +' },
    { env = { JOB_DIR = job_dir(self), JOBS = JOBS }, timeout = 5 })
  self:every(TICK, function()
    local now = rex.time.monotonic()
    if now - (self.cache.listed or -POLL) >= POLL then list_agents(self) end
    if now - (self.cache.prs_at or -PRS) >= PRS then list_prs(self) end
    watch(self, now)
    board.tick(self, now)
    day.tick(self, now)
    collect(self)
    if self.cache.said and now - self.cache.said_at >= SAID then
      self.cache.said, self.cache.confirm = nil, nil
      self:redraw()
    end
  end)
end
Queue.create = start
Queue.restore = start

local function pick(self, i)
  local items = rows(self)
  if #items == 0 then return end
  i = math.max(1, math.min(#items, i))
  self.state[at_of(self)], self.cache.index, self.cache.scroll, self.cache.confirm = id_of(items[i]), i, 0, nil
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

-- Starts an agent: foreman dispatch with an option for each of want's.
local function dispatch(self, want)
  local command, env = '"$FOREMAN_BIN" dispatch --notify', {}
  for _, name in ipairs{ "ticket", "pr", "repo", "agent" } do
    if want[name] then
      command = command .. " --" .. name .. ' "$FOREMAN_' .. name:upper() .. '"'
      env["FOREMAN_" .. name:upper()] = want[name]
    end
  end
  for _, name in ipairs{ "fix", "draft", "no_scope", "poteto", "no_worktree", "again" } do
    if want[name] then command = command .. " --" .. name:gsub("_", "-") end
  end
  if want.task then command, env.FOREMAN_TASK = command .. ' -- "$FOREMAN_TASK"', want.task end
  -- A name of its own: a second dispatch doesn't replace one under way.
  self.cache.dispatches = (self.cache.dispatches or 0) + 1
  self.cache.starting = (self.cache.starting or 0) + 1
  load(self, "dispatch " .. self.cache.dispatches, command, env, function(out, err)
    self.cache.starting = self.cache.starting - 1
    say(self, first_line(out or err))
    list_agents(self)
  end, DISPATCH)
end

local function age(at)
  local t = at and rex.time.parse(at)
  if not t then return "" end
  local m = (rex.time.now() - t) / 60
  if m < 1 then return "now" elseif m < 60 then return math.floor(m) .. "m"
  elseif m < 60 * 24 then return math.floor(m / 60) .. "h" end
  return math.floor(m / 60 / 24) .. "d"
end

local kit = {
  load = load, say = say, noted = noted, first_line = first_line, decode = decode, text = text, read = read, pick = pick,
  current = current, id_of = id_of, dispatch = dispatch, show = agents.show, age = age, list_agents = list_agents,
}
board = require("foreman_board")(kit)
kit.fit, kit.mark, kit.read_text, kit.replace = board.fit, board.mark, board.read, board.replace
day = require("foreman_day")(kit)
menu = require("foreman_menu")(kit)

-- Keys ---------------------------------------------------------------------------------------------

local keys = {}
-- A key on the queue's row, when there is one that isn't the fold, and on the board's and on today's,
-- when it does something there.
local function on_row(name, run, on_boards, on_days)
  keys[name] = function(self)
    if name ~= "K" and name ~= ">" then self.cache.confirm = nil end
    local it = current(self)
    if side(self) then
      local there = on_board(self) and on_boards or not on_board(self) and on_days
      if it and there then there(self, it) end
    elseif it and it.kind ~= "fold" and run then run(self, it) end
  end
end

local function show_view(self, view)
  self.state.view, self.state.reading, self.cache.who, self.cache.confirm = view, false, nil, nil
  self.cache.index, self.cache.scroll, self.cache.top, self.cache.detail, self.cache.settle = 1, 0, 0, nil, nil
  board.filter(self)
  read(self)
  self:redraw()
end

local function turn(by)
  return function(self)
    local at = 1
    for i, v in ipairs(VIEWS) do if v[1] == self.state.view then at = i end end
    self.state.query = nil
    show_view(self, VIEWS[(at - 1 + by) % #VIEWS + 1][1])
  end
end
keys["tab"], keys["shift+tab"] = turn(1), turn(-1)
for name, run in pairs{ ["/"] = "find", a = "next_person", P = "project" } do
  keys[name] = function(self) if on_board(self) then board[run](self) end end
end
local function show_agent(self, it) board.show_agent(self, it) end
on_row("s", nil, show_agent, show_agent)
keys["t"] = function(self) board.open_form(self, nil) end

local function step(by)
  return function(self) local _, i = current(self) pick(self, i + by) end
end
keys["down"], keys["up"], keys["j"], keys["k"] = step(1), step(-1), step(1), step(-1)
keys["pagedown"], keys["pageup"] = step(10), step(-10)

local function fold(self)
  self.state.closed = not self.state.closed
  if self.cache.listing then arrange(self) end
  local _, i = current(self)
  pick(self, i)
end
keys["c"] = function(self) if not side(self) then fold(self) end end

local function scroll(by)
  return function(self) self.cache.scroll = math.max(0, (self.cache.scroll or 0) + by) self:redraw() end
end
keys["ctrl+d"], keys["ctrl+u"] = scroll(10), scroll(-10)

local function open_reading(self)
  if self.state.reading then scroll(10)(self) else self.state.reading, self.cache.scroll = true, 0 self:redraw() end
end
keys["space"] = open_reading
keys["right"] = function(self) if self.state.view == "stats" then day.period(self, 1) else open_reading(self) end end
keys["g"] = function(self) if self.state.view == "stats" then day.group(self) end end
local function close_reading(self) self.state.reading, self.cache.help, self.cache.scroll = false, false, 0 self:redraw() end
keys["left"] = function(self)
  if self.state.view == "stats" and not self.state.reading then day.period(self, -1) else close_reading(self) end
end
keys["esc"] = function(self)
  if self.cache.help or self.state.reading or not on_board(self) or not board.clear(self) then close_reading(self) end
end
keys["?"] = function(self) self.cache.help = not self.cache.help self:redraw() end
keys["ctrl+r"] = function(self)
  self.cache.detail, self.cache.texts = nil, nil
  list_agents(self)
  list_prs(self)
  board.load(self, "tickets")
  if side(self) then side(self).load(self, self.state.view) end
  say(self, "Reading everything again…")
end

-- The agent on a PR: the one reviewing it, for one that asks for my review; else the one fixing it, or
-- its ticket's, named in the PR's title.
local function agent_on(self, pr)
  local owed = pr.group == "owed"
  -- Rex's Lua has no %f, so a space before the title stands for its start.
  local ticket = not owed and (" " .. (pr.title or "")):match("[^%w](%u[%u%d]+%-%d+)")
  local found
  for _, it in ipairs(self.cache.agents or {}) do
    if it.key == (owed and "" or "fix:") .. pr.key then return it end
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
local function browse_day(self, it)
  if it.url then browse(self, it) elseif it.kind ~= "stat" then say(self, it.key .. " has no ticket or PR to open") end
end
on_row("o", browse, browse, browse_day)

-- Shows the agent's session, resuming a closed one.
local function go(self, it)
  if it.state == "unreachable" then say(self, it.host .. " doesn't answer, so " .. it.key .. " may still be running there") return end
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

keys["enter"] = function(self)
  local it = current(self)
  if not it or it.kind == "stat" then return end
  if on_board(self) or it.kind == "issue" then board.open_form(self, it) return end
  if it.kind == "fold" then fold(self) return end
  if it.kind == "day" then
    local on
    for _, a in ipairs(self.cache.agents or {}) do if a.key == it.key and not it.what then on = a end end
    if on then go(self, on) else browse_day(self, it) end
    return
  end
  if it.kind == "pr" then
    local on = agent_on(self, it)
    if not on then browse(self, it) return end
    it = on
  end
  go(self, it)
end

-- Has foreman do something with the agent's work, in a pane or a browser beside this block or beside
-- the agent, and says how that went.
local function on_work(name, doing, command, done)
  on_row(name, function(self, it)
    if it.kind == "pr" then say(self, "A PR has no worktree of its own: enter goes to its agent") return end
    say(self, doing .. " " .. it.key .. "…")
    load(self, "work", '"$FOREMAN_BIN" ' .. command .. ' "$KEY"', { KEY = it.key, REX_BLOCK = self.id }, function(out, err)
      say(self, out and done and done(self, it, out) or first_line(out or err))
    end)
  end)
end
on_work("d", "Opening the diff of", "diff --beside")
on_work("v", "Opening the evidence of", "evidence")
on_work("r", "Opening codiff on", "codiff", function(self, it, out)
  return agents.show(self, out:match("%S*session:%S+"), it.key) or "Opened codiff beside " .. it.key .. ": m there sends it your comments"
end)

on_row("p", function(self, it)
  local ports = it.ports or {}
  if #ports == 0 then say(self, "Nothing in " .. it.key .. "'s session listens on a port") return end
  -- One port a press, in turn: which of several is the app, only I can tell.
  self.cache.ports = self.cache.ports or {}
  local n = (self.cache.ports[it.key] or 0) % #ports + 1
  self.cache.ports[it.key] = n
  browse(self, { key = ports[n].url, url = ports[n].url })
end)

-- Has foreman tell the agent on a PR's branch what the PR needs, or with none there opens the form on
-- a fix.
local function on_branch(self, it, command, env, after)
  env.KEY = it.key
  load(self, "tell", '"$FOREMAN_BIN" ' .. command .. ' "$KEY"', env, function(out, err, more)
    if more.code == 3 and not self.cache.form and not self.cache.menu then
      board.open_form(self, { kind = "pull", key = it.kind == "pr" and it.key or it.inPr, title = it.title }, { fix = true, text = more.out:match("[^\n]+") })
    end
    say(self, first_line(out or err))
    list_agents(self)
    if after then after(out ~= nil) end
  end)
end
local function tell(what, doing)
  return function(self, it)
    if it.kind ~= "pr" or it.group == "owed" then say(self, "That is for a PR of yours; " .. it.key .. " isn't one") return end
    say(self, doing .. " " .. it.key .. "…")
    on_branch(self, it, "tell " .. what, {})
  end
end
on_row("m", tell("merge-base", "Having the base merged into"), function(self) board.only(self) end)
on_row("T", tell("threads", "Having the review threads addressed on"))

local function on_ticket(open)
  return function(self, it)
    if it.kind == "issue" then open(self, it) else say(self, "Status and assignee are changed on tickets, not PRs") end
  end
end
on_row("ctrl+w", nil, on_ticket(menu.status), function(self, it) if it.kind == "issue" then menu.status(self, it) end end)
on_row("ctrl+y", nil, on_ticket(menu.assign), function(self, it) if it.kind == "issue" then menu.assign(self, it) end end)
keys["ctrl+x"] = function(self) menu.cleanup(self) end

-- Whether the row waits on me.
local function mine(it) return it.group == "needs you" or it.group == "review" end

on_row(">", function(self, it)
  local step = it.next and (it.next.id or it.next["do"])
  local confirm = step and it.key .. " " .. step
  self.cache.stepped = self.cache.stepped or {}
  local last, now = self.cache.stepped[it.key], rex.time.monotonic()
  -- The row says the same until the agent reports that it works.
  if step and last and last.step == step and now < last.til then say(self, it.key .. " was just told: give it a moment") return end
  if it.next and it.next.twice and self.cache.confirm ~= confirm then
    say(self, "> again: " .. it.next.says)
    self.cache.confirm = confirm
    return
  end
  self.cache.confirm = nil
  if it.next then
    say(self, it.key .. ": " .. it.next.says .. "…")
    -- What the row said when > was pressed, or nothing: the change may have moved on since.
    self.cache.stepped[it.key] = { step = step, til = now + 60 }
    on_branch(self, it, 'next --step "$STEP"', { STEP = step }, function(done)
      self.cache.stepped[it.key] = done and { step = step, til = rex.time.monotonic() + 10 } or nil
      list_prs(self)
    end)
    return
  end
  if it.group ~= "owed" then say(self, agents.on_prompt(it) and it.key .. " waits on you first" or it.key .. " has no next step now") return end
  if it.drafted then browse(self, { key = it.key, url = it.drafted }) return end
  say(self, "Starting an agent to draft your review of " .. it.key .. "…")
  dispatch(self, { pr = it.key, draft = true })
end)

on_row("x", function(self, it)
  if not mine(it) and it.group ~= "owed" then say(self, it.key .. " has nothing waiting for you") return end
  say(self, it.group == "owed" and "Leaving " .. it.key .. " out until it asks again…" or "Marking " .. it.key .. " reviewed…")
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
local NO_VIEW = "the views are queue, tickets, prs, today and stats"

Queue.methods.list = {
  description = "List what the block shows: the queue's agents and PRs with their group, key, title and state, or with view, tickets, prs, today or stats, that view's rows as last loaded, before its filters.",
  args = { view = "string?" },
  run = function(self, args)
    local out = {}
    if args.view and args.view ~= "queue" then
      if not side_of(args.view) then error(NO_VIEW, 0) end
      local list = (self.cache.lists or {})[args.view]
      if not list then side_of(args.view).load(self, args.view) error("the " .. args.view .. " are loading: ask again in a few seconds", 0) end
      for _, it in ipairs(list.all) do
        out[#out + 1] = { key = it.key, kind = it.sort or it.kind == "pull" and "pr" or it.kind == "stat" and "stat" or "ticket", group = it.group, title = it.title,
          status = it.status or it.state or it.what, who = it.assignee or it.author, mine = it.mine }
      end
      return { items = rex.json.array(out) }
    end
    for _, it in ipairs(self.cache.items or {}) do
      if it.kind ~= "fold" then
        out[#out + 1] = { key = it.key, kind = it.kind, group = it.group, title = it.title, state = it.state, waits_for = it.waitsFor }
      end
    end
    return { items = rex.json.array(out) }
  end,
}

Queue.methods.select = {
  description = "Put the cursor on the row with this key, in the view shown, and read it. With view, queue, tickets, prs, today or stats, show that one first.",
  args = { key = "string", view = "string?" },
  run = function(self, args)
    if args.view and args.view ~= (self.state.view or "queue") then
      if args.view ~= "queue" and not side_of(args.view) then error(NO_VIEW, 0) end
      self.state.query = nil
      show_view(self, args.view)
    end
    for i, it in ipairs(rows(self)) do
      if it.key:lower() == args.key:lower() then pick(self, i) return { key = it.key } end
    end
    error("nothing listed has the key " .. args.key, 0)
  end,
}

Queue.methods.dispatch = {
  description = "Start an agent: on a task, a ticket or a PR to review. It answers at once; a notification says how the dispatch ended.",
  args = { task = "string?", ticket = "string?", pr = "string?", repo = "string?", agent = "string?" },
  run = function(self, args)
    if not (args.task or args.ticket or args.pr) then error("dispatch takes a task, a ticket or a pr", 0) end
    if args.ticket and args.pr then error("dispatch takes a ticket or a pr, not both", 0) end
    dispatch(self, args)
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

-- The row's mark, what it says of itself, and their colour.
local function label(it)
  if it.kind == "pr" then
    local what = it.news and "new: " .. it.news or it.waitsFor or it.status or ""
    if it.group == "needs you" then return "✗", what, red elseif it.group == "review" then return "✓", what, green end
    return "○", what, dim
  end
  if it.state == "blocked" or it.state == "error" then return "●", agents.asks(it), red end
  if it.state == "working" then return "●", it.doing or "working", yellow end
  if it.state == "unreachable" then return "○", it.host .. " unreachable", red end
  local what = it.kept and "worktree kept: " .. it.kept or it.asks and "has a question" or it.inPr and "in #" .. (it.inPr:match("#(%d+)") or it.inPr)
    or it.drafted and "review drafted" or not it.report and "no report" or it.stage == "to scope" and "scope to approve"
    or (it.stage == "built" or it.stage == "checked") and it.stage or "done"
  if it.group == "review" then return "✓", what, green end
  return it.group == "idle" and "○" or "◇", what, dim
end

-- The list as lines, each a table of { style, text } pieces, with the row it belongs to.
local function list_lines(self)
  local out, _, at = {}, current(self)
  local function add(row, ...) out[#out + 1] = { row = row, ... } end
  local counts = {}
  for _, it in ipairs(self.cache.items) do counts[it.group] = (counts[it.group] or 0) + 1 end
  local yours = (counts["needs you"] or 0) + (counts["review"] or 0)
  add(nil, yours > 0 and { bold, "Your move  " .. yours } or { dim, "Nothing waits on you." })
  local heads = { owed = "Reviews you owe  " .. (counts.owed or 0), working = "Agents at work", waiting = "Waiting on others", idle = "At rest", closed = "At rest" }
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
      if mine(it) then
        local facts = { what, it.oracleCount, when ~= "" and when or nil }
        local said = {}
        for n = 1, 3 do if facts[n] then said[#said + 1] = facts[n] end end
        add(i, bar, { colour, mark .. " " }, { bold, it.key }, { colour, "  " .. table.concat(said, "  ·  ") })
        add(i, bar, { plain, "  " }, title)
      elseif it.group == "working" then
        add(i, bar, { colour, mark .. " " }, title)
        add(i, bar, { dim, "  " .. it.key .. "  " .. what .. (it.oracleCount and "  ·  " .. it.oracleCount or "") })
      elseif it.group == "owed" then
        add(i, bar, { colour, mark .. " " }, { plain, it.key }, { dim, "  " .. what .. (when ~= "" and "  ·  " .. when or "") .. "  " }, title)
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
  local _, at = current(self)
  local lines = side(self) and side(self).lines(self, w, at) or list_lines(self)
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

-- How far the row's change has come: the stages it passed, the one it is at in bold, and those ahead.
local STAGES = { "scoped", "built", "checked", "PR", "in review", "merged", "on main" }
local function track(it)
  if it.stage == "dropped" then return { { dim, "its PR was closed without merging" } } end
  if it.stage == "to scope" then return { { bold, "to scope" }, { dim, " › " .. table.concat(STAGES, " › ") } } end
  local at
  for n, stage in ipairs(STAGES) do if stage == it.stage then at = n end end
  local pieces = {}
  for n, stage in ipairs(at and STAGES or {}) do
    pieces[#pieces + 1] = { n == at and bold or n < at and green or dim, stage }
    if n < #STAGES then pieces[#pieces + 1] = { dim, " › " } end
  end
  return pieces
end

-- The reading pane. shown is the prompt when all of it is in view, which y and n ask for.
local function draw_reading(self, frame, x, w, h)
  local it, detail = current(self), self.cache.detail
  if not it then return end
  put(frame, x, 1, w, { { bold, it.kind == "fold" and "Closed agents" or it.key }, { dim, "  " .. (it.title or "") } })
  if side(self) then put(frame, x, 2, w, { { side(self).fact(self, it) } }) else put(frame, x, 2, w, track(it)) end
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

-- The first line: the views, the one shown in bold, and what it holds.
local function draw_header(self, frame, w)
  local view, cache = self.state.view or "queue", self.cache
  local yours = 0
  for _, it in ipairs(cache.items or {}) do if mine(it) then yours = yours + 1 end end
  local pieces, taken = {}, 0
  for _, v in ipairs(VIEWS) do
    local name = v[2] .. (v[1] == "queue" and yours > 0 and " " .. yours or "")
    pieces[#pieces + 1] = { v[1] == view and bold or dim, name }
    pieces[#pieces + 1] = { plain, "   " }
    taken = taken + rex.text.width(name) + 3
  end
  put(frame, 1, 1, w, pieces)
  local right = side(self) and side(self).summary(self) or ""
  if (cache.starting or 0) > 0 then right = "dispatching " .. cache.starting .. "…  " .. right end
  local used = rex.text.width(right)
  if used > 0 and used <= w - taken then put(frame, w - used + 1, 1, used, { { dim, right } }) end
end

function Queue:draw(frame)
  local w, h, cache = frame.width, frame.height, self.cache
  cache.shown, cache.reads = nil, false
  local lists = side(self) ~= nil
  if cache.help then
    local y = 0
    for _, part in ipairs{ HELP[self.state.view] or on_board(self) and HELP.board or HELP.queue, HELP.all } do
      for _, line in ipairs(part) do
        y = y + 1
        if y < h then put(frame, 1, y, w, { { plain, line } }) end
      end
    end
    put(frame, 1, h, w, { { dim, "? or esc closes" } })
    return
  end
  draw_header(self, frame, w)
  -- Under the header, with rows of its own.
  local under = { print = function(_, x, y, ...) frame:print(x, y + 1, ...) end }
  local body = h - 2
  if cache.form then
    for y, line in ipairs(board.form_lines(self, w)) do if y <= body then put(under, 1, y, w, line) end end
  elseif cache.menu then
    for y, line in ipairs(menu.lines(self, w, body)) do if y <= body then put(under, 1, y, w, line) end end
  elseif not lists and not cache.items then
    put(under, 1, 1, w, { cache.err and { red, cache.err } or { dim, "Reading the agents…" } })
    return
  elseif w >= WIDE then
    local left = math.floor(w * (lists and 0.55 or 0.45))
    draw_list(self, under, left - 1, body)
    for y = 1, body do under:print(left + 1, y, dim("│")) end
    draw_reading(self, under, left + 3, w - left - 2, body)
  elseif self.state.reading then draw_reading(self, under, 1, w, body)
  else draw_list(self, under, w, body) end

  local it = current(self)
  local foot
  if cache.said then foot = { yellow, cache.said }
  elseif cache.form then foot = { dim, board.form_foot(self) }
  elseif cache.menu then foot = { dim, menu.foot(self) }
  elseif cache.err then foot = { red, cache.err }
  elseif self.state.view == "stats" then foot = { dim, "←→ days  g by repo or ticket  tab views  ? keys" }
  elseif self.state.view == "today" then foot = { dim, (it and "enter go  o open  space read  " or "") .. "tab views  ? keys" }
  elseif lists then foot = { dim, (it and "enter dispatch  o open  space read  " or "") .. "/ filter  m mine  tab views  ? keys" }
  elseif not it or it.kind == "fold" then foot = { dim, "enter lists them  tab views  ? keys" }
  elseif it.group == "owed" then
    foot = { dim, (it.drafted and "> submit the draft" or "> have it drafted") .. "  o open  x not now  space read  tab views  ? keys" }
  else
    foot = { dim, (it.next and "> " .. it.next.says .. "  " or "") .. "enter go  " .. (it.kind == "pr" and "o open" or agents.on_prompt(it) and "y yes  n no" or "f reply")
      .. (mine(it) and "  x reviewed" or "") .. "  space read  tab views  ? keys" }
  end
  put(frame, 1, h, w, { foot })
end

-- The form and a menu take every key while one is open, and e and E are the form's alone.
keys["e"], keys["E"] = function() end, function() end
for name, run in pairs(keys) do
  Queue.keys[name] = function(self)
    if self.cache.form then board.form_key(self, name) elseif self.cache.menu then menu.key(self, name) else run(self) end
  end
end
