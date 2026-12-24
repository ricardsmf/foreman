package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	lua "github.com/yuin/gopher-lua"

	"foreman/internal/github"
	"foreman/internal/queue"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// queueBlock is rex/foreman_queue.lua's block with agents listed and prs loaded.
func queueBlock(t *testing.T, prs []map[string]any, agents ...map[string]any) *stripHost {
	t.Helper()
	h := newLuaBlock(t, "foreman_queue.lua", agents...)
	h.w, h.h, h.prs = 140, 24, prs
	return h.settle()
}

// settle runs the block's timer until what it started has come back and been read.
func (h *stripHost) settle() *stripHost {
	h.t.Helper()
	for range 4 {
		h.call(h.tick)
	}
	return h
}

// press is a key and what follows from it.
func (h *stripHost) press(keys ...string) string {
	h.t.Helper()
	for _, k := range keys {
		h.key(k)
		h.settle()
	}
	return h.draw()
}

// show has foreman tickets or prs print board from the next load, and waits for it.
func (h *stripHost) show(board string) *stripHost {
	h.t.Helper()
	h.board, h.loads = board, 0
	h.now += 301
	return h.settle()
}

func (h *stripHost) method(name string, args map[string]string) (*lua.LTable, error) {
	h.t.Helper()
	tbl := h.L.NewTable()
	for k, v := range args {
		tbl.RawSetString(k, lua.LString(v))
	}
	run := h.block.RawGetString("methods").(*lua.LTable).RawGetString(name).(*lua.LTable).RawGetString("run")
	if err := h.L.CallByParam(lua.P{Fn: run, NRet: 1, Protect: true}, h.self, tbl); err != nil {
		return nil, err
	}
	out := h.L.Get(-1).(*lua.LTable)
	h.L.Pop(1)
	h.settle()
	return out, nil
}

func queued(key, group, state string, more ...string) map[string]any {
	a := map[string]any{"key": key, "kind": "ticket", "group": group, "state": state, "title": "Title of " + key,
		"session": "session:" + key, "pane": "block:" + key}
	for n := 0; n+1 < len(more); n += 2 {
		a[more[n]] = more[n+1]
	}
	return a
}

// It shows every group under its heading, the closed agents folded, and reads the row picked.
func TestQueueBlockLists(t *testing.T) {
	h := queueBlock(t, []map[string]any{{"key": "app#7", "kind": "pr", "group": "waiting", "title": "A PR", "waitsFor": "needs 2 approvals", "url": "https://x/7"}},
		queued("FLD-1", "needs you", "blocked"), queued("FLD-2", "review", "done", "report", "/r", "reportAt", "a"),
		queued("FLD-3", "working", "working", "doing", "Running the tests"), queued("FLD-4", "closed", "closed"))
	h.panes["FLD-1"] = stripPrompt
	got := h.press("ctrl+r")
	wantHas(t, got, "Your move  2", "● FLD-1  waits on a prompt", "✓ FLD-2  done", "Agents at work", "Running the tests",
		"Waiting on others", "needs 2 approvals", "▸ 1 closed", "git push origin HEAD")
	if strings.Contains(got, "FLD-4") {
		t.Errorf("the closed agent shows while folded:\n%s", got)
	}
	wantHas(t, h.press("down"), "Report of FLD-2")
	wantHas(t, h.press("down", "down"), "the PR at https://x/7")
	wantHas(t, h.press("c"), "◇ FLD-4")
}

