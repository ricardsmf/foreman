package ui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/platform"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// An agent's row and detail say what its session listens on, and p opens it, one port a press:
// outside Rex, in the system browser.
func TestQueueOpensPorts(t *testing.T) {
	testkit.TempState(t)
	t.Setenv("REX_BLOCK", "")
	var opened []string
	oldOpen := platform.OpenURL
	platform.OpenURL = func(u string) { opened = append(opened, u) }
	t.Cleanup(func() { platform.OpenURL = oldOpen })
	q := &Queue{Details: map[string][]string{}, width: 100, height: 30,
		State: state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}, "FLD-2": {Dir: "/w/1", Session: "s2"}}},
		sessions: []rex.Session{
			{ID: "s1", Label: "fld-1", State: "idle", Ports: []rex.Port{{Port: 3000, Addr: "127.0.0.1", Proc: "node"}, {Port: 5173, Addr: "::1", Proc: "vite"}}},
			{ID: "s2", Label: "fld-2", State: "idle"},
		}}
	q.rebuild()
	if it, ok := q.current(); !ok || it.Key != "FLD-1" {
		t.Fatalf("the first row = %+v", it)
	}
	if rows := strings.Join(q.render(98, 29), "\n"); !strings.Contains(rows, ":3000 +1") {
		t.Errorf("the row lacks its ports:\n%s", rows)
	}
	if keys := q.Keys(); !strings.Contains(keys, "p open :3000") {
		t.Errorf("the keys lack p: %q", keys)
	}
	q.reading = readAll
	if text := strings.Join(q.Reader(98, 29), "\n"); !strings.Contains(text, "http://localhost:3000 (node) · http://localhost:5173 (vite)") {
		t.Errorf("the whole text lacks the ports:\n%s", text)
	}
	q.reading = 0
	p := func() {
		if cmd := q.input(tea.KeyPressMsg{Code: 'p', Text: "p"}); cmd != nil {
			cmd()
		}
	}
	p()
	if !strings.Contains(q.status, "p again opens :5173") {
		t.Errorf("status after the first p: %q", q.status)
	}
	p()
	p()
	if want := []string{"http://localhost:3000", "http://localhost:5173", "http://localhost:3000"}; !slices.Equal(opened, want) {
		t.Errorf("opened %v; want %v", opened, want)
	}

	q.input(tea.KeyPressMsg{Code: tea.KeyDown})
	p()
	if it, _ := q.current(); it.Key != "FLD-2" || len(opened) != 3 || !strings.Contains(q.status, "listens on a port") {
		t.Errorf("an agent with no port: on %s, opened %v, status %q", it.Key, opened, q.status)
	}
	q.reading = readAll
	if text := strings.Join(q.Reader(98, 29), "\n"); strings.Contains(text, "Listening") || strings.Contains(q.Keys(), "p open") {
		t.Errorf("its detail names a port:\n%s\nkeys %q", text, q.Keys())
	}
}

// A prompt stays at the top of a blocked agent's detail, over its ports.
func TestQueuePortsUnderAPrompt(t *testing.T) {
	testkit.TempState(t)
	t.Setenv("REX_BLOCK", "")
	q := &Queue{Details: map[string][]string{}, width: 100, height: 30,
		State:    state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}}},
		sessions: []rex.Session{{ID: "s1", Label: "fld-1", State: "blocked", Ports: []rex.Port{{Port: 5173, Addr: "::1"}}}}}
	q.rebuild()
	it, _ := q.current()
	q.Details[detailKey(it)] = []string{"Do you want to proceed?"}
	q.reading = readAll
	rows := strings.Join(q.Reader(98, 29), "\n")
	asks, listens := strings.Index(rows, "Do you want to proceed?"), strings.Index(rows, "http://localhost:5173")
	if asks < 0 || listens < asks {
		t.Errorf("prompt at %d, ports at %d:\n%s", asks, listens, rows)
	}
}
