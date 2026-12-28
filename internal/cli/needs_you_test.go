package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	lua "github.com/yuin/gopher-lua"

	"foreman/internal/testkit"
)

// stripHost is the rex table a block type in rex/ sees, and the one block of its type: what it runs is
// answered from agents and panes, and the lines it draws are kept.
type stripHost struct {
	t            *testing.T
	L            *lua.LState
	block        *lua.LTable // the type, whose keys and handlers are called with self
	self         *lua.LTable
	agents       []map[string]any
	prs          []map[string]any
	panes        map[string]string     // by key: what foreman screen prints
	typed        string                // what self:input answers
	asked        int                   // how many times it asked
	ran          []string              // the replies and key presses, their variables put in
	calls        []string              // rex.call: the method, client, action and session
	tick         lua.LValue            // what self:every runs
	now          float64               // rex.time.monotonic
	fails        string                // what foreman's own commands say on stderr, "" while they work
	board        string                // what foreman tickets and prs print
	loads        int                   // how often the board ran one of them, or show
	notes        string                // what the tickets are printed with on stderr
	today, stats string                // what foreman today and stats print
	nobody       bool                  // no agent is on a PR branch, for tell
	on           map[string]lua.LValue // what rex.on runs, by event
	editor       string                // what the editor leaves in the file, "" when it ends with an error
	owner        string                // the client that owns the block, as session.list_blocks says
	w, h         int
}

const stripPrompt = "I'll push it now.\n" +
	"────────────────────\n Bash command\n\n   git push origin HEAD\n╌╌╌╌╌╌╌╌\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"

func newStripHost(t *testing.T, agents ...map[string]any) *stripHost {
	t.Helper()
	return newLuaBlock(t, "needs_you.lua", agents...)
}

