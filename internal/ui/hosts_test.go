package ui

import (
	"errors"
	"strings"
	"testing"

	"foreman/internal/dispatch"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// A host that stops answering keeps its sessions, so its agents don't read as closed, and its
// agent isn't resumed a second time.
func TestUnreachableHostKeepsItsAgents(t *testing.T) {
	testkit.TempState(t)
	t.Cleanup(rextest.ForgetHostListings)
	s := []rex.Session{{ID: "vps/s1", Label: "task-tool-1-x"}}
	rex.HostListed("vps", s, nil)
	if got := rex.HostListed("vps", nil, errors.New("timeout")); len(got) != 1 || !rex.Unreachable("vps") {
		t.Fatalf("listed %v, unreachable %t", got, rex.Unreachable("vps"))
	}
	st := state.State{Dispatched: map[string]state.Dispatched{"task:tool-1": {Host: "vps", Dir: "/home/u/tool-task-1"}}}
	if _, err := dispatch.Resume(st, "task:tool-1", "x", "/home/u/tool-task-1", ""); err == nil || !strings.Contains(err.Error(), "vps") {
		t.Errorf("resumed on an unreachable host: %v", err)
	}
	rex.HostListed("vps", s, nil)
	if rex.Unreachable("vps") {
		t.Error("still unreachable after it answered")
	}
}