// The PRs that ask for my review have a heading of their own, which "Your move" doesn't count, and >
// has an agent draft the review, then opens the draft to submit.
func TestQueueBlockReviewsOwed(t *testing.T) {
	owed := map[string]any{"key": "app#7", "kind": "pr", "group": "owed", "title": "Fix FLD-1 at last", "waitsFor": "ana asks", "since": "a", "url": "https://x/7"}
	h := queueBlock(t, []map[string]any{owed}, queued("FLD-1", "idle", "idle"))
	wantHas(t, h.draw(), "Nothing waits on you.", "Reviews you owe  1", "○ app#7  ana asks  ·  2h  Fix FLD-1", "> have it drafted")
	// enter opens the PR, and not the agent on a ticket its title names.
	h.press("enter", "m", ">", "x")
	want := []string{"page https://x/7 beside block:strip", "dispatch --notify --pr app#7 --draft", "reviewed --pr app#7"}
	if !slices.Equal(h.ran, want) || len(h.calls) != 0 {
		t.Errorf("ran %q, want %q; called %q", h.ran, want, h.calls)
	}
	owed["drafted"], h.ran = "https://x/7#r1", nil
	h.press("ctrl+r")
	h.now += 11 // past what it said
	wantHas(t, h.settle().draw(), "> submit the draft")
	if h.press(">"); !slices.Equal(h.ran, []string{"page https://x/7#r1 beside block:strip"}) {
		t.Errorf("with a draft ran %q", h.ran)
	}
	// Its agent's row, while it has one, takes enter.
	h.agents = append(h.agents, map[string]any{"key": "app#7", "kind": "review", "group": "idle", "state": "done", "title": "Fix", "session": "session:r"})
	h.press("ctrl+r")
	if h.press("enter"); !slices.Equal(h.calls, []string{"client.perform client:app session.select session:r"}) {
		t.Errorf("enter called %q, want the review's session", h.calls)
	}
}

// enter on my PR goes to the agent on the ticket its title names, wherever the title names it.
func TestQueueBlockGoesToTheTicketsAgent(t *testing.T) {
	for _, title := range []string{"feat: [FLD-1] Trim the list", "FLD-1 Trim the list"} {
		h := queueBlock(t, []map[string]any{{"key": "app#7", "kind": "pr", "group": "needs you", "title": title, "url": "https://x/7"}}, queued("FLD-1", "idle", "idle"))
		h.press("enter")
		if want := []string{"client.perform client:app session.select session:FLD-1"}; !slices.Equal(h.calls, want) || len(h.ran) != 0 {
			t.Errorf("%q: called %q, ran %q; want %q", title, h.calls, h.ran, want)
		}
	}
}

// A PR's news says once that it is new, from the queue's item to the row.
func TestQueueBlockNews(t *testing.T) {
	testkit.TempState(t)
	items := queue.Items(state.State{}, nil, []github.Pr{{Key: "app#7", Number: 7, Mine: true, CI: "passed", Review: "waiting", News: "ana approved", NewsAt: time.Now()}})
	if len(items) != 1 {
		t.Fatalf("items %v", items)
	}
	b, err := json.Marshal(AgentInfoOf(items[0], state.State{}))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(b, &row); err != nil {
		t.Fatal(err)
	}
	got := queueBlock(t, []map[string]any{row}).draw()
	if wantHas(t, got, "new: ana approved"); strings.Contains(got, "new: new:") {
		t.Errorf("the row says new twice:\n%s", got)
	}
}

// An agent whose host doesn't answer isn't closed: its row says so, and enter doesn't resume it.
func TestQueueBlockUnreachable(t *testing.T) {
	h := queueBlock(t, nil, queued("FLD-1", "idle", "unreachable", "host", "vps"))
	wantHas(t, h.draw(), "○ FLD-1", "vps unreachable")
	wantHas(t, h.press("enter"), "vps doesn't answer")
	if len(h.ran) != 0 || len(h.calls) != 0 {
		t.Errorf("ran %q, called %q", h.ran, h.calls)
	}
}