func newLuaBlock(t *testing.T, file string, agents ...map[string]any) *stripHost {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELL", "/bin/login-shell")
	L := lua.NewState()
	t.Cleanup(L.Close)
	h := &stripHost{t: t, L: L, agents: agents, panes: map[string]string{}, on: map[string]lua.LValue{}, w: 60, h: 14, owner: "client:app"}
	table := func(fields map[string]any) *lua.LTable {
		tbl := L.NewTable()
		for k, v := range fields {
			switch v := v.(type) {
			case func(*lua.LState) int:
				tbl.RawSetString(k, L.NewFunction(v))
			case lua.LValue:
				tbl.RawSetString(k, v)
			}
		}
		return tbl
	}
	nothing := func(*lua.LState) int { return 0 }
	L.SetGlobal("rex", table(map[string]any{
		"settings": L.NewTable(),
		"tui": table(map[string]any{"style": func(L *lua.LState) int {
			L.Push(L.NewFunction(func(L *lua.LState) int { L.Push(lua.LString(L.CheckString(1))); return 1 }))
			return 1
		}}),
		"text": table(map[string]any{
			"pad":      func(L *lua.LState) int { L.Push(L.Get(1)); return 1 },
			"truncate": func(L *lua.LState) int { L.Push(L.Get(1)); return 1 },
			"width":    func(L *lua.LState) int { L.Push(lua.LNumber(len([]rune(L.CheckString(1))))); return 1 },
			"wrap": func(L *lua.LState) int {
				out, line, w := L.NewTable(), []rune(L.CheckString(1)), L.CheckInt(2)
				for len(line) > w {
					out.Append(lua.LString(string(line[:w])))
					line = line[w:]
				}
				out.Append(lua.LString(string(line)))
				L.Push(out)
				return 1
			},
		}),
		"time": table(map[string]any{
			"monotonic": func(L *lua.LState) int { L.Push(lua.LNumber(h.now)); return 1 },
			"now":       func(L *lua.LState) int { L.Push(lua.LNumber(7200)); return 1 },
			"parse":     func(L *lua.LState) int { L.Push(lua.LNumber(0)); return 1 },
		}),
		"json": table(map[string]any{"array": func(L *lua.LState) int { L.Push(L.Get(1)); return 1 }, "decode": func(L *lua.LState) int {
			var v any
			if err := json.Unmarshal([]byte(L.CheckString(1)), &v); err != nil {
				L.RaiseError("%s", err.Error())
			}
			L.Push(toLua(L, v))
			return 1
		}}),
		"exec": func(L *lua.LState) int {
			argv, env := stringsOf(L.CheckTable(1)), stringMap(L.CheckTable(2).RawGetString("env"))
			var stdout, stderr string
			switch {
			case argv[0] != "/bin/sh":
				stdout, stderr = h.run(argv, env)
			case len(argv) == 5: // a job: the login shell, the command, and what it printed in files
				out, errs := h.run([]string{argv[3], "-lc", argv[4]}, env)
				code := "0\n"
				if errs != "" && errs != h.notes {
					code = "1\n"
				}
				if h.nobody && (strings.Contains(argv[4], " tell ") || strings.Contains(argv[4], " next ")) {
					code = "3\n"
				}
				if err := os.MkdirAll(env["JOB_DIR"], 0o755); err != nil {
					t.Fatal(err)
				}
				testkit.WriteFile(t, env["JOB"]+".out", out)
				testkit.WriteFile(t, env["JOB"]+".err", errs)
				testkit.WriteFile(t, env["JOB"]+".done", code)
			}
			L.Push(table(map[string]any{"stdout": lua.LString(stdout), "stderr": lua.LString(stderr), "ok": lua.LBool(stderr == "")}))
			return 1
		},
		"call": func(L *lua.LState) int {
			a := L.CheckTable(2)
			h.calls = append(h.calls, strings.Join([]string{L.CheckString(1), a.RawGetString("client_id").String(), a.RawGetString("action").String(),
				a.RawGetString("args").(*lua.LTable).RawGetString("session_id").String()}, " "))
			L.Push(L.NewTable())
			return 1
		},
		"on": func(L *lua.LState) int { h.on[L.CheckString(1)] = L.CheckFunction(2); return 0 },
		"session": table(map[string]any{"list_blocks": func(L *lua.LState) int {
			if L.CheckTable(1).Len() != 0 || L.CheckTable(1).RawGetString("session_id") != lua.LNil {
				t.Error("list_blocks names a session")
			}
			L.Push(toLua(L, map[string]any{"blocks": []any{
				map[string]any{"block_id": "block:other", "owner": "client:cli"},
				map[string]any{"block_id": "block:strip", "owner": h.owner}}}))
			return 1
		}}),
		"block_type": func(L *lua.LState) int {
			h.block = table(map[string]any{"keys": L.NewTable(), "on": L.NewTable(), "methods": L.NewTable()})
			L.Push(h.block)
			return 1
		},
	}))
	L.GetGlobal("package").(*lua.LTable).RawSetString("path", lua.LString(filepath.Join("..", "..", "rex", "?.lua")))
	if err := L.DoFile(filepath.Join("..", "..", "rex", file)); err != nil {
		t.Fatal(err)
	}
	h.self = table(map[string]any{
		"id": lua.LString("block:strip"), "state": L.NewTable(), "cache": L.NewTable(),
		"redraw": nothing, "every": func(L *lua.LState) int { h.tick = L.Get(3); return 0 },
		"after": func(L *lua.LState) int { L.Push(L.Get(3)); L.Call(0, 0); return 0 },
		"input": func(L *lua.LState) int { h.asked++; L.Push(lua.LString(h.typed)); return 1 },
	})
	h.call(h.block.RawGetString("create"))
	return h
}

func (h *stripHost) call(fn lua.LValue, args ...lua.LValue) {
	h.t.Helper()
	if err := h.L.CallByParam(lua.P{Fn: fn, Protect: true}, append([]lua.LValue{h.self}, args...)...); err != nil {
		h.t.Fatal(err)
	}
}

