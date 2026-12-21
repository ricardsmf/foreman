package ui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/browser/browsertest"
	"foreman/internal/config"
	"foreman/internal/core"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
	"foreman/internal/tui"
)

// o opens the row's ticket or PR beside the board and O in the system browser, and either reads a
// PR's news; p opens a port beside the board.
func TestQueueOpensBesideTheBoard(t *testing.T) {
	testkit.TempState(t)
	rextest.Use(t)
	b := browsertest.Use(t, "b0", browsertest.BrowserInTab, nil)
	pr := github.Pr{Key: "app#10", Number: 10, Repo: "o/app", Summary: "fix: The gate", Branch: "rf/gate", Base: "develop",
		Mine: true, CI: "passed", Needs: "needs 1 approval, has 0", URL: "https://github.com/o/app/pull/10"}
	withNews := pr
	withNews.Key, withNews.Number, withNews.Branch, withNews.URL = "app#11", 11, "rf/other", "https://github.com/o/app/pull/11"
	withNews.News, withNews.NewsAt = "ana commented", time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	testkit.MarkDispatched(t, "FLD-1", "/w/1")
	_, _ = state.Update(func(s *state.State) { s.Change("FLD-1", func(d *state.Dispatched) { d.Session = "s1" }) })
	q := &Queue{Details: map[string][]string{}, width: 100, height: 30,
		State:    state.Load(),
		sessions: []rex.Session{{ID: "s1", Label: "fld-1", State: "idle", Ports: []rex.Port{{Port: 3000, Addr: "127.0.0.1"}}}},
		prs:      []github.Pr{pr, withNews}}
	q.rebuild()
	// press sends the key on the row and runs what opens the page, the first of what it asks for.
	press := func(key, text string) {
		t.Helper()
		n := slices.IndexFunc(q.items, func(it core.QueueItem) bool { return it.Key == key })
		if n < 0 {
			t.Fatalf("no row for %s", key)
		}
		q.cursor = n
		cmd := q.input(tea.KeyPressMsg{Code: rune(text[0]), Text: text})
		if cmd == nil {
			return
		}
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			msg = batch[0]()
		}
		// A page that didn't open is a status line. In a Rex pane the queue also tells Rex what
		// waits on me, which marking a PR's news read changes.
		if status, failed := msg.(queueStatusMsg); failed {
			t.Errorf("%s on %s: %+v", text, key, status)
		}
	}
	tab := func(url string) []string { return []string{"new-tab", "--browser", "53782-1", url} }
	ticket := config.Site + "/browse/FLD-1"

	press("FLD-1", "o")
	press("FLD-1", "p")
	press("app#10", "o")
	if want := [][]string{tab(ticket), tab("http://localhost:3000"), tab(pr.URL)}; !slices.EqualFunc(b.Calls, want, slices.Equal[[]string]) || b.Opened != nil {
		t.Errorf("terminal-browser calls %q, opened %q; want only %q", b.Calls, b.Opened, want)
	}
	if len(state.Load().Dismissed) != 0 {
		t.Errorf("a PR with no news was marked reviewed: %v", state.Load().Dismissed)
	}

	b.Calls = nil
	press("FLD-1", "O")
	press("app#10", "O")
	if want := []string{ticket, pr.URL}; !slices.Equal(b.Opened, want) || b.Calls != nil {
		t.Errorf("O opened %q, terminal-browser calls %q; want only %q in the system browser", b.Opened, b.Calls, want)
	}

	for _, key := range []string{"o", "O"} {
		q.State, _ = state.Update(func(s *state.State) { clear(s.Dismissed) })
		q.rebuild()
		b.Calls, b.Opened = nil, nil
		press("app#11", key)
		if len(b.Calls)+len(b.Opened) != 1 || len(state.Load().Dismissed) != 1 {
			t.Errorf("%s on a PR with news: terminal-browser calls %q, opened %q, reviewed %v", key, b.Calls, b.Opened, state.Load().Dismissed)
		}
	}

	// A tab that doesn't open is said.
	b.TabErr = errors.New("no browser 53782-1\nusage: terminal-browser new-tab")
	q.cursor = slices.IndexFunc(q.items, func(it core.QueueItem) bool { return it.Key == "FLD-1" })
	msg, _ := q.input(tea.KeyPressMsg{Code: 'o', Text: "o"})().(queueStatusMsg)
	if msg.text != "Opening "+ticket+": no browser 53782-1" || msg.color != tui.Red {
		t.Errorf("status %+v", msg)
	}
}

// ^b opens the board's row beside the board: a ticket in Jira, a PR on GitHub.
func TestBoardOpensBesideTheBoard(t *testing.T) {
	testkit.TempState(t)
	rextest.Use(t)
	b := browsertest.Use(t, "b0", browsertest.BrowserInTab, nil)
	m := boardOn(nil, jira.Issue{Key: "FLD-7", Summary: "Fix it"})
	m.PrFilter = "all"
	m.prs = []Row{{Key: "app#5", Summary: "A PR", Pr: &github.Pr{Key: "app#5", URL: "https://github.com/o/app/pull/5"}}}
	ctrlB := tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl}
	for _, want := range []string{config.Site + "/browse/FLD-7", "https://github.com/o/app/pull/5"} {
		b.Calls = nil
		cmd := m.boardInput(ctrlB)
		if cmd == nil {
			t.Fatalf("^b asked for nothing; want %s", want)
		}
		if msg := cmd(); msg != nil || len(b.Calls) != 1 || !slices.Equal(b.Calls[0], []string{"new-tab", "--browser", "53782-1", want}) || b.Opened != nil {
			t.Errorf("terminal-browser calls %q, opened %q, said %+v; want a tab on %s", b.Calls, b.Opened, msg, want)
		}
		m.Tab = Prs
	}
	b.TabErr = errors.New("no browser 53782-1")
	if msg, _ := m.boardInput(ctrlB)().(StatusMsg); !strings.HasPrefix(msg.text, "Opening https://github.com/o/app/pull/5: no browser") {
		t.Errorf("status %+v", msg)
	}
}