// > has foreman bring the change to its next stage, asking again before what others see, and opens the
// form on a fix when no agent is on the PR's branch.
func TestQueueBlockNext(t *testing.T) {
	step := func(do, says string, twice bool) map[string]any {
		return map[string]any{"do": do, "says": says, "twice": twice}
	}
	built := queued("FLD-1", "review", "done", "report", "/r", "stage", "built")
	built["next"] = step("check", "have it run its oracles", false)
	h := queueBlock(t, nil, built)
	wantHas(t, h.draw(), "✓ FLD-1  built", "scoped › built › checked › PR › in review › merged › on main", "> have it run its oracles")
	if got := h.press(">"); !slices.Equal(h.ran, []string{"next check FLD-1"}) || !strings.Contains(got, "✓ Told FLD-1") {
		t.Errorf("ran %q:\n%s", h.ran, got)
	}

	// Its row says the same until its agent reports that it works: a second press isn't a second message.
	if got := h.press(">"); len(h.ran) != 1 || !strings.Contains(got, "was just told") {
		t.Errorf("> again ran %q:\n%s", h.ran, got)
	}

	draft := map[string]any{"key": "app#7", "kind": "pr", "group": "waiting", "title": "A PR", "waitsFor": "draft", "url": "https://x/7", "stage": "PR",
		"next": step("ready", "mark #7 ready for review", true)}
	h = queueBlock(t, []map[string]any{draft})
	wantHas(t, h.press(">"), "> again: mark #7 ready for review")
	if len(h.ran) != 0 {
		t.Errorf("one > ran %q", h.ran)
	}
	// What the row does now isn't what the first > asked about.
	draft["next"] = step("ci", "have its CI fixed", true)
	h.press("ctrl+r")
	if h.press(">"); len(h.ran) != 0 {
		t.Errorf("> on another step ran %q", h.ran)
	}
	h.nobody = true
	wantHas(t, h.press(">"), "merge it in")
	if !slices.Equal(h.ran, []string{"next ci app#7"}) || h.self.RawGetString("cache").(*lua.LTable).RawGetString("form") == lua.LNil {
		t.Errorf("ran %q; want the form on a fix", h.ran)
	}

	scope := queued("FLD-3", "review", "done", "report", "/r", "stage", "to scope")
	scope["next"] = step("build", "approve its scope, and have it built", false)
	h = queueBlock(t, nil, scope)
	wantHas(t, h.draw(), "✓ FLD-3  scope to approve", "to scope › scoped › built", "> approve its scope")

	asks := queued("FLD-2", "review", "done", "report", "/r", "stage", "built", "asks", "Which one?")
	h = queueBlock(t, nil, asks)
	wantHas(t, h.press(">"), "✓ FLD-2  has a question", "FLD-2 has no next step now")
}

func TestQueueBlockKeys(t *testing.T) {
	review := queued("FLD-2", "review", "done", "report", "/r", "seen", "done-1")
	for _, tc := range []struct {
		name  string
		agent map[string]any
		keys  []string
		want  []string
		says  string
	}{
		{"x marks reviewed", review, []string{"x"}, []string{"reviewed FLD-2"}, ""},
		{"x on what waits on nothing", queued("FLD-2", "idle", "idle"), []string{"x"}, nil, "nothing waiting for you"},
		{"one K only asks", review, []string{"K"}, nil, "K again closes FLD-2's session"},
		{"two close", review, []string{"K", "K"}, []string{"close FLD-2"}, ""},
		{"another key between them forgets", review, []string{"K", "x", "K"}, []string{"reviewed FLD-2"}, "K again"},
		{"a working one says so", queued("FLD-2", "working", "working"), []string{"K", "K"}, []string{"close --now FLD-2"}, ""},
		{"a closed one is dropped", queued("FLD-2", "review", "closed", "report", "/r"), []string{"K", "K"}, []string{"close --drop FLD-2"}, ""},
		{"o opens its page", review, []string{"o"}, []string{"page FLD-2 beside block:strip"}, ""},
		{"f replies to what it showed", review, []string{"f"}, []string{"reply FLD-2 go on"}, ""},
		{"f reaches a working agent", queued("FLD-2", "working", "working"), []string{"f"}, []string{"reply now FLD-2 go on"}, ""},
		{"f on a prompt", queued("FLD-2", "needs you", "blocked"), []string{"f"}, nil, "y or n answers it"},
		{"y presses enter", queued("FLD-2", "needs you", "blocked"), []string{"y"}, []string{"press session:FLD-2 block:FLD-2 enter"}, "Pressed enter"},
		{"y with no prompt", review, []string{"y"}, nil, "shows no prompt"},
		{"enter resumes a closed one", queued("FLD-2", "review", "closed", "report", "/r"), []string{"enter"}, []string{"resume FLD-2"}, "Resumed FLD-2"},
	} {
		h := newLuaBlock(t, "foreman_queue.lua", tc.agent)
		h.w, h.h, h.typed, h.panes["FLD-2"] = 140, 24, "go on", stripPrompt
		got := h.settle().press(tc.keys...)
		if !slices.Equal(h.ran, tc.want) {
			t.Errorf("%s: ran %q, want %q", tc.name, h.ran, tc.want)
		}
		if tc.says != "" && !strings.Contains(got, tc.says) {
			t.Errorf("%s: no %q in:\n%s", tc.name, tc.says, got)
		}
	}
}