// run answers what the login shell is asked to run.
func (h *stripHost) run(argv []string, env map[string]string) (stdout, stderr string) {
	if len(argv) != 3 || argv[0] != "/bin/login-shell" || argv[1] != "-lc" {
		h.t.Errorf("rex.exec ran %q", argv)
	}
	if strings.HasPrefix(argv[2], `"$FOREMAN_BIN"`) && h.fails != "" {
		return "", h.fails
	}
	if strings.Contains(argv[2], " dispatch --notify") {
		h.ran = append(h.ran, os.Expand(strings.ReplaceAll(strings.TrimPrefix(argv[2], `"$FOREMAN_BIN" `), `"`, ""), func(k string) string { return env[k] }))
		return "✓ dispatched\n", ""
	}
	if strings.HasPrefix(argv[2], `printf %s "$TEXT" > "$JOB.md" && rex split --wait -b "$REX_BLOCK" -- `) {
		h.ran = append(h.ran, "edit "+env["TEXT"]+" beside "+env["REX_BLOCK"])
		if h.editor == "" {
			return "", "Error: exit status 1\n"
		}
		return h.editor, ""
	}
	switch argv[2] {
	case `"$FOREMAN_BIN" tickets --json --upkeep -- "$PROJECT"`:
		h.loads++
		h.ran = append(h.ran, "tickets "+env["PROJECT"])
		return h.board, h.notes
	case `"$FOREMAN_BIN" tickets --json --upkeep`, `"$FOREMAN_BIN" prs --json`:
		if strings.Contains(h.board, strings.Fields(argv[2])[1]) {
			h.loads++
			return h.board, h.notes
		}
		return `{"tickets":[],"prs":[]}`, ""
	case `"$FOREMAN_BIN" today --json`:
		return h.today, ""
	case `"$FOREMAN_BIN" stats --json --days "$DAYS" --by "$BY"`:
		return strings.NewReplacer("DAYS", env["DAYS"], "BY", env["BY"]).Replace(h.stats), ""
	case `"$FOREMAN_BIN" log --dispatch "$RUN" "$KEY"`:
		return "## Timeline\n\n- run " + env["RUN"] + " of " + env["KEY"] + "\n", ""
	case `"$FOREMAN_BIN" status --json "$KEY"`:
		return `{"choices":[{"id":"21","name":"In Progress"},{"id":"101","name":"In Review","note":"via Send to review"}]}`, ""
	case `"$FOREMAN_BIN" assign --json --find "$FIND" "$KEY"`:
		return `{"choices":[{"id":"acc-me","name":"Me Myself","note":"me"},{"id":"","name":"unassigned"},{"id":"acc-` + env["FIND"] + `","name":"Ana ` + env["FIND"] + `"}]}`, ""
	case `"$FOREMAN_BIN" status --json "$KEY" "$TO"`:
		h.ran = append(h.ran, "status "+env["KEY"]+" "+env["TO"])
		return `{"said":"✓ FLD-1 is In Review","ticket":{"key":"FLD-1","title":"Trim the syncs","status":"In Review","assignee":"Ana","mine":true}}`, ""
	case `"$FOREMAN_BIN" assign --json --find "$FIND" "$KEY" "$TO"`:
		h.ran = append(h.ran, strings.TrimSpace("assign "+env["KEY"]+" "+env["TO"]+" "+env["FIND"]))
		return `{"said":"✓ assigned"}`, ""
	case `"$FOREMAN_BIN" cleanup --json`:
		return `{"candidates":[{"key":"FLD-7","dir":"~/w/7","notes":["done"],"picked":true},{"key":"FLD-8","dir":"~/w/8","notes":["merged","uncommitted changes"],"picked":false}]}`, ""
	case `"$FOREMAN_BIN" cleanup "$KEY_1"`, `"$FOREMAN_BIN" cleanup "$KEY_1" "$KEY_2"`:
		h.ran = append(h.ran, strings.TrimSpace("cleanup "+env["KEY_1"]+" "+env["KEY_2"]))
		return "✓ FLD-7  ~/w/7  done\nRemoved 1 worktrees, forgot 0 dispatches without one\n", ""
	case `"$FOREMAN_BIN" diff --beside "$KEY"`, `"$FOREMAN_BIN" evidence "$KEY"`:
		h.ran = append(h.ran, strings.Fields(argv[2])[1]+" "+env["KEY"]+" beside "+env["REX_BLOCK"])
		return "✓ Opened it\n", ""
	case `"$FOREMAN_BIN" codiff "$KEY"`:
		h.ran = append(h.ran, "codiff "+env["KEY"])
		return "session:" + env["KEY"] + "\n", ""
	case `"$FOREMAN_BIN" tell merge-base "$KEY"`, `"$FOREMAN_BIN" tell threads "$KEY"`:
		h.ran = append(h.ran, strings.Join(strings.Fields(argv[2])[1:3], " ")+" "+env["KEY"])
		if h.nobody {
			return "merge it in\n", "no agent is on the branch"
		}
		return "✓ Told FLD-1\n", ""
	case `"$FOREMAN_BIN" next --step "$STEP" "$KEY"`:
		h.ran = append(h.ran, "next "+env["STEP"]+" "+env["KEY"])
		if h.nobody {
			return "merge it in\n", "no agent is on the branch"
		}
		return "✓ Told FLD-1\n", ""
	case `"$FOREMAN_BIN" show "$KEY"`:
		h.loads++
		return "# " + env["KEY"] + ": title\n\nWhat " + env["KEY"] + " says\n", ""
	case `"$FOREMAN_BIN" repos --json`:
		return `{"repos":[{"name":"foreman","path":"/p/foreman","agent":"Claude"},{"name":"app","path":"/w/app","agent":"Claude (auto)"}],
			"agents":[{"label":"Claude","note":""},{"label":"Claude (auto)","note":""}],"noRepoAgent":"Claude","projects":{"FLD":"/w/app"}}`, ""
	case `"$FOREMAN_BIN" agents --json --prs --upkeep`, `"$FOREMAN_BIN" agents --json --last-prs --upkeep`:
		b, _ := json.Marshal(append(append([]map[string]any{}, h.agents...), h.prs...))
		return string(b), ""
	case `"$FOREMAN_BIN" report "$KEY"`:
		return "# Report of " + env["KEY"] + "\n\nBody\n", ""
	case `gh pr view "$URL"`:
		return "title: the PR at " + env["URL"] + "\n", ""
	case `"$FOREMAN_BIN" page "$WHAT"`:
		h.ran = append(h.ran, "page "+env["WHAT"]+" beside "+env["REX_BLOCK"])
	case `"$FOREMAN_BIN" reviewed "$KEY"`, `"$FOREMAN_BIN" reviewed --pr "$KEY"`, `"$FOREMAN_BIN" close "$KEY"`,
		`"$FOREMAN_BIN" close --now "$KEY"`, `"$FOREMAN_BIN" close --drop "$KEY"`:
		h.ran = append(h.ran, strings.NewReplacer(`"$FOREMAN_BIN" `, "", `"$KEY"`, env["KEY"]).Replace(argv[2]))
	case `"$FOREMAN_BIN" resume "$KEY"`:
		h.ran = append(h.ran, "resume "+env["KEY"])
		return "session:new\n", ""
	case `"$FOREMAN_BIN" reply --now "$KEY" "$TEXT"`:
		h.ran = append(h.ran, "reply now "+env["KEY"]+" "+env["TEXT"])
	case `"$FOREMAN_BIN" agents --json`:
		b, _ := json.Marshal(append([]map[string]any{}, h.agents...))
		return string(b), ""
	case `"$FOREMAN_BIN" screen --lines 60 "$KEY"`:
		pane := h.panes[env["KEY"]]
		token := "token" + string(rune('a'+len(pane)%26))
		return pane + "\nseen " + token + ": foreman reply --seen " + token + " " + env["KEY"] + " TEXT answers what this shows\n", ""
	case `"$FOREMAN_BIN" reply --seen "$SEEN" "$KEY" "$TEXT"`:
		h.ran = append(h.ran, "reply "+env["KEY"]+" "+env["TEXT"])
	case `rex send-key -s "$SESSION" -b "$PANE" "$KEY"`:
		h.ran = append(h.ran, "press "+env["SESSION"]+" "+env["PANE"]+" "+env["KEY"])
	case `rex -S "$HOST_LABEL" send-key -s "$SESSION" -b "$PANE" "$KEY"`:
		h.ran = append(h.ran, "press on "+env["HOST_LABEL"]+" "+env["SESSION"]+" "+env["PANE"]+" "+env["KEY"])
	default:
		h.t.Errorf("ran %s", argv[2])
	}
	return "", ""
}

