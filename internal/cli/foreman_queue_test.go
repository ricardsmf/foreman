package cli

import (
	"slices"
	"strings"
	"testing"

	lua "github.com/yuin/gopher-lua"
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

// What the PRs say of an agent, that its work is in one, holds between their loads, until it
// writes a new report.
func TestQueueBlockHoldsWhatPrsSay(t *testing.T) {
	inPr := queued("FLD-2", "idle", "done", "report", "/r", "reportAt", "a", "inPr", "app#7")
	h := queueBlock(t, nil, inPr)
	h.agents = []map[string]any{queued("FLD-2", "review", "done", "report", "/r", "reportAt", "a")}
	h.now += 6
	h.settle()
	wantHas(t, h.draw(), "Nothing waits on you.", "in #7")
	h.agents[0]["reportAt"] = "b"
	h.now += 6
	h.settle()
	wantHas(t, h.draw(), "Your move  1")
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