// enter shows an open agent's session, and a closed one's once it has resumed.
func TestQueueBlockGoes(t *testing.T) {
	for state, want := range map[string]string{"done": "session:FLD-1", "closed": "session:new"} {
		h := queueBlock(t, nil, queued("FLD-1", "review", state, "report", "/r"))
		h.press("enter")
		if want := "client.perform client:app session.select " + want; !slices.Equal(h.calls, []string{want}) {
			t.Errorf("%s: called %q, want %q", state, h.calls, want)
		}
	}
}

// Narrow, the list is alone: y answers a prompt only once space has it on screen.
func TestQueueBlockNarrow(t *testing.T) {
	h := newLuaBlock(t, "foreman_queue.lua", queued("FLD-1", "needs you", "blocked"))
	h.w, h.h, h.panes["FLD-1"] = 60, 12, stripPrompt
	h.settle()
	wantHas(t, h.press("y"), "space shows the prompt")
	h.press("space")
	if h.press("y"); !slices.Equal(h.ran, []string{"press session:FLD-1 block:FLD-1 enter"}) {
		t.Errorf("ran %q", h.ran)
	}
}

func TestQueueBlockMethods(t *testing.T) {
	h := queueBlock(t, nil, queued("FLD-1", "needs you", "blocked"), queued("FLD-2", "review", "done", "report", "/r"))
	out, err := h.method("list", nil)
	if err != nil || out.RawGetString("items").(*lua.LTable).Len() != 2 {
		t.Errorf("list: %v, %v", out, err)
	}
	if _, err := h.method("select", map[string]string{"key": "fld-2"}); err != nil {
		t.Error(err)
	}
	wantHas(t, h.draw(), "Report of FLD-2")
	task := `fix the "quoted" $HOME`
	if _, err := h.method("dispatch", map[string]string{"repo": "app", "task": task}); err != nil || !slices.Equal(h.ran, []string{"dispatch --notify --repo app -- " + task}) {
		t.Errorf("dispatch: %v, ran %q", err, h.ran)
	}
	for name, args := range map[string]map[string]string{
		"dispatch": {}, "select": {"key": "FLD-9"}, "list": {"view": "nope"},
		"reply": {"key": "FLD-1", "text": "yes"}, // it waits on a prompt, which the text would answer
	} {
		if _, err := h.method(name, args); err == nil {
			t.Errorf("%s %v: want an error", name, args)
		}
	}
	if len(h.ran) != 1 {
		t.Errorf("ran %q", h.ran)
	}
}

// A foreman that fails says why, and the list it had stays.
func TestQueueBlockFailure(t *testing.T) {
	h := queueBlock(t, nil, queued("FLD-1", "review", "done", "report", "/r"))
	h.fails = "listing Rex sessions: no server\nmore"
	h.now += 6
	h.settle()
	wantHas(t, h.draw(), "FLD-1", "foreman agents: listing Rex sessions: no server")
}

