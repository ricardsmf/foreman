package cli

import (
	"io"
	"slices"
	"strings"
	"testing"

	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
)

// A reply goes to the agent's pane, not to whichever pane of its session reports a status.
func TestReplyGoesToTheAgentsPane(t *testing.T) {
	f := rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{
		rextest.Pane("block:1", true, rex.Record{State: "idle"}),
		rextest.Pane("block:0", true, rex.Record{State: "working"}), // older, and not the agent's
	}})
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"], s.Panes["s1"] = state.Dispatched{Dir: "/w", Session: "s1"}, "block:1"
	}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := RunReply([]string{"FLD-1", "carry on"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if want := []string{"submit s1 block:1 carry on"}; !slices.Equal(f.Calls, want) {
		t.Errorf("calls = %v; want %v", f.Calls, want)
	}
}

// A reply is typed only at an agent that is at rest, and with --seen only at the screen it answers:
// the text would else land in a turn, or pick a choice of a prompt nobody read.
func TestReplyChecksTheAgentFirst(t *testing.T) {
	seen := queue.SeenToken("blocked", "screen of block:1")
	for _, tc := range []struct {
		name, state string
		flags       []string
		refused     string // what the refusal says, or nothing when it is sent
	}{
		{"the screen it saw", "blocked", []string{"--seen", seen}, ""},
		{"another screen", "blocked", []string{"--seen", queue.SeenToken("blocked", "an older screen")}, "its pane changed"},
		{"a working agent", "working", nil, "is working"},
		{"a working agent, now", "working", []string{"--now"}, ""},
	} {
		f := rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: tc.state})}})
		if _, err := state.Update(func(s *state.State) {
			s.Dispatched["FLD-1"], s.Panes["s1"] = state.Dispatched{Dir: "/w", Session: "s1"}, "block:1"
		}); err != nil {
			t.Fatal(err)
		}
		err := RunReply(append(tc.flags, "FLD-1", "1"), strings.NewReader(""), io.Discard)
		sent := slices.Contains(f.Calls, "submit s1 block:1 1")
		if tc.refused == "" && (err != nil || !sent) {
			t.Errorf("%s: %v, calls %q; want it sent", tc.name, err, f.Calls)
		}
		if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused) || sent) {
			t.Errorf("%s: %v, calls %q; want %q and nothing sent", tc.name, err, f.Calls, tc.refused)
		}
	}
}

func TestOpenHome(t *testing.T) {
	f := rextest.Use(t, rex.Session{ID: "s9", Label: "other"})
	if _, err := openHome(); err == nil || len(f.Calls) != 0 {
		t.Errorf("a Rex without foreman's block: %v, calls %v; want an error and no session", err, f.Calls)
	}
	f.Types = []string{homeBlock}
	id, err := openHome()
	if err != nil || id != "session:foreman" || len(f.Calls) != 1 {
		t.Fatalf("not running: openHome = %q, %v, calls %v; want it created", id, err, f.Calls)
	}
	for _, want := range []string{"create foreman foreman ", `"flavor":"` + homeBlock + `"`, `"label":"foreman"`} {
		if !strings.Contains(f.Calls[0], want) {
			t.Errorf("the session lacks %s: %s", want, f.Calls[0])
		}
	}
	f = rextest.Use(t, rex.Session{ID: "s1", Label: "foreman"})
	if id, err := openHome(); err != nil || id != "s1" || len(f.Calls) != 0 {
		t.Errorf("running: openHome = %q, %v, calls %v; want its ID and no call", id, err, f.Calls)
	}
}

func TestOpenPrintsOrShows(t *testing.T) {
	f := rextest.Use(t, rex.Session{ID: "s1", Label: "foreman"})
	var out strings.Builder
	if err := RunOpen([]string{"--print"}, &out); err != nil || out.String() != "s1\n" || len(f.Calls) != 0 {
		t.Errorf("open --print: %q, %v, calls %v; want the ID and no call", out.String(), err, f.Calls)
	}
	if err := RunOpen(nil, &out); err != nil || !slices.Equal(f.Calls, []string{"show s1"}) {
		t.Errorf("open: %v, calls %v; want it shown", err, f.Calls)
	}
	if err := RunOpen([]string{"--nope"}, &out); err == nil {
		t.Error("open --nope: want a usage error")
	}
}

// foreman open SESSION, what a click on a notification runs, shows that session, or foreman's own
// once it is closed.
func TestOpenShowsASession(t *testing.T) {
	f := rextest.Use(t, rex.Session{ID: "s1", Label: "foreman"}, rex.Session{ID: "s2", Label: "fld-1"})
	if err := RunOpen([]string{"s2"}, io.Discard); err != nil || !slices.Equal(f.Calls, []string{"show s2"}) {
		t.Errorf("open s2: %v, calls %v", err, f.Calls)
	}
	f.Calls, f.ShowFails = nil, "gone"
	if err := RunOpen([]string{"gone"}, io.Discard); err != nil || !slices.Equal(f.Calls, []string{"show gone", "show s1"}) {
		t.Errorf("open on a closed session: %v, calls %v; want foreman's shown", err, f.Calls)
	}
}