// draw is the strip as it stands, a line a row.
func (h *stripHost) draw() string {
	h.t.Helper()
	lines := make([]string, h.h)
	frame := h.L.NewTable()
	frame.RawSetString("width", lua.LNumber(h.w))
	frame.RawSetString("height", lua.LNumber(h.h))
	frame.RawSetString("print", h.L.NewFunction(func(L *lua.LState) int {
		var text strings.Builder
		for n := 4; n <= L.GetTop(); n++ {
			text.WriteString(L.Get(n).String())
		}
		y, from := L.CheckInt(3)-1, L.CheckInt(2)-1
		line := []rune(lines[y])
		for len(line) < from {
			line = append(line, ' ')
		}
		put := append(line[:from:from], []rune(text.String())...)
		lines[y] = string(append(put, line[min(len(put), len(line)):]...))
		return 0
	}))
	h.call(h.block.RawGetString("draw"), frame)
	return strings.Join(lines, "\n")
}

// key presses key on the strip as drawn, and draws it again.
func (h *stripHost) key(key string) string {
	h.t.Helper()
	h.draw()
	fn := h.block.RawGetString("keys").(*lua.LTable).RawGetString(key)
	if fn == lua.LNil {
		h.t.Fatalf("no key %s", key)
	}
	h.call(fn)
	return h.draw()
}

