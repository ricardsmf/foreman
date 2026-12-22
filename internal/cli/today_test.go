package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"foreman/internal/config"
	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/queue"
	"foreman/internal/state"
	"foreman/internal/today"
)

func rowKeys(rows []today.Row) string {
	var keys []string
	for _, r := range rows {
		keys = append(keys, r.Key)
	}
	return strings.Join(keys, " ")
}

// Today's three lists: the dispatches with something still going on, my tickets no agent is on
// yet, and what the log says got done since yesterday.
func TestTodayLists(t *testing.T) {
	now := time.Date(2026, 11, 23, 15, 0, 0, 0, time.UTC)
	yesterday, before := now.Add(-20*time.Hour), now.Add(-50*time.Hour)
	s := state.State{Dispatched: map[string]state.Dispatched{
		"FLD-1": {Title: "Working", ID: "a"}, "FLD-2": {Title: "Closed"}, "FLD-3": {Title: "Done", Ended: "done"},
		"FLD-4": {Title: "Merged", PrEnded: "merged"}, "task:app-1": {Title: "Reported"},
		"FLD-5": {Title: "Closed unmerged", PrEnded: "closed"}, "FLD-8": {Title: "Closed, its ticket done", PrEnded: "closed", Ended: "done"},
	}}
	items := []queue.Item{
		{Kind: queue.AgentItem, Key: "FLD-1", Title: "Working", Group: queue.Working, Agent: "working", Repo: "app"},
		{Kind: queue.AgentItem, Key: "FLD-2", Title: "Closed", Group: queue.Closed},
		{Kind: queue.AgentItem, Key: "FLD-3", Title: "Done", Group: queue.Idle, Agent: "idle", Stage: queue.Merged},
		{Kind: queue.AgentItem, Key: "FLD-4", Title: "Merged", Group: queue.Idle, Agent: "idle", Stage: queue.Merged},
		{Kind: queue.AgentItem, Key: "task:app-1", Title: "Reported", Group: queue.ToReview, Report: "/r/report.md"},
		{Kind: queue.AgentItem, Key: "FLD-5", Title: "Closed unmerged", Group: queue.ToReview, Report: "/r/report.md", Stage: queue.Dropped},
		{Kind: queue.PrItem, Key: "app#3", Group: queue.Waiting, Pr: &github.Pr{Key: "app#3"}},
	}
	issues := []jira.Issue{
		{Key: "FLD-10", Summary: "Ten", Status: "In Progress", Category: "In Progress", Mine: true},
		{Key: "FLD-11", Summary: "Eleven", Status: "To Do", Category: "To Do", Mine: true},
		{Key: "FLD-1", Summary: "Working", Status: "In Progress", Mine: true},
		{Key: "FLD-12", Summary: "Someone else's", Status: "To Do"},
		{Key: "FLD-13", Summary: "In review", Status: "In Review", Mine: true},
		{Key: "FLD-14", Summary: "In staging", Status: "In Staging", Mine: true},
		{Key: "FLD-15", Summary: "Blocked", Status: "BLOCKED", Mine: true},
		{Key: "FLD-16", Summary: "Done", Status: "Closed", Category: "Done", Mine: true},
	}
	events := []eventlog.Entry{
		{At: before, Key: "FLD-9", Dispatch: "a", Kind: eventlog.KindDispatched, Title: "Nine", Dir: "/w/app-fld-9", Repo: "/w/app"},
		{At: before, Key: "FLD-9", Dispatch: "a", Kind: eventlog.KindPrOpened, Text: "app#5 https://github.com/o/app/pull/5"},
		{At: yesterday, Key: "FLD-9", Dispatch: "a", Kind: "pr-merged", Text: "app#5"},
		{At: now.Add(-time.Hour), Key: "FLD-9", Dispatch: "a", Kind: "ticket-done"},
		{At: before, Key: "FLD-8", Dispatch: "a", Kind: "ticket-done"},
		{At: before, Key: "task:app-7", Dispatch: "a", Kind: eventlog.KindPrOpened, Text: "app#6 https://github.com/o/app/pull/6"},
		{At: now.Add(-2 * time.Hour), Key: "task:app-7", Dispatch: "a", Kind: "pr-merged", Text: "app#6"},
		{At: now.Add(-3 * time.Hour), Key: "fix:app#7", Dispatch: "a", Kind: "pr-merged"},
		{At: now.Add(-time.Hour), Key: "task:app-7", Dispatch: "a", Kind: eventlog.KindOnMain, Text: "app#6"},
		{At: before, Key: "FLD-6", Dispatch: "a", Kind: "pr-merged", Text: "app#4"},
		{At: now.Add(-4 * time.Hour), Key: "FLD-6", Dispatch: "a", Kind: eventlog.KindOnMain, Text: "app#4"},
		{At: now.Add(-3 * time.Hour), Key: "app#8", Dispatch: "a", Kind: "pr-merged"},
		{At: now.Add(-3 * time.Hour), Key: "FLD-7", Dispatch: "a", Kind: "pr-closed", Text: "app#9"},
	}
	got := today.Of(s, items, issues, events, now)
	if !got.Since.Equal(time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("since %s; want the start of yesterday", got.Since)
	}
	if keys := rowKeys(got.InProgress); keys != "FLD-1 task:app-1 FLD-5" {
		t.Errorf("in progress: %s; want the working agent and the reports to read", keys)
	}
	if r := got.InProgress[0]; r.State != "working" || r.Kind != "ticket" || r.Repo != "app" || r.Dispatch != "a" || r.URL != config.Site+"/browse/FLD-1" {
		t.Errorf("FLD-1's row: %+v", r)
	}
	if keys := rowKeys(got.UpNext); keys != "FLD-10 FLD-11" {
		t.Errorf("up next: %s; want my open tickets no agent is on, not past starting", keys)
	}
	if keys := rowKeys(got.Done); keys != "FLD-9 task:app-7 fix:app#7 FLD-6" {
		t.Fatalf("done: %s; want what got done since yesterday, newest first, a review's merge aside", keys)
	}
	nine, task, fix := got.Done[0], got.Done[1], got.Done[2]
	if what := got.Done[3].What; what != "app#4 on main" {
		t.Errorf("one merged before, on main since: %q", what)
	}
	if nine.What != "app#5 merged, ticket done" || nine.Title != "Nine" || nine.Repo != "app" || !nine.At.Equal(now.Add(-time.Hour)) {
		t.Errorf("FLD-9's row, one for its PR and its ticket: %+v", nine)
	}
	if task.What != "app#6 merged, on main" || task.URL != "https://github.com/o/app/pull/6" || task.Kind != "task" {
		t.Errorf("the task's row: %+v", task)
	}
	if fix.What != "app#7 merged" || fix.Kind != "fix" {
		t.Errorf("the fix's row: %+v", fix)
	}

	var out bytes.Buffer
	if err := writeToday(&out, got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 in progress · 2 up next · 4 done since yesterday", "FLD-1       working  Working", "FLD-10      In Progress  Ten", "FLD-9       app#5 merged, ticket done  Nine"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("foreman today lacks %q:\n%s", want, out.String())
		}
	}
}