const boardTickets = `{"tickets":[
	{"key":"FLD-1","title":"Trim the syncs","tags":["Airtable"],"status":"In Progress","assignee":"Ana","mine":true},
	{"key":"FLD-2","title":"Fix the login","status":"To Do","assignee":"Rui"},
	{"key":"FLD-3","title":"Trim the logs","status":"To Do"}]}`

const boardPrs = `{"prs":[
	{"key":"app#7","title":"Trim the syncs","status":"requested","author":"ana","requested":true},
	{"key":"app#8","title":"Fix the login","status":"in review","author":"me","mine":true}]}`

// boardBlock is the block on its tickets, with agents dispatched.
func boardBlock(t *testing.T, agents ...map[string]any) *stripHost {
	t.Helper()
	h := queueBlock(t, nil, agents...)
	h.show(boardTickets).press("tab")
	h.now++
	h.settle()
	return h
}

// The tickets show under their statuses, with the agent on each, and the row picked is read once
// the cursor rests on it.
func TestBoardLists(t *testing.T) {
	h := boardBlock(t, queued("FLD-2", "needs you", "blocked"))
	h.w = 160 // from which each row has room for its assignee
	got := h.draw()
	wantHas(t, got, "3 of 3", "In progress  1", "To do  2", "◆ Fix the login", "unassigned", "What FLD-1 says")
	loads := h.loads
	h.press("down", "down")
	if h.loads != loads {
		t.Error("it read a row the cursor passed over")
	}
	h.now++
	h.settle()
	wantHas(t, h.draw(), "What FLD-3 says")
	h.press("up", "up")
	h.now++
	if h.settle(); h.loads != loads+1 {
		t.Errorf("loaded %d times, want a row read before to be kept", h.loads-loads)
	}
}

func TestBoardFilters(t *testing.T) {
	h := boardBlock(t)
	h.typed = "TRIM airtable"
	wantHas(t, h.press("/"), "1 of 3", "FLD-1")
	wantHas(t, h.press("esc"), "3 of 3")
	wantHas(t, h.press("m"), "mine  ·  1 of 3")
	wantHas(t, h.press("a"), "unassigned  ·  1 of 3", "FLD-3")
	wantHas(t, h.press("a"), "Ana  ·  1 of 3")
	h.typed = "nothing like it"
	wantHas(t, h.press("/"), "nothing passes the filters")
	h.show(boardPrs)
	wantHas(t, h.press("tab"), "2 of 2", "Review requested", "Yours", "in review")
	wantHas(t, h.press("m"), "requested  ·  1 of 2", "app#7")
	wantHas(t, h.press("m"), "mine  ·  1 of 2", "app#8")
	wantHas(t, h.press("tab", "tab", "tab"), "Nothing waits on you.")
}

// A load that failed isn't tried again on its own: it may have been a sign-in in the browser.
func TestBoardLoadFails(t *testing.T) {
	h := queueBlock(t, nil)
	h.fails = "Jira: signed out"
	h.show("")
	h.self.RawGetString("cache").(*lua.LTable).RawSetString("lists", lua.LNil)
	wantHas(t, h.press("tab"), "Jira: signed out", "^r tries again")
	h.fails = ""
	h.show(boardTickets)
	if h.loads != 0 {
		t.Error("it tried again")
	}
	wantHas(t, h.press("ctrl+r"), "3 of 3")
}

