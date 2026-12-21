package rex_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// An agent is its own pane: what a program split beside it reports isn't the agent's state.
func TestAgentStateIsItsPanes(t *testing.T) {
	s := rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{
		rextest.Pane("block:1", true, rex.Record{State: "working", Msg: "Running the tests"}),
		rextest.Pane("block:2", true, rex.Record{State: "blocked", Kind: "permission", Msg: "a fork asks"}),
	}}
	got := rex.ResolveAgents([]rex.Session{s}, map[string]string{"s1": "block:1"})[0]
	if got.State != "working" || got.Block != "block:1" || got.Msg != "Running the tests" || got.Kind != "" {
		t.Errorf("recorded pane: got %s %q on %s (kind %q); want working on block:1", got.State, got.Msg, got.Block, got.Kind)
	}
	// Recorded on the fork instead, it is the fork that speaks.
	got = rex.ResolveAgents([]rex.Session{s}, map[string]string{"s1": "block:2"})[0]
	if got.State != "blocked" || got.Kind != "permission" || got.Block != "block:2" {
		t.Errorf("fork recorded: got %s/%s on %s", got.State, got.Kind, got.Block)
	}
}

func TestAgentPaneWithoutARecord(t *testing.T) {
	for _, tc := range []struct {
		name     string
		panes    []rex.Pane
		recorded string
		want     string
		state    string
	}{
		{"the oldest pane that reports", []rex.Pane{
			rextest.Pane("block:3", true, rex.Record{State: "blocked"}),
			rextest.Pane("block:1", true),
			rextest.Pane("block:2", true, rex.Record{State: "idle"}),
		}, "", "block:2", "idle"},
		{"the oldest pane when none reports", []rex.Pane{rextest.Pane("block:2", true), rextest.Pane("block:1", true)}, "", "block:1", "open"},
		{"a detached pane isn't it", []rex.Pane{rextest.Pane("block:1", false, rex.Record{State: "done"}), rextest.Pane("block:2", true)}, "", "block:2", "open"},
		{"a recorded pane that closed", []rex.Pane{rextest.Pane("block:2", true, rex.Record{State: "done"})}, "block:1", "block:2", "done"},
		{"a worker's record counts with its program's", []rex.Pane{
			rextest.Pane("block:1", true, rex.Record{State: "idle"}, rex.Record{ID: "build", State: "blocked", Kind: "question"}),
		}, "block:1", "block:1", "blocked"},
	} {
		s := rex.ResolveAgents([]rex.Session{{ID: "s", Panes: tc.panes}}, map[string]string{"s": tc.recorded})[0]
		if s.Block != tc.want || s.State != tc.state {
			t.Errorf("%s: got %s on %s; want %s on %s", tc.name, s.State, s.Block, tc.state, tc.want)
		}
	}
	// No pane at all: the session is open and says nothing.
	if s := rex.ResolveAgents([]rex.Session{{ID: "s", Panes: []rex.Pane{rextest.Pane("block:1", false)}}}, nil)[0]; s.State != "open" || s.Block != "" {
		t.Errorf("no placed pane: got %s on %q", s.State, s.Block)
	}
}

func TestDecodeSessions(t *testing.T) {
	// A Lua table with no entries is {}, for the panes and for a pane's records alike.
	out := `[{"id":"s1","label":"fld-1","panes":[
		{"id":"b1","label":"shell","placed":true,"records":[{"id":"","state":"blocked","kind":"question","msg":"Which one?","at":"2026-11-12T18:16:30.386655Z"}]},
		{"id":"b2","label":"shell","placed":false,"records":{},"ports":{}}]},
		{"id":"s2","label":"empty","panes":{}}]`
	sessions, err := rex.DecodeSessions(out)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("decodeSessions = %v, %v", sessions, err)
	}
	p := sessions[0].Panes
	if len(p) != 2 || !p[0].Placed || p[1].Placed || len(p[1].Records) != 0 || len(p[1].Ports) != 0 {
		t.Fatalf("panes = %+v", p)
	}
	if r := p[0].Records[0]; r.State != "blocked" || r.Kind != "question" || r.Msg != "Which one?" || r.At.IsZero() {
		t.Errorf("record = %+v", r)
	}
	if len(sessions[1].Panes) != 0 {
		t.Errorf("empty session's panes = %+v", sessions[1].Panes)
	}
	if sessions, err := rex.DecodeSessions("{}"); err != nil || sessions != nil {
		t.Errorf("no sessions: got %v, %v", sessions, err)
	}
}

