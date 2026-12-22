package cleanup

import (
	"fmt"
	"strings"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/testkit"
)

// What happened in a dispatch stays in the log through its cleanup and the key's next dispatch,
// and each line names the dispatch it belongs to.
func TestEventSurvivesDiscardAndRedispatch(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir()
	dispatch.MarkDispatched("FLD-1", "One", dir, "s1", agents.Claude, "", "abc")
	if err := eventlog.Append("FLD-1", eventlog.Entry{By: eventlog.ByMe, Kind: eventlog.KindReply, Text: "Use Postgres"}); err != nil {
		t.Fatal(err)
	}
	discard(map[string]string{"FLD-1": "done"}, eventlog.ByMe)
	if err := evidence.Reset("FLD-1"); err != nil {
		t.Fatal(err)
	}
	dispatch.MarkDispatched("FLD-1", "One again", dir, "s2", agents.Claude, "", "def")

	evs := testkit.LoggedEvents(t)
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, fmt.Sprint(e["kind"]))
	}
	if got := strings.Join(kinds, " "); got != "dispatched reply cleaned-up dispatched" {
		t.Fatalf("kinds = %q", got)
	}
	first, second := evs[0], evs[3]
	if first["dispatch"] == "" || first["dispatch"] == second["dispatch"] {
		t.Errorf("dispatches %v and %v aren't told apart", first["dispatch"], second["dispatch"])
	}
	if evs[1]["dispatch"] != first["dispatch"] || evs[1]["key"] != "FLD-1" || evs[1]["text"] != "Use Postgres" {
		t.Errorf("the reply: %v", evs[1])
	}
	if first["title"] != "One" || first["agent"] != agents.Claude || first["dir"] != dir || first["startedFrom"] != "abc" {
		t.Errorf("dispatched: %v", first)
	}
}
