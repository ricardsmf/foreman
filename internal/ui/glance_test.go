package ui

import (
	"slices"
	"testing"

	"foreman/internal/cli"
	"foreman/internal/github"
	"foreman/internal/queue"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// The glance holds what waits on me, and for each agent the PR on its worktree's branch with
// what that PR's row says.
func TestGlanceOfTheQueue(t *testing.T) {
	q, _, dir, _ := conflictQueue(t)
	testkit.MarkDispatched(t, "FLD-1", dir)
	testkit.MarkDispatched(t, "FLD-2", t.TempDir())
	q.prs = append(q.prs, github.Pr{Key: "app#9", Summary: "Other", Repo: "me/app", Number: 9, Branch: "rf/other", Base: "develop",
		Checkout: dir, Mine: true, Review: "approved", Status: "approved ✓", Category: "Done"})
	q.State = state.Load()
	write := q.rebuildGlance(t)
	if write == nil {
		t.Fatal("a queue that changed wrote no glance")
	}
	write()
	g := cli.ReadGlance()
	if g == nil {
		t.Fatal("no glance read back, with its foreman running")
	}
	if want := []string{"pr:app#7"}; !slices.Equal(g.Needs, want) {
		t.Errorf("needs %q, want %q", g.Needs, want)
	}
	if want := []string{"FLD-1", "FLD-2", "pr:app#9"}; !slices.Equal(slices.Sorted(slices.Values(g.Review)), want) {
		t.Errorf("review %q, want %q", g.Review, want)
	}
	if want := (queue.GlancePr{Key: "app#7", Number: 7, Says: "conflicts with develop", Group: queue.NeedsYou}); len(g.Prs) != 1 || g.Prs["FLD-1"] != want {
		t.Errorf("prs %+v, want FLD-1 on %+v", g.Prs, want)
	}
	// Nothing changed: nothing is written.
	if again := q.rebuildGlance(t); again != nil {
		t.Error("the same queue wrote its glance again")
	}

	// A glance whose foreman is gone is none.
	old := queue.PidRuns
	queue.PidRuns = func(int) bool { return false }
	t.Cleanup(func() { queue.PidRuns = old })
	if cli.ReadGlance() != nil {
		t.Error("read the glance of a foreman that no longer runs")
	}
}

// rebuildGlance rebuilds the queue and returns the glance's write alone.
func (q *Queue) rebuildGlance(t *testing.T) func() {
	t.Helper()
	q.all = queue.Items(q.State, q.sessions, q.prs)
	cmd := q.glance()
	if cmd == nil {
		return nil
	}
	return func() { cmd() }
}
