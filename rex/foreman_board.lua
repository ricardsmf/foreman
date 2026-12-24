-- The board of foreman_queue.lua's block: my tickets and the open PRs, each a view beside the queue,
-- and the form that dispatches an agent on one. foreman_queue.lua hands it what they share, as kit.

local LOAD = 300 -- seconds between two loads of the view shown
local SETTLE = 0.3 -- how long the cursor rests on a row before it is read
local EDITING = 24 * 60 * 60 -- how long the form waits for the editor

local style = rex.tui.style
local plain = style{}
local bold, dim = style{ bold = true }, style{ fg = "bright_black" }
local red, yellow, green = style{ fg = "red" }, style{ fg = "yellow" }, style{ fg = "green" }

return function(kit)
  local B = {}

  local VIEWS = {
    tickets = { kind = "issue", command = '"$FOREMAN_BIN" tickets --json --upkeep', name = "Tickets", none = "no tickets" },
    prs = { kind = "pull", command = '"$FOREMAN_BIN" prs --json', name = "PRs", none = "no open PRs" },
  }
  B.views = VIEWS

  -- Lists -------------------------------------------------------------------------------------------

  local function shown(self) return self.state.view end

  local function group_of(it)
    if it.kind == "issue" then return (it.status or "") ~= "" and it.status:lower() or "no status" end
    return it.requested and "review requested" or it.mine and "yours" or "others"
  end

  -- again takes the place of a load under way.
  function B.load(self, view, again)
    if self.cache.jobs[view] and not again then return end
    local command, env = VIEWS[view].command, nil
    if view == "tickets" and self.state.project then command, env = command .. ' -- "$PROJECT"', { PROJECT = self.state.project } end
    kit.load(self, view, command, env, function(out, err, more)
      local got = out and kit.decode(out)
      local list = got and got[view]
      self.cache.loaded = self.cache.loaded or {}
      -- A failure waits for ^r: Jira's may be a sign-in, which would open the browser every time.
      self.cache.loaded[view] = list and rex.time.monotonic() or math.huge
      if not list then kit.say(self, kit.first_line(err or "foreman printed no list")) return end
      for _, it in ipairs(list) do
        it.kind = VIEWS[view].kind
        it.group = group_of(it)
      end
      self.cache.lists = self.cache.lists or {}
      self.cache.lists[view] = { all = list, truncated = got.truncated }
      B.filter(self)
      if shown(self) == view then kit.read(self) end
      kit.noted(self, more)
    end)
  end

  -- The tickets load whatever shows: a dispatched one found Done leaves the queue.
  function B.tick(self, now)
    for view in pairs(VIEWS) do
      if (view == "tickets" or view == shown(self)) and now - ((self.cache.loaded or {})[view] or -LOAD) >= LOAD then B.load(self, view) end
    end
    if self.cache.settle and now >= self.cache.settle then
      self.cache.settle = nil
      B.fetch(self)
    end
  end

  -- The rows of the view shown that pass its filters and hold every word of the filter.
  function B.filter(self)
    local view, out = shown(self), {}
    local list = (self.cache.lists or {})[view]
    if not list then self.cache.rows = nil return end
    local words = {}
    for word in (self.state.query or ""):lower():gmatch("%S+") do words[#words + 1] = word end
    local only = self.state["only_" .. view]
    for _, it in ipairs(list.all) do
      local who = it.assignee or it.author or ""
      local keep = (only ~= "mine" or it.mine) and (only ~= "requested" or it.requested)
        and (not self.cache.who or self.cache.who == who)
      local hay = table.concat({ it.key, it.status or "", who ~= "" and who or "unassigned", it.title,
        table.concat(it.tags or {}, " ") }, " "):lower()
      for _, word in ipairs(words) do keep = keep and hay:find(word, 1, true) ~= nil end
      if keep then out[#out + 1] = it end
    end
    self.cache.rows = out
  end

  function B.rows(self) return self.cache.rows or {} end

  -- The ticket as Jira has it now, in its row, beside the others of its status.
  function B.replace(self, ticket)
    local list = (self.cache.lists or {}).tickets
    for i, it in ipairs(list and list.all or {}) do
      if it.key == ticket.key then
        ticket.kind = "issue"
        ticket.group = group_of(ticket)
        table.remove(list.all, i)
        local to = i
        if ticket.group ~= it.group then
          for n, other in ipairs(list.all) do if other.group == ticket.group then to = n + 1 end end
        end
        table.insert(list.all, to, ticket)
        if self.cache.texts then self.cache.texts[kit.id_of(ticket)] = nil end
        break
      end
    end
    B.filter(self)
    kit.read(self)
  end

  -- Everyone the view's rows are assigned to, or written by, nobody first.
  local function people(self)
    local seen, out = {}, {}
    local list = (self.cache.lists or {})[shown(self)]
    for _, it in ipairs(list and list.all or {}) do
      local who = it.assignee or it.author or ""
      if not seen[who] then seen[who] = true out[#out + 1] = who end
    end
    table.sort(out, function(a, b) return a:lower() < b:lower() end)
    return out
  end

  -- The dispatch on the row: its own, else a PR's fix.
  local function agent_of(self, key)
    local fix
    for _, it in ipairs(self.cache.agents or {}) do
      if it.key == key then return it elseif it.key == "fix:" .. key then fix = it end
    end
    return fix
  end

  local function mark(agent)
    if not agent then return " ", plain, nil end
    if agent.state == "blocked" or agent.state == "error" then return "◆", red, "its agent waits on you" end
    if agent.state == "working" then return "◆", yellow, "its agent is at work" end
    if agent.state == "closed" then return "◇", dim, "its agent's session is closed" end
    if agent.state == "unreachable" then return "◆", dim, "its agent's host doesn't answer" end
    return "◆", plain, "its agent is idle"
  end

  function B.mark(self, key) return mark(agent_of(self, key)) end

  -- What the header says of the view: how many rows pass, and through which filters.
  function B.summary(self)
    local view = shown(self)
    local list = (self.cache.lists or {})[view]
    if not list then
      return (view == "tickets" and self.state.project and self.state.project .. "  ·  " or "") .. (self.cache.jobs[view] and "loading…" or "")
    end
    local parts = {}
    if view == "tickets" then parts[1] = self.state.project and rex.text.truncate(self.state.project, 40) end
    if (self.state.query or "") ~= "" then parts[#parts + 1] = "“" .. self.state.query .. "”" end
    if self.state["only_" .. view] then parts[#parts + 1] = self.state["only_" .. view] end
    if self.cache.who then parts[#parts + 1] = self.cache.who ~= "" and self.cache.who or "unassigned" end
    parts[#parts + 1] = #B.rows(self) .. " of " .. #list.all .. (list.truncated and "+" or "")
    return table.concat(parts, "  ·  ")
  end

  local function fit(text, w)
    text = rex.text.truncate(text, w)
    return text .. (" "):rep(w - rex.text.width(text))
  end
  B.fit = fit

  -- The view as lines of { style, text } pieces, with the row each belongs to, w columns wide.
  function B.lines(self, w, at)
    local rows, out, head = B.rows(self), {}, nil
    if #rows == 0 then
      local view = shown(self)
      local loaded = (self.cache.lists or {})[view]
      return { { { dim, loaded and (#loaded.all > 0 and "nothing passes the filters" or VIEWS[view].none)
        or self.cache.jobs[view] and "Loading…" or "nothing loaded: ^r tries again" } } }
    end
    local key_w, counts = 0, {}
    for _, it in ipairs(rows) do
      key_w = math.max(key_w, rex.text.width(it.key))
      counts[it.group] = (counts[it.group] or 0) + 1
    end
    local who_w = (self.cache.who or self.state["only_" .. shown(self)] == "mine" or w < 80) and 0 or 14
    local status_w = 0
    for _, it in ipairs(rows) do
      if it.kind == "pull" and not it.requested then status_w = math.max(status_w, math.min(12, rex.text.width(it.status or ""))) end
    end
    for i, it in ipairs(rows) do
      if it.group ~= head then
        if head then out[#out + 1] = {} end
        head = it.group
        out[#out + 1] = { { head:find("blocked", 1, true) and red or bold, head:sub(1, 1):upper() .. head:sub(2) }, { dim, "  " .. counts[head] } }
      end
      local here, status = i == at, it.kind == "pull" and not it.requested and it.status or nil
      local sign, colour = mark(agent_of(self, it.key))
      local line = { row = i, { here and yellow or plain, here and "▌" or " " }, { colour, sign .. " " } }
      local title_w = w - 3 - key_w - 2 - (who_w > 0 and who_w + 2 or 0) - (status_w > 0 and status_w + 2 or 0)
      line[#line + 1] = { here and bold or plain, fit(it.title or "", math.max(8, title_w)) .. "  " }
      if who_w > 0 then
        local who = it.assignee or it.author or ""
        line[#line + 1] = { it.mine and plain or dim, fit(who ~= "" and who or "unassigned", who_w) .. "  " }
      end
      if status_w > 0 then
        local tone = it.category == "Blocked" and red or it.category == "Done" and green or dim
        line[#line + 1] = { tone, fit(status or "", status_w) .. "  " }
      end
      line[#line + 1] = { dim, it.key }
      out[#out + 1] = line
    end
    return out
  end

  -- The small print over what the reading pane shows of the row.
  function B.fact(self, it)
    local _, colour, what = mark(agent_of(self, it.key))
    if it.failing and #it.failing > 0 then return red, "failed: " .. table.concat(it.failing, ", ") end
    return what and colour or dim, what or table.concat(it.tags or {}, ", ")
  end

  -- Reading -----------------------------------------------------------------------------------------

  -- Shows the row's text, once the cursor has rested on it when it isn't read yet.
  function B.read(self)
    local it = kit.current(self)
    if not it then self.cache.detail = nil return end
    local id, texts = kit.id_of(it), self.cache.texts or {}
    self.cache.settle = nil
    if texts[id] then self.cache.detail = { id = id, lines = texts[id] } return end
    self.cache.detail = { id = id, lines = { "Reading…" } }
    self.cache.settle = rex.time.monotonic() + SETTLE
  end

  function B.fetch(self)
    local it = kit.current(self)
    if not it or not (VIEWS[shown(self)] or shown(self) == "today") then return end
    local id = kit.id_of(it)
    -- A dispatch of today's is what the log has of it.
    local command = it.kind == "day" and 'log --dispatch "$RUN" "$KEY"' or 'show "$KEY"'
    kit.load(self, "detail", '"$FOREMAN_BIN" ' .. command, { KEY = it.key, RUN = it.dispatch }, function(out, err)
      local lines = kit.text(out or kit.first_line(err)).lines
      -- Its title is over the pane already.
      if out and (lines[1] or ""):match("^# ") then
        table.remove(lines, 1)
        if lines[1] == "" then table.remove(lines, 1) end
      end
      self.cache.texts = self.cache.texts or {}
      if out then self.cache.texts[id] = lines end
      local now = kit.current(self)
      if now and kit.id_of(now) == id then self.cache.detail = { id = id, lines = lines } end
    end)
  end

  -- The form ----------------------------------------------------------------------------------------

  -- The repos and agents a dispatch can take, read each time the form opens.
  local function load_repos(self, done)
    kit.load(self, "repos", '"$FOREMAN_BIN" repos --json', nil, function(out, err)
      local got = out and kit.decode(out)
      if not got then
        self.cache.form = nil
        kit.say(self, kit.first_line(err or "foreman repos printed no list"))
        return
      end
      done(got)
    end)
  end

  local function repo_of(form) return form.repos[form.repo] end

  -- The agent follows the repo until one is picked by hand.
  local function follow(form)
    if form.picked then return end
    local want = repo_of(form).agent
    for i, a in ipairs(form.agents) do if a.label == want then form.agent = i end end
  end

  local function fields(form)
    if form.kind == "pull" then return { "agent", "fix", "text" } end
    if repo_of(form).path == "" then return { "agent", "poteto", "repo", "text" } end
    if form.kind == "issue" then return { "agent", "scope", "worktree", "poteto", "repo", "text" } end
    return { "agent", "worktree", "poteto", "repo", "text" }
  end

  -- Opens the form on a row, or with none on a task, in the repo the row's project last used.
  function B.open_form(self, it, preset)
    preset = preset or {}
    local form = { kind = it and it.kind or "task", row = it, scope = true, worktree = true, text = preset.text or "", fix = preset.fix, field = "agent", loading = true }
    local near = kit.current(self)
    self.cache.form = form
    load_repos(self, function(got)
      form.repos, form.agents, form.agent, form.repo, form.loading = got.repos, got.agents, 1, 1, false
      if form.kind == "task" then
        form.field = "text"
        form.repos[#form.repos + 1] = { name = "no repo", path = "", agent = got.noRepoAgent }
      end
      local key = (it or near or {}).key or ""
      local last = (got.projects or {})[key:match("^(%u[%u%d]*)%-%d+$") or ""]
      for i, r in ipairs(form.repos) do
        if r.path == last or (form.kind == "pull" and r.name:lower() == key:match("^[^#]*"):lower()) then form.repo = i end
      end
      if #form.repos == 0 then
        self.cache.form = nil
        kit.say(self, "foreman repos lists none to dispatch in")
        return
      end
      follow(form)
    end)
    self:redraw()
  end

  -- Writes the text in $EDITOR, in a pane beside the block: self:input takes one line.
  local function edit_beside(self, form)
    form.field = "text"
    if form.editing then kit.say(self, "It is open in your editor: save and quit brings it back") return end
    form.editing = true
    kit.load(self, "editor", [[printf %s "$TEXT" > "$JOB.md" && rex split --wait -b "$REX_BLOCK" -- /bin/sh -c '${VISUAL:-${EDITOR:-vi}} "$1"' sh "$JOB.md" > /dev/null && cat "$JOB.md"]],
      { TEXT = form.text, REX_BLOCK = self.id }, function(out, err, more)
        if self.cache.form ~= form then return end
        form.editing, form.leaving = nil, nil
        if out then form.text, form.confirmed = out:gsub("%s+$", ""), false
        else
          local why = (more.err or ""):match("%S") and not more.err:find("exit status", 1, true) and kit.first_line(err)
          kit.say(self, why or "The editor ended with an error, so the text is as it was")
        end
      end, EDITING)
  end

  local function edit_text(self, form)
    if form.editing or form.text:find("\n") then edit_beside(self, form) return end
    local text = self:input{ title = form.kind == "task" and "The task" or "Extra context for " .. form.row.key, text = form.text }
    if text then form.text, form.confirmed = text, false end
    self:redraw()
  end

  local function find_repo(self, form)
    local word = self:input{ title = "Repo" }
    if not word or not word:match("%S") then return end
    word = word:lower():match("^%s*(.-)%s*$")
    for i, r in ipairs(form.repos) do
      if (r.name .. " " .. r.path):lower():find(word, 1, true) then form.repo = i follow(form) self:redraw() return end
    end
    kit.say(self, "no repo matches " .. word)
  end

  local function change(form, by)
    local field = form.field
    if field == "agent" then form.agent, form.picked = (form.agent - 1 + by) % #form.agents + 1, true
    elseif field == "repo" then form.repo = (form.repo - 1 + by) % #form.repos + 1 follow(form)
    elseif field ~= "text" then form[field] = not form[field] end
  end

  local function submit(self, form)
    if form.editing then edit_beside(self, form) return end
    if form.kind == "task" and not form.text:match("%S") then
      edit_text(self, form)
      return
    end
    local key = form.row and form.row.key
    -- A second agent would work in the first one's worktree.
    local on
    for _, a in ipairs(self.cache.agents or {}) do
      if key and a.key == (form.fix and "fix:" .. key or key) and a.state ~= "closed" then on = a end
    end
    if on and not form.confirmed then
      form.confirmed = true
      kit.say(self, on.key .. "'s agent session is still open (" .. on.state .. "): enter again starts a second agent")
      return
    end
    local repo = repo_of(form)
    kit.dispatch(self, {
      ticket = form.kind == "issue" and key or nil, pr = form.kind == "pull" and key or nil,
      repo = form.kind ~= "pull" and repo.path ~= "" and repo.path or nil,
      agent = form.agents[form.agent].label, task = form.text:match("%S") and form.text or nil,
      fix = form.fix, poteto = form.kind ~= "pull" and form.poteto,
      no_scope = form.kind == "issue" and not form.scope,
      no_worktree = form.kind ~= "pull" and repo.path ~= "" and not form.worktree, again = on ~= nil,
    })
    self.cache.form = nil
    kit.say(self, "Dispatching " .. (key or "the task") .. "…")
  end

  -- A key while the form is open: it has them all.
  function B.form_key(self, name)
    local form = self.cache.form
    if name == "esc" then
      if form.editing and not form.leaving then
        form.leaving = true
        kit.say(self, "Its text is open in your editor: esc again leaves without it")
        return
      end
      self.cache.form = nil
      self:redraw()
      return
    end
    if form.loading then return end
    if name ~= "enter" then form.confirmed = false end
    local list, at = fields(form), 1
    for i, field in ipairs(list) do if field == form.field then at = i end end
    form.field = list[at]
    if name == "enter" then submit(self, form)
    elseif name == "tab" or name == "down" or name == "j" then form.field = list[at % #list + 1]
    elseif name == "shift+tab" or name == "up" or name == "k" then form.field = list[(at - 2) % #list + 1]
    elseif name == "e" or (form.field == "text" and (name == "space" or name == "right")) then form.field = "text" edit_text(self, form)
    elseif name == "E" then edit_beside(self, form)
    elseif name == "/" and form.field == "repo" then find_repo(self, form)
    elseif name == "left" then change(form, -1)
    elseif name == "right" or name == "space" then change(form, 1) end
    self:redraw()
  end

  -- The form as lines of pieces, w columns wide.
  function B.form_lines(self, w)
    local form = self.cache.form
    local out = { { { bold, form.kind == "task" and "New task" or "Dispatch " .. form.row.key },
      { dim, form.row and "  " .. (form.row.title or "") or "" } }, {} }
    if form.loading then out[#out + 1] = { { dim, "Reading the repos…" } } return out end
    local repo, agent = repo_of(form), form.agents[form.agent]
    local says = {
      agent = { "Agent", agent.label, agent.note },
      scope = { "Scope first", form.scope and "yes" or "no", form.scope and "it stops on what it would build, for you to approve" or "it builds straight away" },
      worktree = { "Worktree", form.worktree and "yes" or "no", form.worktree and "a new one beside the checkout" or "work in the checkout itself" },
      poteto = { "Poteto mode", form.poteto and "on" or "off", "" },
      fix = { "Work", form.fix and "fix it" or "review it", form.fix and "on the PR's own branch" or "" },
      repo = { "Repo", repo.name, repo.path ~= "" and repo.path or "a scratch directory" },
      text = { form.kind == "task" and "Task" or "Context", nil, "" },
    }
    for _, field in ipairs(fields(form)) do
      local here, say = field == form.field, says[field]
      local bar = { here and yellow or plain, here and "▌ " or "  " }
      local name = { here and bold or dim, fit(say[1], 13) }
      if field == "text" then
        local written = form.text ~= "" and not form.editing
        local lines = {}
        for _, line in ipairs(written and kit.text(form.text).lines or {}) do
          for _, part in ipairs(rex.text.wrap(line, math.max(10, w - 15))) do lines[#lines + 1] = part end
        end
        if not written then
          lines[1] = form.editing and "in your editor: save and quit brings it back"
            or form.kind == "task" and "space writes what to do, E in your editor" or "space adds to what the agent is told, E in your editor"
        end
        for i, line in ipairs(lines) do
          out[#out + 1] = { bar, i == 1 and name or { plain, (" "):rep(13) }, { written and plain or dim, line } }
        end
      else
        out[#out + 1] = { bar, name, { here and bold or plain, here and "‹ " .. say[2] .. " ›" or say[2] }, { dim, "  " .. say[3] } }
      end
    end
    return out
  end

  function B.form_foot(self)
    local form = self.cache.form
    return "enter dispatch  ↑↓ field  ←→ change  " .. (form.field == "repo" and "/ find  " or "e write  E in your editor  ") .. "esc back"
  end

  -- Keys --------------------------------------------------------------------------------------------

  local function refilter(self)
    B.filter(self)
    kit.pick(self, 1)
    self:redraw()
  end

  function B.find(self)
    local text = self:input{ title = "Filter " .. VIEWS[shown(self)].name, text = self.state.query or "" }
    if text then self.state.query = text refilter(self) end
  end

  -- Lists another project's open tickets, or a JQL's, until it is emptied.
  function B.project(self)
    if shown(self) ~= "tickets" then return end
    local text = self:input{ title = "Project or JQL, empty for the default project", text = self.state.project or "" }
    if not text then return end
    text = text:match("^%s*(.-)%s*$")
    self.state.project = text ~= "" and text or nil
    self.state.query, self.cache.who = nil, nil
    if self.cache.lists then self.cache.lists.tickets = nil end
    refilter(self)
    B.load(self, "tickets", true)
  end

  -- Tickets: everyone's or mine. PRs: all, my review requested, mine.
  function B.only(self)
    local at = "only_" .. shown(self)
    local now = self.state[at]
    if shown(self) == "tickets" then self.state[at] = not now and "mine" or nil
    else self.state[at] = not now and "requested" or now == "requested" and "mine" or nil end
    self.cache.who = nil
    refilter(self)
  end

  function B.next_person(self)
    local list = people(self)
    local at = 0
    for i, who in ipairs(list) do if who == self.cache.who then at = i end end
    self.cache.who, self.state["only_" .. shown(self)] = list[at + 1], nil
    refilter(self)
  end

  -- Whether esc had a filter to clear.
  function B.clear(self)
    if (self.state.query or "") == "" and not self.cache.who then return false end
    self.state.query, self.cache.who = nil, nil
    refilter(self)
    return true
  end

  function B.show_agent(self, it)
    local agent = agent_of(self, it.key)
    if not agent or agent.state == "closed" then kit.say(self, "No open agent session for " .. it.key) return end
    local err = kit.show(self, agent.session, agent.key)
    if err then kit.say(self, err) end
  end

  return B
end
