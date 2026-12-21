package ui

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/agents"
	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// conflictQueue is a queue holding one PR of mine, app#7, which conflicts with develop, and a
// checkout on its branch for an agent to be dispatched in.
func conflictQueue(t *testing.T) (q *Queue, rex *rextest.Fake, onBranch string, p github.Pr) {
	t.Helper()
	rex = rextest.Use(t)
	testkit.TempState(t)
	onBranch = filepath.Join(t.TempDir(), "app-fld-1")
	testkit.Git(t, filepath.Dir(onBranch), "init", "-q", "-b", "rf/fld-1-add", onBranch)
	testkit.Git(t, onBranch, "commit", "-q", "--allow-empty", "-m", "base")
	p = github.Pr{Key: "app#7", Summary: "FLD-1 Add a thing", Repo: "me/app", Number: 7, Branch: "rf/fld-1-add", Base: "develop",
		Checkout: onBranch, Mine: true, Conflict: true, Status: "conflict ✓", Category: "Blocked"}
	q = &Queue{Details: map[string][]string{}, width: 100, height: 30, prs: []github.Pr{p}}
	return q, rex, onBranch, p
}

// pressM puts the cursor on the PR's row and presses m.
func pressM(t *testing.T, q *Queue, sessions ...rex.Session) tea.Cmd {
	t.Helper()
	q.State, q.sessions = state.Load(), sessions
	q.rebuild()
	q.cursor = slices.IndexFunc(q.items, func(it queue.Item) bool { return it.Kind == queue.PrItem })
	if q.cursor < 0 {
		t.Fatal("the queue lists no PR")
	}
	_, cmd := q.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	return cmd
}

// m on a PR that conflicts tells the agent on its branch to merge the base in, in its pane; a
// closed agent is resumed on it.
func TestConflictGoesToTheAgentOnTheBranch(t *testing.T) {
	q, fake, dir, p := conflictQueue(t)
	testkit.MarkDispatched(t, "FLD-1", dir)
	_, _ = state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) { d.Session, d.Agent = "s1", agents.Claude })
	})
	ask := dispatch.ConflictAsk(p)
	for _, want := range []string{"PR #7, on this branch, conflicts with its base, `develop`", "merge `origin/develop` into the branch", "not a rebase",
		"Once they are green, push the branch with a plain `git push`, never with force; with one still red, don't push", dispatch.AskFirst} {
		if !strings.Contains(ask, want) {
			t.Errorf("the ask lacks %q: %s", want, ask)
		}
	}
	if strings.Contains(ask, "\n") {
		t.Errorf("the ask has a newline, which a pane takes as enter: %q", ask)
	}
	// Someone else's PR, or a shared branch, waits for me to push.
	for _, other := range []github.Pr{{Number: 7, Base: "develop", Branch: p.Branch}, {Number: 7, Base: "main", Branch: "develop", Mine: true}} {
		if ask := dispatch.ConflictAsk(other); !strings.Contains(ask, "Don't push.") || strings.Contains(ask, "git push") {
			t.Errorf("mine %t on %s: %s", other.Mine, other.Branch, ask)
		}
	}

	send := pressM(t, q, rex.Session{ID: "s1", Label: "fld-1", State: "idle", Block: "b1"})
	if send == nil {
		t.Fatalf("m sent nothing: %q", q.status)
	}
	if said := deliverNow(t, send); said != "✓ Told FLD-1 to merge develop into #7" {
		t.Errorf("said %q", said)
	}
	if len(fake.Calls) != 1 || fake.Calls[0] != "submit s1 b1 "+ask {
		t.Errorf("typed into the pane: %q", fake.Calls)
	}
	if log := eventlog.MessageLines(eventlog.ReadMessages("FLD-1")); len(log) != 3 || !strings.HasSuffix(log[2], "**me sends**: merge develop into #7") {
		t.Errorf("the log: %q", log)
	}
	if keys := q.rowKeys(q.items[q.cursor]); keys[0] != "m merge develop in" {
		t.Errorf("the row's keys start with %q", keys[0])
	}

	// A prompt would take what is typed as its answer.
	fake.Calls = nil
	if cmd := pressM(t, q, rex.Session{ID: "s1", Label: "fld-1", State: "blocked", Block: "b1"}); cmd != nil || len(fake.Calls) != 0 || !strings.Contains(q.status, "FLD-1 waits on a prompt; answer it first") {
		t.Errorf("a blocked agent: typed %q, status %q", fake.Calls, q.status)
	}

	// Its session closed: it resumes on the ask.
	resume := pressM(t, q)
	if resume == nil {
		t.Fatalf("m resumed nothing: %q", q.status)
	}
	if said := deliverNow(t, resume); said != "✓ Resumed FLD-1 to merge develop into #7" {
		t.Errorf("said %q", said)
	}
	cmd := fake.Cmds["fld-1-fld-1"]
	if len(cmd) == 0 || cmd[len(cmd)-1] != ask || !slices.Contains(cmd, "--continue") {
		t.Errorf("resumed with %q; want the conversation continued on the ask", cmd)
	}
}