func TestBoardDispatches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		board string
		agent string // the state of FLD-1's agent, if it has one
		typed string
		keys  []string
		want  []string
	}{
		{"a ticket, in its project's repo on that repo's agent", boardTickets, "", "", []string{"enter", "enter"},
			[]string{"dispatch --notify --ticket FLD-1 --repo /w/app --agent Claude (auto)"}},
		{"the options", boardTickets, "", "mind $X", []string{"enter", "right", "down", "space", "down", "space", "down", "space", "e", "enter"},
			[]string{"dispatch --notify --ticket FLD-1 --repo /w/app --agent Claude --no-scope --poteto --no-worktree -- mind $X"}},
		{"the agent follows the repo", boardTickets, "", "", []string{"enter", "up", "up", "right", "enter"},
			[]string{"dispatch --notify --ticket FLD-1 --repo /p/foreman --agent Claude"}},
		{"esc dispatches nothing", boardTickets, "", "", []string{"enter", "esc"}, nil},
		{"an open session asks first", boardTickets, "idle", "", []string{"enter", "enter"}, nil},
		{"and takes a second enter", boardTickets, "idle", "", []string{"enter", "enter", "enter"},
			[]string{"dispatch --notify --ticket FLD-1 --repo /w/app --agent Claude (auto) --again"}},
		{"a closed one doesn't", boardTickets, "closed", "", []string{"enter", "enter"},
			[]string{"dispatch --notify --ticket FLD-1 --repo /w/app --agent Claude (auto)"}},
		{"a PR's review", boardPrs, "", "", []string{"enter", "enter"}, []string{"dispatch --notify --pr app#7 --agent Claude (auto)"}},
		{"a PR's fix", boardPrs, "", "", []string{"enter", "down", "space", "enter"}, []string{"dispatch --notify --pr app#7 --agent Claude (auto) --fix"}},
		{"a task needs its text", boardTickets, "", "", []string{"t", "enter"}, nil},
		{"a task", boardTickets, "", "look at it", []string{"t", "enter", "enter"},
			[]string{"dispatch --notify --repo /w/app --agent Claude (auto) -- look at it"}},
		{"a task with no repo", boardTickets, "", "look at it", []string{"t", "enter", "up", "right", "enter"},
			[]string{"dispatch --notify --agent Claude -- look at it"}},
	} {
		var agents []map[string]any
		if tc.agent != "" {
			agents = append(agents, queued("FLD-1", "idle", tc.agent))
		}
		h := queueBlock(t, nil, agents...)
		h.typed = tc.typed
		h.show(tc.board).press("tab")
		if tc.board == boardPrs {
			h.press("tab")
		}
		h.press(tc.keys...)
		if !slices.Equal(h.ran, tc.want) {
			t.Errorf("%s: ran %q, want %q\n%s", tc.name, h.ran, tc.want, h.draw())
		}
	}
}

// The queue's keys do nothing on the board.
func TestBoardLeavesTheQueue(t *testing.T) {
	h := boardBlock(t, queued("FLD-1", "needs you", "blocked"))
	h.panes["FLD-1"], h.typed = stripPrompt, "go on"
	h.press("y", "n", "f", "x", "K", "K")
	if len(h.ran) != 0 {
		t.Errorf("ran %q", h.ran)
	}
	h.press("s")
	if want := "client.perform client:app session.select session:FLD-1"; !slices.Equal(h.calls, []string{want}) {
		t.Errorf("s called %q, want %q", h.calls, want)
	}
}

const dayLists = `{"inProgress":[{"key":"FLD-2","kind":"ticket","title":"Fix the login","state":"working","dispatch":"b","url":"https://jira/FLD-2"}],
	"upNext":[{"key":"FLD-3","kind":"ticket","title":"Trim the logs","status":"To Do","url":"https://jira/FLD-3"}],
	"done":[{"key":"FLD-1","kind":"ticket","title":"Trim the syncs","what":"ticket done","at":"2026-12-21T10:00:00Z","dispatch":"a","url":"https://jira/FLD-1"}]}`

const dayStats = `{"days":DAYS,"by":"BY","ticketsDone":1,"prsMerged":2,
	"total":{"in":1000,"out":81200,"cacheRead":48200000,"cacheWrite":0,"cost":12.5,"agentSeconds":11520},
	"rows":[{"name":"FLD-1","title":"Trim the syncs","in":10,"out":940,"cacheRead":0,"cacheWrite":0,"cost":0.001,"agentSeconds":20}]}`

