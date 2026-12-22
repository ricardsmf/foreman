package dispatch

import (
	"os"
	"path/filepath"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// A PR on a dispatch's branch is logged as opened once, on every load of the PRs that lists it,
// and its end once, however often the board checks it.
func TestPrAndEndLoggedOnce(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git", "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/feat\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".git", "refs", "heads", "feat"), []byte("abc\n"), 0o644)
	MarkDispatched("FLD-1", "One", dir, "s1", agents.Claude, "", "")
	MarkDispatched("app#5", "A review", dir, "s2", agents.Claude, "", "")
	prs := []github.Pr{{Key: "app#5", URL: "https://github.com/o/app/pull/5", Mine: true, Branch: "feat", Checkout: dir}}
	s := state.Load()
	for range 2 {
		s = eventlog.NotePrs(s, prs)
		eventlog.NoteEnded("FLD-1", "done")
	}
	evs := testkit.LoggedEvents(t)
	if got := testkit.EventsOf(evs, "pr-opened"); len(got) != 1 || got[0]["key"] != "FLD-1" || got[0]["text"] != "app#5 https://github.com/o/app/pull/5" {
		t.Errorf("pr-opened: %v", got)
	}
	if got := testkit.EventsOf(evs, "ticket-done"); len(got) != 1 || got[0]["dispatch"] != s.Dispatched["FLD-1"].ID {
		t.Errorf("ticket-done: %v", got)
	}
}
