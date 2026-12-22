package dispatch

import (
	"os"
	"path/filepath"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/place"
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
	work := func(key string, d state.Dispatched) (string, string) {
		repo, branch, _ := place.Of(d).Work(key, d)
		return repo, branch
	}
	s := state.Load()
	for range 2 {
		s = eventlog.NotePrs(s, prs, work)
		eventlog.NoteEnded("FLD-1", "done")
	}
	evs := testkit.LoggedEvents(t)
	if got := testkit.EventsOf(evs, "pr-opened"); len(got) != 1 || got[0]["key"] != "FLD-1" || got[0]["text"] != "app#5 https://github.com/o/app/pull/5" {
		t.Errorf("pr-opened: %v", got)
	}
	if got := testkit.EventsOf(evs, "ticket-done"); len(got) != 1 || got[0]["dispatch"] != s.Dispatched["FLD-1"].ID {
		t.Errorf("ticket-done: %v", got)
	}

	// Closed and opened again, it is followed again. A merge stays one, whatever an older load says.
	for how, want := range map[string]string{"closed": "", "merged": "merged"} {
		s, _ = state.Update(func(s *state.State) {
			s.Change("FLD-1", func(d *state.Dispatched) { d.PrEnded, d.Kept = how, "untracked files" })
		})
		if d := eventlog.NotePrs(s, prs, work).Dispatched["FLD-1"]; d.PrEnded != want || (d.Kept == "") != (want == "") {
			t.Errorf("%s, then listed as open: ended %q, kept %q", how, d.PrEnded, d.Kept)
		}
	}
}

// Two dispatches in one directory have the same PR: its ticket's agent answers for it, every time.
func TestPrAgentOfTwo(t *testing.T) {
	s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Pr: "app#7"}, "FLD-2": {Pr: "app#7"}, "FLD-3": {Pr: "app#7"}}}
	for title, want := range map[string]string{"FLD-2: x": "FLD-2", "no ticket": "FLD-1", "FLD-9: x": "FLD-1"} {
		for range 20 {
			if it, ok := PrAgent(s, nil, github.Pr{Key: "app#7", Summary: title}); !ok || it.Key != want {
				t.Fatalf("%q: %q, %t; want %s", title, it.Key, ok, want)
			}
		}
	}
}
