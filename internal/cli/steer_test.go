package cli

import (
	"io"
	"slices"
	"strings"
	"testing"

	"foreman/internal/github"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

func steered(t *testing.T, agent string) *rextest.Fake {
	t.Helper()
	var open []rex.Session
	if agent != "" {
		open = append(open, rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: agent})}})
	}
	f := rextest.Use(t, open...)
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", t.TempDir())
	if _, err := state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) { d.Session = "s1" })
		s.Panes["s1"] = "block:1"
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

// Marked reviewed, a report no longer waits on me, and a second mark has nothing to mark.
func TestReviewed(t *testing.T) {
	steered(t, "done")
	if _, it, err := lookup("FLD-1"); err != nil || !it.Pending() {
		t.Fatalf("before: %+v, %v", it, err)
	}
	if err := RunReviewed([]string{"fld-1"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, it, _ := lookup("FLD-1"); it.Pending() {
		t.Error("it still waits on me")
	}
	if err := RunReviewed([]string{"FLD-1"}, io.Discard); err == nil {
		t.Error("marked twice")
	}
}

func TestReviewedPr(t *testing.T) {
	steered(t, "")
	old := openPrs
	t.Cleanup(func() { openPrs = old })
	openPrs = func() ([]github.Pr, bool, error) {
		return []github.Pr{{Key: "app#7", Mine: true, Review: "changes"}}, false, nil
	}
	if err := RunReviewed([]string{"--pr", "app#7"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if s := state.Load(); s.Dismissed["pr:app#7"] == "" || s.Dismissed["app#7"] != "" {
		t.Errorf("dismissed %v", s.Dismissed)
	}
	if err := RunReviewed([]string{"--pr", "app#8"}, io.Discard); err == nil {
		t.Error("marked a PR that isn't open")
	}
}

// close ends an open session, a working one's only with --now, and --drop is for a closed one alone.
func TestClose(t *testing.T) {
	for _, tc := range []struct {
		agent  string
		argv   []string
		calls  []string
		err    string
		hidden bool
	}{
		{"done", []string{"FLD-1"}, []string{"kill s1"}, "", false},
		{"working", []string{"FLD-1"}, nil, "still working", false},
		{"working", []string{"--now", "FLD-1"}, []string{"kill s1"}, "", false},
		{"done", []string{"--drop", "FLD-1"}, nil, "session is open", false},
		{"", []string{"FLD-1"}, nil, "session is closed", false},
		{"", []string{"--drop", "FLD-1"}, nil, "", true},
	} {
		f := steered(t, tc.agent)
		err := RunClose(tc.argv, io.Discard)
		if (err == nil) != (tc.err == "") || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%q close %v: %v, want %q", tc.agent, tc.argv, err, tc.err)
		}
		if !slices.Equal(f.Calls, tc.calls) || state.Load().Dispatched["FLD-1"].Hidden != tc.hidden {
			t.Errorf("%q close %v: calls %v, hidden %t", tc.agent, tc.argv, f.Calls, state.Load().Dispatched["FLD-1"].Hidden)
		}
	}
}

func TestResume(t *testing.T) {
	steered(t, "idle")
	if err := RunResume([]string{"FLD-1"}, io.Discard); err == nil || !strings.Contains(err.Error(), "open") {
		t.Errorf("an open session: %v", err)
	}
	f := steered(t, "")
	var out strings.Builder
	if err := RunResume([]string{"FLD-1"}, &out); err != nil {
		t.Fatal(err)
	}
	if id := strings.TrimSpace(out.String()); id == "" || state.Load().Dispatched["FLD-1"].Session != id || len(f.Calls) == 0 {
		t.Errorf("printed %q, recorded %q, calls %v", id, state.Load().Dispatched["FLD-1"].Session, f.Calls)
	}
}
