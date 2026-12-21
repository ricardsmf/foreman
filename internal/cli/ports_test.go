package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"foreman/internal/core"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

func TestAgentsListPorts(t *testing.T) {
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-2", "/w/app-fld-2")
	_, _ = state.Update(func(s *state.State) { s.Change("FLD-2", func(d *state.Dispatched) { d.Session = "s2" }) })
	s := state.Load()
	items := core.QueueItems(s, []rex.Session{{ID: "s2", Label: "fld-2", State: "idle", Ports: []rex.Port{{Port: 5173, Addr: "::1", Proc: "vite"}}}}, nil)
	it, err := findItem(items, "FLD-2")
	if err != nil {
		t.Fatal(err)
	}
	a := AgentInfoOf(it, s)
	if b, _ := json.Marshal(a.Ports); string(b) != `[{"port":5173,"process":"vite","url":"http://localhost:5173"}]` {
		t.Errorf("ports = %s", b)
	}
	var out strings.Builder
	if err := writeAgents(&out, []agentInfo{a}); err != nil || !strings.Contains(out.String(), "report  http://localhost:5173") {
		t.Errorf("agents output: %q, %v", out.String(), err)
	}
}
