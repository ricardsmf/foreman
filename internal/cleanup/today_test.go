package cleanup

import (
	"testing"

	"foreman/internal/state"
	"foreman/internal/testkit"
)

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