func TestPictureApply(t *testing.T) {
	at := time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC)
	p := &rex.Picture{}
	p.Set([]rex.Session{{ID: "s1", Label: "fld-1", Panes: []rex.Pane{rextest.Pane("b1", true, rex.Record{State: "working", Msg: "one", At: at})}}}, true)
	status := func(state, msg string, when time.Time) rex.Event {
		return rex.Event{Type: "status", Session: "s1", Block: "b1", WireRecord: rex.WireRecord{State: state, Msg: msg, At: when.Format(time.RFC3339Nano)}}
	}
	state := func() string {
		s, _ := p.Snapshot()
		if len(s) == 0 {
			return "none"
		}
		return rex.ResolveAgents(s, nil)[0].State + " " + rex.ResolveAgents(s, nil)[0].Msg
	}
	for _, tc := range []struct {
		name            string
		ev              rex.Event
		changed, resync bool
		want            string
	}{
		{"a new message", status("working", "two", at.Add(time.Second)), true, false, "working two"},
		{"the same again", status("working", "two", at.Add(2*time.Second)), false, false, "working two"},
		{"one from before the listing", status("idle", "", at.Add(-time.Minute)), false, false, "working two"},
		{"blocked", rex.Event{Type: "status", Session: "s1", Block: "b1", WireRecord: rex.WireRecord{State: "blocked", Kind: "permission"}}, true, false, "blocked "},
		{"a worker's record", rex.Event{Type: "status", Session: "s1", Block: "b1", WireRecord: rex.WireRecord{ID: "job", State: "error"}}, true, false, "blocked "},
		{"its program's record removed", rex.Event{Type: "removed", Session: "s1", Block: "b1", IDs: json.RawMessage(`[""]`)}, true, false, "error "},
		{"nothing removed", rex.Event{Type: "removed", Session: "s1", Block: "b1", IDs: json.RawMessage(`{}`)}, false, false, "error "},
		{"a pane it hasn't seen", rex.Event{Type: "status", Session: "s1", Block: "b9", WireRecord: rex.WireRecord{State: "idle"}}, false, true, "error "},
		{"a session it hasn't seen", rex.Event{Type: "status", Session: "s9", Block: "b1", WireRecord: rex.WireRecord{State: "idle"}}, false, true, "error "},
		{"a new session", rex.Event{Type: "sync"}, false, true, "error "},
		{"renamed", rex.Event{Type: "renamed", Session: "s1", Label: "something-else"}, true, false, "error "},
		{"its pane closed", rex.Event{Type: "closed", Session: "s1", Block: "b1"}, true, false, "open "},
		{"closed twice", rex.Event{Type: "closed", Session: "s1", Block: "b1"}, false, false, "open "},
		{"the session gone", rex.Event{Type: "gone", Session: "s1"}, true, false, "none"},
		{"gone twice", rex.Event{Type: "gone", Session: "s1"}, false, false, "none"},
	} {
		changed, resync := p.Apply(tc.ev)
		if changed != tc.changed || resync != tc.resync || state() != tc.want {
			t.Errorf("%s: changed %t, resync %t, %q; want %t, %t, %q", tc.name, changed, resync, state(), tc.changed, tc.resync, tc.want)
		}
	}
}

// A snapshot is the caller's own: resolving it or changing it leaves the picture alone.
func TestPictureSnapshotIsACopy(t *testing.T) {
	p := &rex.Picture{}
	p.Set([]rex.Session{{ID: "s1", Panes: []rex.Pane{rextest.Pane("b1", true, rex.Record{State: "idle"})}}}, true)
	s, _ := p.Snapshot()
	s[0].Panes[0].Records[0].State = "blocked"
	s[0].Panes = nil
	if again, _ := p.Snapshot(); len(again[0].Panes) != 1 || again[0].Panes[0].Records[0].State != "idle" {
		t.Errorf("the picture changed with its snapshot: %+v", again)
	}
}

