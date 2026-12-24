package cleanup

import (
	"context"
	"maps"
	"path/filepath"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/paths"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// Cleanup notes the branch a ticket's worktree was on, for the ticket's next dispatch, which
// drops the note. A task has one branch and gets none.
func TestCleanupRemembersTheTicketsBranch(t *testing.T) {
	testkit.TempState(t)
	root := t.TempDir()
	repo, ticket, task := filepath.Join(root, "repo"), filepath.Join(root, "repo-fld-1"), filepath.Join(root, "repo-task-1")
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", "-b", "rf/fld-1-page", ticket)
	testkit.Git(t, repo, "worktree", "add", "-q", "-b", "rf/a-task", task)
	testkit.MarkDispatched(t, "FLD-1", ticket)
	testkit.MarkDispatched(t, "task:repo-1", task)

	msg := RemoveCandidates([]Candidate{{Key: "FLD-1", Dir: ticket, Repo: repo}, {Key: "task:repo-1", Dir: task, Repo: repo}})
	if msg.Removed != 2 || len(msg.Errs) != 0 {
		t.Fatalf("cleaned = %+v", msg)
	}
	if got := state.Load().Branches; !maps.Equal(got, map[string]string{"FLD-1": "rf/fld-1-page"}) {
		t.Errorf("branches = %v, want FLD-1 on rf/fld-1-page", got)
	}
	dispatch.MarkDispatched("FLD-1", "Page", ticket, "", agents.Claude, "", "")
	if got := state.Load().Branches; len(got) != 0 {
		t.Errorf("after the next dispatch: branches = %v", got)
	}
}

// Task numbers count per repo name and aren't reused, so a new task never lands on an old one's
// worktree or report.
func TestNewTaskKey(t *testing.T) {
	testkit.TempState(t)
	for _, tc := range []struct{ repo, want string }{
		{"/w/foreman", "task:foreman-1"},
		{"/w/foreman", "task:foreman-2"},
		{"/w/app", "task:app-1"},
	} {
		if key, _, err := state.NewTaskKey(tc.repo); key != tc.want || err != nil {
			t.Errorf("newTaskKey(%s) = %q, %v; want %q", tc.repo, key, err, tc.want)
		}
	}
	discard(map[string]string{"task:foreman-2": "session closed"}, eventlog.ByMe)
	if key, n, _ := state.NewTaskKey("/w/foreman"); key != "task:foreman-3" || n != 3 {
		t.Errorf("after cleanup: %q, %d", key, n)
	}
}

// A task has nothing outside to say it's done: it is a cleanup candidate once its session closes.
func TestCleanupListsClosedTasks(t *testing.T) {
	root := t.TempDir()
	repo, worktree := filepath.Join(root, "repo"), filepath.Join(root, "repo-task-1")
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", worktree)

	if _, ok, err := Check(context.Background(), nil, "task:repo-1", state.Dispatched{Dir: worktree}, true); ok || err != nil {
		t.Errorf("open session: candidate %t, %v", ok, err)
	}
	c, ok, err := Check(context.Background(), nil, "task:repo-1", state.Dispatched{Dir: worktree}, false)
	if !ok || err != nil || c.Reason != "session closed" || c.Main || c.Dirty {
		t.Errorf("closed session: %+v, %t, %v", c, ok, err)
	}
}

// A dispatch whose worktree is gone is a candidate like any other: looking for them forgets nothing,
// and removing it forgets the dispatch and its report.
func TestCleanupListsAWorktreeGone(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	testkit.MarkDispatched(t, "task:repo-1", filepath.Join(t.TempDir(), "gone"))
	report := filepath.Join(state.EvidenceDir("task:repo-1"), "report.md")
	testkit.WriteFile(t, report, "# done\n")
	found := Candidates(t.Context(), nil, state.Load(), nil).Candidates
	if len(found) != 1 || !found[0].Gone || found[0].Reason != "worktree gone" || !DefaultPicked(found[0]) {
		t.Fatalf("candidates %+v", found)
	}
	if _, ok := state.Load().Dispatched["task:repo-1"]; !ok || !paths.Exists(report) {
		t.Fatalf("looking dropped it: dispatched %t, report there %t", ok, paths.Exists(report))
	}
	if got := RemoveCandidates(found); got.Forgotten != 1 || len(got.Errs) != 0 {
		t.Errorf("removed %+v", got)
	}
	if _, ok := state.Load().Dispatched["task:repo-1"]; ok || paths.Exists(report) {
		t.Errorf("after: dispatched %t, report there %t", ok, paths.Exists(report))
	}
}

// Dispatches in one worktree go together: none is ticked while another's agent works there, and
// ticked together the worktree is removed once.
func TestCleanupOfASharedWorktree(t *testing.T) {
	rx := rextest.Use(t)
	testkit.TempState(t)
	root := t.TempDir()
	repo, shared := filepath.Join(root, "repo"), filepath.Join(root, "repo-task-1")
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", shared)
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["task:repo-1"] = state.Dispatched{Dir: shared, Session: "s1"}
		s.Dispatched["task:repo-2"] = state.Dispatched{Dir: shared, Session: "s2"}
	}); err != nil {
		t.Fatal(err)
	}
	found := Candidates(t.Context(), nil, state.Load(), map[string]string{"s2": "working"}).Candidates
	if len(found) != 1 || found[0].Key != "task:repo-1" || found[0].Shared != "task:repo-2" || DefaultPicked(found[0]) {
		t.Fatalf("with task:repo-2 at work: %+v", found)
	}
	found = Candidates(t.Context(), nil, state.Load(), nil).Candidates
	if len(found) != 2 || !DefaultPicked(found[0]) || !DefaultPicked(found[1]) {
		t.Fatalf("with both closed: %+v", found)
	}
	if got := RemoveCandidates(found); got.Removed != 1 || len(got.Errs) != 0 || paths.Exists(shared) {
		t.Errorf("removed %+v, worktree there %t", got, paths.Exists(shared))
	}
	if left := state.Load().Dispatched; len(left) != 0 || len(rx.Calls) != 0 {
		t.Errorf("left %v, called %q", left, rx.Calls)
	}
}