// Today lists what goes on, what is next and what got done, and enter does with each what it is for.
func TestTodayView(t *testing.T) {
	h := queueBlock(t, nil, queued("FLD-2", "working", "working"))
	h.today = dayLists
	h.show(boardTickets).press("tab", "tab", "tab")
	h.settle()
	wantHas(t, h.draw(), "1 in progress  ·  1 up next  ·  1 done", "In progress", "◆ Fix the login", "Up next", "to do", "Done since yesterday", "✓ Trim the syncs", "ticket done")
	h.now++
	h.settle()
	wantHas(t, h.draw(), "run b of FLD-2")
	h.press("enter")
	if want := []string{"client.perform client:app session.select session:FLD-2"}; !slices.Equal(h.calls, want) {
		t.Errorf("enter on an agent called %q, want %q", h.calls, want)
	}
	wantHas(t, h.press("down", "enter"), "Dispatch FLD-3")
	h.press("esc", "down", "enter")
	if want := []string{"page https://jira/FLD-1 beside block:strip"}; !slices.Equal(h.ran, want) {
		t.Errorf("enter on what is done ran %q, want %q", h.ran, want)
	}
}

func TestStatsView(t *testing.T) {
	h := queueBlock(t, nil)
	h.stats = dayStats
	h.press("shift+tab")
	h.settle()
	wantHas(t, h.draw(), "by ticket", "$12.50", "48.3M tokens", "3h 12m worked", "1 ticket done, 2 PRs merged", "<$0.01", "950", "<1m", "Tokens: 950")
	h.press("right", "right", "right", "g")
	h.settle()
	wantHas(t, h.draw(), "by repo")
	if got := h.self.RawGetString("state").(*lua.LTable).RawGetString("days").String(); got != "30" {
		t.Errorf("→ stopped at %s days, want 30", got)
	}
}

func TestTicketMenus(t *testing.T) {
	h := boardBlock(t)
	wantHas(t, h.press("ctrl+w"), "Status of FLD-1", "▌ In Progress", "(now)", "via Send to review")
	if got := h.press("esc"); strings.Contains(got, "Status of") || len(h.ran) != 0 {
		t.Errorf("esc changed something, %q, or left the menu:\n%s", h.ran, got)
	}
	wantHas(t, h.press("ctrl+w", "down", "enter"), "✓ FLD-1 is In Review", "In review  1")
	h.typed = "lopes"
	wantHas(t, h.press("ctrl+y"), "Me Myself", "unassigned")
	h.press("/", "down", "down", "enter", "ctrl+y", "enter", "ctrl+y", "down", "enter")
	want := []string{"status FLD-1 101", "assign FLD-1 acc-lopes Ana lopes", "assign FLD-1 me", "assign FLD-1 none"}
	if !slices.Equal(h.ran, want) {
		t.Errorf("ran %q, want %q", h.ran, want)
	}
	// PRs have neither.
	h.show(boardPrs)
	wantHas(t, h.press("tab", "ctrl+w"), "changed on tickets, not PRs")
}

func TestCleanupMenu(t *testing.T) {
	h := queueBlock(t, nil)
	wantHas(t, h.press("ctrl+x"), "[x] FLD-7", "[ ] FLD-8", "uncommitted changes")
	wantHas(t, h.press("space", "enter"), "Nothing is ticked")
	if len(h.ran) != 0 {
		t.Fatalf("ran %q", h.ran)
	}
	wantHas(t, h.press("a", "enter"), "Removed 1 worktrees")
	if want := []string{"cleanup FLD-7 FLD-8"}; !slices.Equal(h.ran, want) {
		t.Errorf("ran %q, want %q", h.ran, want)
	}
}