// hears has Rex send the event, from any session.
func (h *stripHost) hears(event string) {
	h.t.Helper()
	fn, ok := h.on[event]
	if !ok {
		h.t.Fatalf("nothing listens to %s", event)
	}
	if err := h.L.CallByParam(lua.P{Fn: fn, Protect: true}, h.L.NewTable()); err != nil {
		h.t.Fatal(err)
	}
}

func stripAgent(key, waitsFor, session string) map[string]any {
	return map[string]any{"key": key, "group": "needs you", "state": "blocked", "waitsFor": waitsFor, "title": "Title of " + key,
		"session": session, "pane": "block:" + key}
}

// loaded is a strip whose panes were read after they were set.
func (h *stripHost) loaded() *stripHost {
	h.t.Helper()
	h.key("ctrl+r")
	return h
}

func wantHas(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}

// It lists the needs you group alone, with what the selected agent's prompt asks from its rule down.
func TestStripLists(t *testing.T) {
	h := newStripHost(t, stripAgent("FLD-1", "permission", "session:1"), stripAgent("FLD-2", "question", "session:2"),
		map[string]any{"key": "FLD-3", "group": "working", "state": "working"})
	h.panes["FLD-1"], h.panes["FLD-2"] = stripPrompt, "Which database?\n"
	got := h.loaded().draw()
	wantHas(t, got, "2 agents need you", "FLD-1  waits on a prompt", "FLD-2  asks a question", "git push origin HEAD", "2. No", "y yes  n no")
	for _, not := range []string{"FLD-3", "I'll push it now", "──", "╌╌"} {
		if strings.Contains(got, not) {
			t.Errorf("%q is in:\n%s", not, got)
		}
	}
	wantHas(t, h.key("j"), "Which database?", "r reply")
	h.agents = nil
	wantHas(t, h.key("ctrl+r"), "No agent needs you")
}

// y is enter and n is esc in the agent's pane, on its own host's server.
func TestStripAnswersPrompt(t *testing.T) {
	for _, tc := range []struct{ key, session, want string }{
		{"y", "session:1", "press session:1 block:FLD-1 enter"},
		{"n", "session:1", "press session:1 block:FLD-1 escape"},
		{"y", "vps/session:1", "press on vps session:1 block:FLD-1 enter"},
	} {
		h := newStripHost(t, stripAgent("FLD-1", "", tc.session))
		h.panes["FLD-1"] = stripPrompt
		got := h.loaded().key(tc.key)
		if len(h.ran) != 1 || h.ran[0] != tc.want {
			t.Errorf("%s on %s ran %q, want %q", tc.key, tc.session, h.ran, tc.want)
		}
		wantHas(t, got, "Pressed ")
	}
}