// The agent fixing the PR comes before its ticket's.
func TestConflictGoesToTheFixAgentFirst(t *testing.T) {
	q, fake, dir, _ := conflictQueue(t)
	testkit.MarkDispatched(t, "FLD-1", dir)
	testkit.MarkDispatched(t, "fix:app#7", dir)
	_, _ = state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) { d.Session = "s1" })
		s.Change("fix:app#7", func(d *state.Dispatched) { d.Session = "s2" })
	})
	send := pressM(t, q, rex.Session{ID: "s1", Label: "fld-1", State: "idle", Block: "b1"}, rex.Session{ID: "s2", Label: "fix-app-7", State: "idle", Block: "b2"})
	if send == nil {
		t.Fatalf("m sent nothing: %q", q.status)
	}
	if said := deliverNow(t, send); said != "✓ Told fix:app#7 to merge develop into #7" || !strings.HasPrefix(fake.Calls[0], "submit s2 b2 PR #7") {
		t.Errorf("said %q, typed %q", said, fake.Calls)
	}
}

// With no agent on the PR's branch, m opens the board's form on the PR, as a fix that asks for
// the merge: an agent the ticket has on another branch isn't told.
func TestConflictWithoutAnAgentOpensTheFixForm(t *testing.T) {
	q, fake, _, p := conflictQueue(t)
	other := filepath.Join(t.TempDir(), "app-fld-1-docs")
	testkit.Git(t, filepath.Dir(other), "init", "-q", "-b", "rf/fld-1-docs", other)
	testkit.Git(t, other, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.MarkDispatched(t, "FLD-1", other)
	_, _ = state.Update(func(s *state.State) { s.Change("FLD-1", func(d *state.Dispatched) { d.Session = "s1" }) })
	cmd := pressM(t, q, rex.Session{ID: "s1", Label: "fld-1", State: "idle", Block: "b1"})
	if cmd == nil {
		t.Fatalf("m did nothing: %q", q.status)
	}
	msg, ok := cmd().(openFormMsg)
	if !ok || msg.pr == nil || msg.pr.Key != "app#7" || msg.context != dispatch.ConflictAsk(p) || len(fake.Calls) != 0 {
		t.Fatalf("got %+v, typed %q; want the form asked for on app#7", msg, fake.Calls)
	}

	a := testApp(t, false)
	a.focus = queueSide
	a.Update(msg)
	f := a.board.form
	if a.focus != boardSide || f == nil || f.row.Key != "app#7" || !f.fix || f.context != dispatch.ConflictAsk(p) {
		t.Fatalf("the board: focus %d, form %+v; want a fix of app#7 with the ask", a.focus, f)
	}
	// A dispatch under way keeps its form.
	f.busy, f.context = true, "mine"
	a.Update(msg)
	if a.board.form != f || f.context != "mine" || !strings.Contains(a.board.status, "press m on it again") {
		t.Errorf("a busy form: context %q, status %q", a.board.form.context, a.board.status)
	}
}

// m is for a PR that conflicts.
func TestConflictKeyElsewhere(t *testing.T) {
	q, rex, dir, _ := conflictQueue(t)
	q.prs[0].Conflict = false
	testkit.MarkDispatched(t, "FLD-1", dir)
	if cmd := pressM(t, q); cmd != nil || len(rex.Calls) != 0 || !strings.Contains(q.status, "app#7 isn't one") {
		t.Errorf("a PR that merges cleanly: typed %q, status %q", rex.Calls, q.status)
	}
	q.cursor = slices.IndexFunc(q.items, func(it queue.Item) bool { return it.Kind == queue.AgentItem && it.Key == "FLD-1" })
	if _, cmd := q.Update(tea.KeyPressMsg{Code: 'm', Text: "m"}); cmd != nil || !strings.Contains(q.status, "FLD-1 isn't one") {
		t.Errorf("an agent's row: status %q", q.status)
	}
}
