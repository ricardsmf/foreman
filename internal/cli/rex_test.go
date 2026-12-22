package cli

import (
	"io"
	"slices"
	"strings"
	"testing"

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

func TestOpenHome(t *testing.T) {
	f := rextest.Use(t, rex.Session{ID: "s9", Label: "other"})
	id, err := openHome("/bin/foreman")
	if err != nil || id != "session:foreman" || len(f.Calls) != 1 {
		t.Fatalf("not running: openHome = %q, %v, calls %v; want it created", id, err, f.Calls)
	}
	// One pane running this foreman, which draws the board and the queue itself.
	for _, want := range []string{"create foreman foreman ", `"flavor":"com.superlogical.terminal.shell"`, `"label":"foreman"`, `"command":["/bin/foreman"]`} {
		if !strings.Contains(f.Calls[0], want) {
			t.Errorf("the session lacks %s: %s", want, f.Calls[0])
		}
	}
	if strings.Contains(f.Calls[0], "split") {
		t.Errorf("the session has a split: %s", f.Calls[0])
	}
	// Where Rex's config declares foreman's block, that.
	f = rextest.Use(t)
	f.Types = []string{homeBlock}
	if _, err := openHome("/bin/foreman"); err != nil || len(f.Calls) != 1 || !strings.Contains(f.Calls[0], `"flavor":"`+homeBlock+`"`) || strings.Contains(f.Calls[0], "/bin/foreman") {
		t.Errorf("with the block: %v, calls %v", err, f.Calls)
	}
	f = rextest.Use(t, rex.Session{ID: "s1", Label: "foreman"})
	if id, err := openHome("/bin/foreman"); err != nil || id != "s1" || len(f.Calls) != 0 {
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
