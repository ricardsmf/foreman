package cli

import (
	"testing"

	lua "github.com/yuin/gopher-lua"

	"foreman/internal/core"
	"foreman/internal/state"
)

// The palette offers no repo after the repos, with the agent a task with no repo starts on, and
// dispatches without --repo.
func TestPaletteTaskWithoutARepo(t *testing.T) {
	h := newRexHost(t)
	paletteRepos(t, h)
	if _, err := state.Update(func(s *state.State) { s.AgentByRepo[""] = core.AgentAuto }); err != nil {
		t.Fatal(err)
	}
	h.answers = []func(*lua.LTable) (lua.LValue, string){
		func(spec *lua.LTable) (lua.LValue, string) {
			got := items(spec)
			if len(got) != 3 || got[2] != "none|No repo|" {
				t.Errorf("repos offered: %q, want No repo last", got)
			}
			return lua.LString("none"), ""
		},
		func(spec *lua.LTable) (lua.LValue, string) {
			if got := items(spec); len(got) == 0 || got[0] != core.AgentAuto+"|"+core.AgentAuto+"|" {
				t.Errorf("agents offered: %q, want %s first", got, core.AgentAuto)
			}
			if title := spec.RawGetString("title").String(); title != "Agent, with no repo" {
				t.Errorf("the agent prompt is titled %q", title)
			}
			return lua.LString(core.AgentClaude), ""
		},
		answer("what is x?"),
	}
	if err := h.do("foreman_task", map[string]string{"block_id": "block:1"}); err != nil {
		t.Fatal(err)
	}
	if len(h.started) != 1 {
		t.Fatalf("started %d commands, want the dispatch", len(h.started))
	}
	got := h.started[0]
	if want := `foreman dispatch --notify --agent "$FOREMAN_AGENT" -- "$FOREMAN_TASK"`; len(got.argv) != 3 || got.argv[2] != want {
		t.Errorf("started %q", got.argv)
	}
	a, err := parseDispatchArgs([]string{"--notify", "--agent", got.env["FOREMAN_AGENT"], "--", got.env["FOREMAN_TASK"]}, nil)
	if err != nil || a.repo != "" || a.text != "what is x?" {
		t.Errorf("foreman dispatch reads %+v, %v", a, err)
	}
}