// Nothing is pressed when the pane changed since it was drawn, when the prompt isn't all on the
// strip, or on a question.
func TestStripPressesNothing(t *testing.T) {
	h := newStripHost(t, stripAgent("FLD-1", "permission", "session:1"))
	h.panes["FLD-1"] = stripPrompt
	h.loaded()
	h.panes["FLD-1"] = stripPrompt + "another prompt"
	wantHas(t, h.key("y"), "changed, so nothing was pressed")

	// Five lines of prompt under a heading, a row and the last line: eight rows hold it, seven don't.
	h = newStripHost(t, stripAgent("FLD-1", "permission", "session:1"), stripAgent("FLD-2", "permission", "session:2"))
	h.panes["FLD-1"] = stripPrompt
	h.loaded().h = 7
	wantHas(t, h.key("y"), "doesn't fit")
	if len(h.ran) != 0 {
		t.Errorf("ran %q", h.ran)
	}
	h.h = 8
	if h.key("y"); len(h.ran) != 1 {
		t.Errorf("a prompt that just fits: ran %q", h.ran)
	}

	// A command wider than the strip is wrapped, and its lines count.
	h = newStripHost(t, stripAgent("FLD-1", "permission", "session:1"))
	h.panes["FLD-1"] = strings.Replace(stripPrompt, "origin HEAD", "origin HEAD "+strings.Repeat("x", 80)+" && rm -rf build", 1)
	h.loaded().h = 8
	wantHas(t, h.key("y"), "doesn't fit")

	h2 := newStripHost(t, stripAgent("FLD-1", "question", "session:1"))
	wantHas(t, h2.loaded().key("y"), "asks a question: r replies")
	if len(h.ran)+len(h2.ran) != 0 {
		t.Errorf("ran %q %q", h.ran, h2.ran)
	}
}

// r answers a question, as typed, and asks for nothing on a prompt, whose menu would take the text.
func TestStripReplies(t *testing.T) {
	h := newStripHost(t, stripAgent("FLD-1", "question", "session:1"))
	h.typed = `the "staging" $HOME one`
	h.panes["FLD-1"] = "Which database?\n"
	wantHas(t, h.loaded().key("r"), "Sent to FLD-1")
	if len(h.ran) != 1 || h.ran[0] != "reply FLD-1 "+h.typed {
		t.Errorf("ran %q", h.ran)
	}
	h = newStripHost(t, stripAgent("FLD-1", "permission", "session:1"))
	h.panes["FLD-1"] = stripPrompt
	wantHas(t, h.loaded().key("r"), "y or n answers it")
	if h.asked != 0 || len(h.ran) != 0 {
		t.Errorf("asked %d times, ran %q", h.asked, h.ran)
	}
}

// Another session's event has it read at its next tick, a second after the last read at the soonest;
// with none it reads every five.
func TestStripHears(t *testing.T) {
	h := newStripHost(t)
	h.agents = []map[string]any{stripAgent("FLD-1", "question", "session:1")}
	reads := func(at float64) bool {
		h.now = at
		h.call(h.tick)
		return strings.Contains(h.draw(), "FLD-1")
	}
	if reads(2) {
		t.Fatal("it read with nothing heard")
	}
	h.hears("terminal.program_status_changed")
	if reads(0.5) {
		t.Error("it read within a second of the last")
	}
	if !reads(1) {
		t.Error("it didn't read what it heard")
	}
	h.agents = nil
	if !reads(5.9) || reads(6) {
		t.Error("with nothing heard it should read five seconds after the last")
	}
}

// enter shows the agent's session in the app the strip is typed in; one on another host is the queue's.
func TestStripGoes(t *testing.T) {
	h := newStripHost(t, stripAgent("FLD-1", "question", "session:1"))
	h.loaded().key("enter")
	if want := "client.perform client:app session.select session:1"; len(h.calls) != 1 || h.calls[0] != want {
		t.Errorf("called %q, want %q", h.calls, want)
	}
	h = newStripHost(t, stripAgent("FLD-1", "question", "vps/session:1"))
	wantHas(t, h.loaded().key("enter"), "another host")
	if len(h.calls) != 0 {
		t.Errorf("called %q", h.calls)
	}
	h = newStripHost(t, stripAgent("FLD-1", "question", "session:1"))
	h.owner = "client:00000000-0000-0000-0000-000000000000"
	wantHas(t, h.loaded().key("enter"), "no Rex app")
	if len(h.calls) != 0 {
		t.Errorf("called %q", h.calls)
	}
}
