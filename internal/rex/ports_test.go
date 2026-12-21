package rex_test

import (
	"encoding/json"
	"slices"
	"testing"

	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
)

// A pane's ports come with the listing, and a session's are every pane's, one entry a port number.
func TestSessionPorts(t *testing.T) {
	// A Lua table with no entries is {}, for a pane's ports too.
	out := `[{"id":"s1","label":"fld-1","panes":[
		{"id":"b1","label":"shell","placed":true,"records":{},"ports":[
			{"port":5173,"address":"::1","process":"vite"},{"port":5173,"address":"127.0.0.1","process":"vite"}]},
		{"id":"b2","label":"shell","placed":true,"records":{},"ports":[
			{"port":3000,"address":"192.168.1.20","process":"node"},{"port":8080,"address":"0.0.0.0","process":""},
			{"port":9000,"address":"fd00::1","process":"python3"}]},
		{"id":"b3","label":"shell","placed":true,"records":{},"ports":{}},
		{"id":"b4","label":"shell","placed":true,"records":{}},
		{"id":"b5","label":"claude","placed":true,"records":{},"ports":[
			{"port":63886,"address":"127.0.0.1","process":"claude"}]}]}]`
	sessions, err := rex.DecodeSessions(out)
	if err != nil || len(sessions) != 1 || len(sessions[0].Panes) != 5 {
		t.Fatalf("decodeSessions = %+v, %v", sessions, err)
	}
	if p := sessions[0].Panes; len(p[0].Ports) != 2 || len(p[2].Ports) != 0 || len(p[3].Ports) != 0 {
		t.Fatalf("panes' ports = %+v", p)
	}
	var urls []string
	for _, p := range rex.ResolveAgents(sessions, nil)[0].Ports {
		urls = append(urls, p.Url())
	}
	// Claude Code's own port is no server to open.
	want := []string{"http://192.168.1.20:3000", "http://localhost:5173", "http://localhost:8080", "http://[fd00::1]:9000"}
	if !slices.Equal(urls, want) {
		t.Errorf("urls = %v; want %v", urls, want)
	}
	// The socket localhost reaches stands for the port, whichever pane lists it first.
	got := rex.SessionPorts([]rex.Pane{
		{Ports: []rex.Port{{Port: 3000, Addr: "192.168.1.20"}}},
		{Ports: []rex.Port{{Port: 3000, Addr: "127.0.0.1"}}},
	})
	if len(got) != 1 || got[0].Url() != "http://localhost:3000" {
		t.Errorf("one port on two addresses = %+v", got)
	}
}

// A pane's ports follow Rex's events, with no listing.
func TestPictureAppliesPorts(t *testing.T) {
	p := &rex.Picture{}
	p.Set([]rex.Session{{ID: "s1", Panes: []rex.Pane{rextest.Pane("b1", true)}}}, true)
	const vite = `[{"port":5173,"address":"127.0.0.1","process":"vite"}]`
	for _, tc := range []struct {
		name, block, ports string
		changed            bool
		want               int
	}{
		{"a server starts", "b1", vite, true, 1},
		{"the same list again", "b1", vite, false, 1},
		{"a pane it hasn't seen", "b9", vite, false, 1},
		{"the server stops", "b1", "{}", true, 0},
	} {
		changed, resync := p.Apply(rex.Event{Type: "ports", Session: "s1", Block: tc.block, Ports: json.RawMessage(tc.ports)})
		s, _ := p.Snapshot()
		if got := len(rex.ResolveAgents(s, nil)[0].Ports); changed != tc.changed || resync || got != tc.want {
			t.Errorf("%s: changed %t, resync %t, %d ports; want %t, false, %d", tc.name, changed, resync, got, tc.changed, tc.want)
		}
	}
}