// What the old queue did with an agent's work, each a key on its row.
func TestQueueBlockWork(t *testing.T) {
	agent := queued("FLD-1", "idle", "idle")
	agent["ports"] = []map[string]any{{"port": 3000, "url": "http://localhost:3000"}, {"port": 5173, "url": "http://localhost:5173"}}
	pr := map[string]any{"key": "app#7", "kind": "pr", "group": "needs you", "title": "Other", "status": "conflict"}
	h := queueBlock(t, []map[string]any{pr}, agent)
	h.press("m")
	h.press("down", "d", "v", "r", "p", "p", "m")
	want := []string{"tell merge-base app#7", "diff FLD-1 beside block:strip", "evidence FLD-1 beside block:strip", "codiff FLD-1",
		"page http://localhost:3000 beside block:strip", "page http://localhost:5173 beside block:strip"}
	if !slices.Equal(h.ran, want) {
		t.Errorf("ran %q, want %q", h.ran, want)
	}
	if want := []string{"client.perform client:app session.select session:FLD-1"}; !slices.Equal(h.calls, want) {
		t.Errorf("r called %q, want the agent's session shown", h.calls)
	}
	// With no agent on the branch, the form opens on a fix told the same.
	h.nobody = true
	wantHas(t, h.press("up", "m"), "Dispatch app#7", "fix it", "merge it in", "no agent is on the branch")
}

// What the upkeep did is said on the last line.
func TestQueueBlockSaysUpkeep(t *testing.T) {
	h := queueBlock(t, nil)
	h.board, h.notes = boardTickets, "upkeep: Dropped FLD-9 from the queue\n"
	wantHas(t, h.press("ctrl+r"), "Dropped FLD-9 from the queue")
}

// What another session's agent does shows without waiting for the next read.
func TestQueueBlockHears(t *testing.T) {
	h := queueBlock(t, nil, queued("FLD-1", "working", "working"))
	h.agents = []map[string]any{queued("FLD-1", "needs you", "blocked")}
	h.now++
	if h.settle(); strings.Contains(h.draw(), "waits on a prompt") {
		t.Fatal("it read the agents with nothing heard")
	}
	testkit.WriteFile(t, h.heard, "terminal.program_status_changed\n")
	wantHas(t, h.settle().draw(), "Your move  1", "waits on a prompt")
}

func TestBoardProject(t *testing.T) {
	h := boardBlock(t)
	h.typed = " OO "
	wantHas(t, h.press("P"), "OO  ·  3 of 3")
	h.now += 301
	h.settle()
	h.typed = ""
	if got := h.press("P"); strings.Contains(got, "OO") {
		t.Errorf("still on OO:\n%s", got)
	}
	if want := []string{"tickets OO", "tickets OO"}; !slices.Equal(h.ran, want) {
		t.Errorf("ran %q, want %q", h.ran, want)
	}
}

// E writes the form's text in the editor, which may leave several lines; e then goes there too.
func TestBoardEditor(t *testing.T) {
	h := boardBlock(t)
	h.typed, h.editor = "one line", "first\n\nsecond\n"
	wantHas(t, h.press("t", "e", "E"), "first", "second")
	h.press("e")
	h.editor = ""
	wantHas(t, h.press("E"), "ended with an error", "second")
	h.press("enter")
	if want := []string{"edit one line beside block:strip", "edit first\n\nsecond beside block:strip", "edit first\n\nsecond beside block:strip",
		"dispatch --notify --repo /w/app --agent Claude (auto) -- first\n\nsecond"}; !slices.Equal(h.ran, want) {
		t.Errorf("ran %q, want %q", h.ran, want)
	}
}

// While the text is open in the editor enter dispatches nothing, and esc asks first.
func TestBoardEditorOpen(t *testing.T) {
	h := boardBlock(t)
	h.typed, h.editor = "a task", "never read"
	h.press("t", "e")
	h.key("E")
	wantHas(t, h.key("enter"), "save and quit")
	wantHas(t, h.key("esc"), "esc again leaves")
	h.key("esc")
	if got := h.settle().draw(); strings.Contains(got, "New task") || len(h.ran) != 1 {
		t.Errorf("ran %q\n%s", h.ran, got)
	}
}
