package core

import (
	"errors"
	"testing"
	"time"

	"foreman/internal/github"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// A ticket's or a task's own PR that is no longer open is asked about once it is gone, and how
// it ended is logged once, at the time GitHub gives.
func TestOwnPrEndLoggedOnce(t *testing.T) {
	testkit.TempState(t)
	mergedAt := time.Date(2026, 11, 22, 18, 30, 0, 0, time.UTC)
	asked := 0
	oldEnd := prEnd
	prEnd = func(dir, num string) (string, time.Time, error) {
		asked++
		switch num {
		case "3":
			return "MERGED", mergedAt, nil
		case "4":
			return "OPEN", time.Time{}, nil
		}
		return "", time.Time{}, errors.New("gh: not found")
	}
	t.Cleanup(func() { prEnd = oldEnd })
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"] = state.Dispatched{Dir: "/w/1", ID: "a", Pr: "app#3"}
		s.Dispatched["FLD-2"] = state.Dispatched{Dir: "/w/2", ID: "a", Pr: "app#4"}
		s.Dispatched["FLD-3"] = state.Dispatched{Dir: "/w/3", ID: "a", Pr: "app#5"}
		s.Dispatched["FLD-4"] = state.Dispatched{Dir: "/w/4", ID: "a", Pr: "app#6"}
		s.Dispatched["FLD-5"] = state.Dispatched{Dir: "/w/5", ID: "a"}
	}); err != nil {
		t.Fatal(err)
	}
	open := []github.Pr{{Key: "app#6"}}
	gone := GoneOwnPrs(state.Load(), open)
	if len(gone) != 3 || gone["FLD-4"].Dir != "" || gone["FLD-5"].Dir != "" {
		t.Fatalf("gone: %v; want the three whose PR isn't open", gone)
	}
	NoteOwnPrsEnded(gone)
	NoteOwnPrsEnded(gone)
	merged := testkit.EventsOf(testkit.LoggedEvents(t), "pr-merged")
	if len(merged) != 1 || merged[0]["key"] != "FLD-1" || merged[0]["text"] != "app#3" || merged[0]["dispatch"] != "a" || merged[0]["at"] != "2026-11-22T18:30:00Z" {
		t.Errorf("pr-merged events: %v; want FLD-1's, once, at the merge", merged)
	}
	if n := len(testkit.LoggedEvents(t)); n != 1 {
		t.Errorf("%d events; want none for a PR still open or one GitHub can't find", n)
	}
	s := state.Load()
	if s.Dispatched["FLD-1"].PrEnded != "merged" || s.Dispatched["FLD-2"].PrEnded != "" {
		t.Errorf("recorded ends: %q and %q", s.Dispatched["FLD-1"].PrEnded, s.Dispatched["FLD-2"].PrEnded)
	}
	// Logged, it is asked about no more; the two that couldn't be told are.
	if again := GoneOwnPrs(s, open); len(again) != 2 || again["FLD-1"].Dir != "" {
		t.Errorf("gone after: %v", again)
	}
}

// A dispatched ticket that is done is logged so once, whatever its agent's session shows.
func TestTicketsDoneLogged(t *testing.T) {
	testkit.TempState(t)
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"] = state.Dispatched{Dir: "/w/1", ID: "a"}
		s.Dispatched["FLD-2"] = state.Dispatched{Dir: "/w/2", ID: "a"}
	}); err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{"FLD-1": "Done", "FLD-2": "In Progress"}
	NoteTicketsDone(t.Context(), nil, listed)
	NoteTicketsDone(t.Context(), nil, listed)
	if done := testkit.EventsOf(testkit.LoggedEvents(t), "ticket-done"); len(done) != 1 || done[0]["key"] != "FLD-1" {
		t.Errorf("ticket-done events: %v; want FLD-1's, once", done)
	}
}
