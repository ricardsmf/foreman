package ui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"foreman/internal/eventlog"
	"foreman/internal/jira"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// tab turns the queue to today and to the stats; a row of today goes to its agent, to the
// board's dispatch form or to a browser, and the queue's own keys don't reach a row out of sight.
func TestQueueTabs(t *testing.T) {
	rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1", State: "working"})
	testkit.TempState(t)
	testkit.TempHome(t)
	testkit.MarkDispatched(t, "FLD-1", "/w/app-fld-1")
	_, _ = state.Update(func(s *state.State) { s.Change("FLD-1", func(d *state.Dispatched) { d.Session, d.ID = "s1", "a" }) })
	if err := eventlog.Write(
		eventlog.Entry{Key: "FLD-1", Dispatch: "a", By: eventlog.ByMe, Kind: eventlog.KindDispatched, Title: "One"},
		eventlog.Entry{Key: "FLD-9", Dispatch: "a", By: eventlog.ByForeman, Kind: "ticket-done"},
	); err != nil {
		t.Fatal(err)
	}
	q := &Queue{Details: map[string][]string{}, width: 100, height: 30, State: state.Load(),
		sessions: []rex.Session{{ID: "s1", Label: "fld-1", State: "working"}}}
	q.rebuild()
	q.Update(queueTicketsMsg{[]jira.Issue{{Key: "FLD-7", Summary: "Seven", Status: "To Do", Mine: true}}})
	tab := tea.KeyPressMsg{Code: tea.KeyTab}
	q.input(tab)
	screen := ansi.Strip(q.content())
	for _, want := range []string{"Today", "1 in progress", "1 up next", "1 done since yesterday", "progress", "FLD-1", "up next", "FLD-7", "to do", "ticket done", "Timeline", "dispatched by me: One"} {
		if !strings.Contains(screen, want) {
			t.Errorf("today lacks %q:\n%s", want, screen)
		}
	}
	if n := len(strings.Split(q.content(), "\n")); n != 30 {
		t.Errorf("today is %d lines; want the pane's 30", n)
	}
	// f would type a reply to the agent under the queue's cursor, which isn't showing.
	if q.input(tea.KeyPressMsg{Code: 'f', Text: "f"}); q.feedback != nil {
		t.Error("f on today opened a reply")
	}
	q.input(tea.KeyPressMsg{Code: tea.KeyDown})
	if msg, ok := q.input(tea.KeyPressMsg{Code: tea.KeyEnter})().(openFormMsg); !ok || msg.key != "FLD-7" {
		t.Errorf("enter on a ticket up next: %v; want the dispatch form on FLD-7", msg)
	}
	q.input(tea.KeyPressMsg{Code: tea.KeyDown})
	if screen := ansi.Strip(q.content()); !strings.Contains(screen, "Done: ticket done") {
		t.Errorf("the done row's detail:\n%s", screen)
	}

	// The stats count off the screen's thread, and show when the count is of the days asked for.
	count := q.input(tab)
	if q.tab != statsTab || count == nil || !q.statsLoading {
		t.Fatalf("tab from today: view %d, loading %t", q.tab, q.statsLoading)
	}
	q.Update(count())
	screen = ansi.Strip(q.content())
	for _, want := range []string{"Stats", "today  7 days  30 days", "by ticket", "$0.00", "0 tokens", "1 ticket done"} {
		if !strings.Contains(screen, want) {
			t.Errorf("stats lack %q:\n%s", want, screen)
		}
	}
	if n := len(strings.Split(q.content(), "\n")); n != 30 {
		t.Errorf("stats are %d lines; want the pane's 30", n)
	}
	week := q.input(tea.KeyPressMsg{Code: tea.KeyRight})
	if q.statsDays != 7 || week == nil {
		t.Fatalf("→: %d days", q.statsDays)
	}
	// A count that lands after I moved on to another grouping is counted again.
	q.input(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if _, again := q.Update(week()); again == nil || q.stats.Days != 1 {
		t.Errorf("a stale count: shown for %d days, counted again %t", q.stats.Days, again != nil)
	}
	if q.input(tab); q.tab != listTab || !strings.Contains(ansi.Strip(q.content()), "Your move") {
		t.Errorf("tab from the stats: view %d", q.tab)
	}
}

// The board's tickets reach the queue, for today's up next.
func TestAppHandsTicketsToTheQueue(t *testing.T) {
	a := testApp(t, false)
	a.Update(loadedMsg{which: tickets, rows: []Row{issueRow(jira.Issue{Key: "FLD-8", Summary: "Eight", Mine: true})}})
	if len(a.queue.issues) != 1 || a.queue.issues[0].Key != "FLD-8" {
		t.Errorf("the queue's tickets: %+v", a.queue.issues)
	}
	a.Update(loadedMsg{which: tickets, err: errors.New("jira is down")})
	if len(a.queue.issues) != 1 {
		t.Error("a failed load emptied the queue's tickets")
	}
}
