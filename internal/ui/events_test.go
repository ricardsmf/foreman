package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"foreman/internal/agents"
	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/queue"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// The queue's Messages section is the current dispatch's: an earlier run's stays in the log only.
func TestMessagesShowOnlyTheLatestDispatch(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir()
	dispatch.MarkDispatched("FLD-1", "One", dir, "s1", agents.Claude, "")
	_ = eventlog.Append("FLD-1", eventlog.Entry{By: eventlog.ByMe, Kind: eventlog.KindReply, Text: "First run"})
	if err := evidence.Reset("FLD-1"); err != nil {
		t.Fatal(err)
	}
	dispatch.MarkDispatched("FLD-1", "One", dir, "s2", agents.Claude, "")
	_ = eventlog.Append("FLD-1", eventlog.Entry{By: eventlog.ByMe, Kind: eventlog.KindReply, Text: "Second run"})

	detail := strings.Join(itemDetail(queue.Items(state.Load(), nil, nil)[0]), "\n")
	if !strings.Contains(detail, "## Messages") || !strings.Contains(detail, "Second run") || strings.Contains(detail, "First run") {
		t.Errorf("detail:\n%s", detail)
	}
	if len(testkit.EventsOf(testkit.LoggedEvents(t), "reply")) != 2 {
		t.Error("the earlier run's message left the log")
	}
}

// The queue polls, and so may a second foreman's: a report either sees, on any number of polls, is
// logged once, and once more when it is rewritten.
func TestReportLoggedOnce(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", t.TempDir())
	// The other foreman read the state before this one logged the report.
	other := state.Load()
	pollQueue()
	eventlog.NoteReports(other)
	pollQueue()
	eventlog.NoteReports(state.Load())
	if got := testkit.EventsOf(testkit.LoggedEvents(t), "reported"); len(got) != 1 || got[0]["text"] != "done" || got[0]["by"] != eventlog.ByAgent {
		t.Fatalf("reported: %v", got)
	}
	report := filepath.Join(state.EvidenceDir("FLD-1"), "report.md")
	later := time.Now().Add(time.Minute)
	if err := os.WriteFile(report, []byte("# done, and more\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(report, later, later); err != nil {
		t.Fatal(err)
	}
	other = state.Load()
	pollQueue()
	eventlog.NoteReports(other)
	evs := testkit.LoggedEvents(t)
	if len(testkit.EventsOf(evs, "reported")) != 1 || len(testkit.EventsOf(evs, "report-rewritten")) != 1 {
		t.Errorf("after a rewrite: %v", evs)
	}
}