// While Rex's events arrive, the sessions are read from them: a status report costs no listing.
func TestFollowRexAppliesEvents(t *testing.T) {
	f := rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1", Panes: []rex.Pane{rextest.Pane("b1", true, rex.Record{State: "working"})}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changed := make(chan struct{}, 8)
	go rex.Follow(ctx, func() { changed <- struct{}{} })
	wait := func(what string) {
		t.Helper()
		select {
		case <-changed:
		case <-time.After(5 * time.Second):
			t.Fatalf("no change reported after %s", what)
		}
	}
	state := func() string {
		t.Helper()
		sessions, err := rex.AgentSessions()
		if err != nil || len(sessions) != 1 {
			t.Fatalf("agentSessions = %v, %v", sessions, err)
		}
		return sessions[0].State + "/" + sessions[0].Kind
	}

	f.Stream <- rex.Event{Type: "listening"}
	wait("the stream started")
	if state() != "working/" {
		t.Fatalf("after the first listing: %s", state())
	}
	listed := f.Listed()

	f.Stream <- rex.Event{Type: "status", Session: "s1", Block: "b1", WireRecord: rex.WireRecord{State: "blocked", Kind: "question", Msg: "Which one?"}}
	wait("a status")
	if state() != "blocked/question" {
		t.Errorf("after the status: %s", state())
	}
	if f.Listed() != listed {
		t.Errorf("a status report listed the sessions %d more times", f.Listed()-listed)
	}

	// A new session takes a listing.
	f.Mu.Lock()
	f.Open = append(f.Open, rex.Session{ID: "s2", Label: "fld-2"})
	f.Mu.Unlock()
	f.Stream <- rex.Event{Type: "sync"}
	wait("a new session")
	if sessions, _ := rex.AgentSessions(); len(sessions) != 2 {
		t.Errorf("after a new session: %d sessions", len(sessions))
	}

	// Without the stream the picture can't be trusted: the sessions are listed on each read.
	f.Stream <- rex.Event{Type: "down"}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, live := rex.Following.Load().Snapshot(); !live {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the picture stayed live after the stream ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	listed = f.Listed()
	if _, err := rex.AgentSessions(); err != nil || f.Listed() != listed+1 {
		t.Errorf("with the stream down: %d listings, %v; want one", f.Listed()-listed, err)
	}
}

func TestNewSessionRecordsItsPane(t *testing.T) {
	f := rextest.Use(t, rex.Session{ID: "s-open", Label: "fld-1-x"})
	if _, err := state.Update(func(s *state.State) {
		s.Panes["s-open"] = "block:open"
		s.Panes["s-closed"] = "block:closed"
		// Closed, but still a dispatch's session: its pane stays with it.
		s.Dispatched["FLD-7"], s.Panes["s-resumable"] = state.Dispatched{Dir: "/w7", Session: "s-resumable"}, "block:r"
	}); err != nil {
		t.Fatal(err)
	}
	id, name, err := rex.NewSession("", "fld-1-x", "/w", "claude", []string{"claude"})
	if err != nil || name != "fld-1-x-2" || id != "session:fld-1-x-2" {
		t.Fatalf("newSession = %q, %q, %v; want the label's second", id, name, err)
	}
	panes := state.Load().Panes
	if panes[id] != "block:fld-1-x-2" || panes["s-open"] != "block:open" || panes["s-resumable"] != "block:r" {
		t.Errorf("panes = %v; want the new session's and the open one's", panes)
	}
	if _, kept := panes["s-closed"]; kept {
		t.Error("a closed session's pane was kept")
	}
	if !slices.Contains(f.Calls, "new fld-1-x-2") {
		t.Errorf("calls = %v", f.Calls)
	}
}

// A new session goes after the last open one working in the same repo, so the sidebar keeps a
// repo's sessions together.
func TestNewSessionJoinsItsRepo(t *testing.T) {
	_, wt1 := testkit.GitCheckout(t, "app", "app-fld-1")
	_, wt3 := testkit.GitCheckout(t, "app", "app-fld-3")
	f := rextest.Use(t,
		rex.Session{ID: "s1", Label: "fld-1"}, rex.Session{ID: "s2", Label: "other"},
		rex.Session{ID: "s3", Label: "fld-3"}, rex.Session{ID: "s4", Label: "fld-4"})
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"] = state.Dispatched{Dir: wt1, Session: "s1"}
		s.Dispatched["FLD-3"] = state.Dispatched{Dir: wt3, Session: "s3"}
		s.Dispatched["FLD-4"] = state.Dispatched{Dir: "/gone/elsewhere-fld-4", Session: "s4"}
		s.Dispatched["FLD-5"] = state.Dispatched{Dir: wt1, Session: "s-closed"}
	}); err != nil {
		t.Fatal(err)
	}
	_, wt9 := testkit.GitCheckout(t, "app", "app-fld-9")
	id, _, err := rex.NewSession("", "fld-9", wt9, "claude", []string{"claude"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "move " + id + " after s3"; !slices.Contains(f.Calls, want) {
		t.Errorf("calls = %v; want %q", f.Calls, want)
	}
	// Nothing open in its repo: it stays where Rex put it.
	f.Calls = nil
	if _, _, err := rex.NewSession("", "x", t.TempDir(), "claude", []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, "move ") }) {
		t.Errorf("calls = %v; want no move", f.Calls)
	}
}
