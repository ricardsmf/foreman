package ui

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/cli"
	"foreman/internal/core"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/testkit"
	"foreman/internal/tui"
)

// Every open PR of mine is in the queue, a ticket's together and a stack from its bottom up, each
// row under the one it is stacked on saying what its title adds.
func TestQueueListsMyPrsByStack(t *testing.T) {
	testkit.TempState(t)
	pr := func(n int, title, branch, base string) github.Pr {
		return github.Pr{Key: fmt.Sprintf("app#%d", n), Number: n, Repo: "o/app", Summary: title, Branch: branch, Base: base, Mine: true, CI: "passed", Needs: "needs 1 approval, has 0"}
	}
	prs := []github.Pr{
		pr(13, "feat: [FLD-2] Outbox as a state machine (3/3): drop the flags", "rf/fld-2-drop", "rf/fld-2-read"),
		pr(12, "feat: [FLD-2] Outbox as a state machine (2/3): read it", "rf/fld-2-read", "rf/fld-2-write"),
		pr(15, "docs: [FLD-1] The runbook", "rf/fld-1-docs", "rf/fld-1"),
		pr(11, "feat: [FLD-2] Outbox as a state machine (1/3): write it", "rf/fld-2-write", "develop"),
		pr(10, "fix: [FLD-1] The gate", "rf/fld-1", "develop"),
		{Key: "app#14", Number: 14, Repo: "o/app", Summary: "Someone else's", Branch: "x", Base: "rf/fld-2-write"},
	}
	rows := func(items []core.QueueItem) []string {
		var out []string
		for _, it := range items {
			if it.Kind == core.PrItem {
				text := it.Title
				if it.Under != "" {
					text = "↳ " + it.Title[core.SharedLead(it.Under, it.Title):]
				}
				out = append(out, fmt.Sprintf("%s %s %s | %s", cli.GroupNames[it.Group], it.Key, it.Wait, text))
			}
		}
		return out
	}
	s := state.Load()
	want := []string{
		"waiting app#10 needs 1 approval, has 0 | fix: [FLD-1] The gate",
		"waiting app#15 needs 1 approval, has 0 | ↳ docs: [FLD-1] The runbook",
		"waiting app#11 needs 1 approval, has 0 | feat: [FLD-2] Outbox as a state machine (1/3): write it",
		"waiting app#12 needs 1 approval, has 0 | ↳ (2/3): read it",
		"waiting app#13 needs 1 approval, has 0 | ↳ (3/3): drop the flags",
	}
	if got := rows(core.QueueItems(s, nil, prs)); !slices.Equal(got, want) {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The middle of the stack fails: it needs me, and the one on top of it keeps its whole title,
	// its row no longer under the one it is stacked on.
	prs[1].CI, prs[1].Failing = "failed", []string{"Tests (2/4)"}
	items := core.QueueItems(s, nil, prs)
	want = []string{
		"needs you app#12 ✗ Tests (2/4) | feat: [FLD-2] Outbox as a state machine (2/3): read it",
		"waiting app#10 needs 1 approval, has 0 | fix: [FLD-1] The gate",
		"waiting app#15 needs 1 approval, has 0 | ↳ docs: [FLD-1] The runbook",
		"waiting app#11 needs 1 approval, has 0 | feat: [FLD-2] Outbox as a state machine (1/3): write it",
		"waiting app#13 needs 1 approval, has 0 | feat: [FLD-2] Outbox as a state machine (3/3): drop the flags",
	}
	if got := rows(items); !slices.Equal(got, want) {
		t.Errorf("rows with a failure:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	top := items[slices.IndexFunc(items, func(it core.QueueItem) bool { return it.Key == "app#13" })]
	if got := prWaitLines(top)[0]; got != "**Waits on:** needs 1 approval, has 0 · stacked on app#12" {
		t.Errorf("detail: %s", got)
	}

	// Marked reviewed, the failing one waits with the rest until what it waits on changes.
	failing := items[0]
	s.Dismissed[failing.DismissKey()] = failing.Sig
	if it := core.QueueItems(s, nil, prs)[0]; it.Group != core.Waiting {
		t.Errorf("reviewed: still %s first, under %s", it.Key, cli.GroupNames[it.Group])
	}
	prs[1].Failing = []string{"Lint and build"}
	if it := core.QueueItems(s, nil, prs)[0]; it.Key != "app#12" || it.Group != core.NeedsYou {
		t.Errorf("another check fails: %s first, under %s", it.Key, cli.GroupNames[it.Group])
	}

	// What someone did on a PR that waits on others is mine to read, until I mark it or open it;
	// what they do next brings it back.
	prs[1].CI, prs[1].Failing = "passed", nil
	prs[4].News, prs[4].NewsAt = "ana commented", time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	news := core.QueueItems(s, nil, prs)[0]
	if _, what := core.ItemLabel(news); news.Key != "app#10" || news.Group != core.ToReview || !strings.Contains(what, "new: ana commented") {
		t.Fatalf("news: %s under %s, %q", news.Key, cli.GroupNames[news.Group], what)
	}
	if got := prWaitLines(news)[0]; !strings.HasPrefix(got, "**Latest from others:** ana commented, ") {
		t.Errorf("detail: %s", got)
	}
	s.Dismissed[news.DismissKey()] = news.Sig
	if it := core.QueueItems(s, nil, prs)[0]; it.Group != core.Waiting {
		t.Errorf("read: %s still under %s", it.Key, cli.GroupNames[it.Group])
	}
	prs[4].News, prs[4].NewsAt = "ana approved", prs[4].NewsAt.Add(time.Hour)
	if it := core.QueueItems(s, nil, prs)[0]; it.Key != "app#10" || it.Group != core.ToReview {
		t.Errorf("more news: %s first, under %s", it.Key, cli.GroupNames[it.Group])
	}
}

func TestFilterRows(t *testing.T) {
	rows := []Row{
		issueRow(jira.Issue{Key: "FLD-1", Summary: "Fix the van", Status: "To Do", Assignee: "Ricardo", Mine: true}),
		issueRow(jira.Issue{Key: "FLD-2", Summary: "Van report", Status: "In Progress", Assignee: "Ana"}),
		issueRow(jira.Issue{Key: "FLD-3", Summary: "Other", Status: "To Do"}),
		prRow(github.Pr{Key: "app#1", Summary: "Review me", Requested: true}),
		prRow(github.Pr{Key: "app#2", Summary: "Mine", Mine: true}),
	}
	keys := func(rs []Row) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Key)
		}
		return out
	}
	unassigned := ""
	for _, tc := range []struct {
		name     string
		query    string
		prFilter string
		mine     bool
		assignee *string
		want     []string
	}{
		{"every word must match", "van fix", "all", false, nil, []string{"FLD-1"}},
		{"matches status and assignee", "progress ana", "all", false, nil, []string{"FLD-2"}},
		{"mine as Jira says", "", "all", true, nil, []string{"FLD-1", "app#1", "app#2"}},
		{"unassigned", "", "all", false, &unassigned, []string{"FLD-3", "app#1", "app#2"}},
		{"requested PRs", "", "requested", false, nil, []string{"FLD-1", "FLD-2", "FLD-3", "app#1"}},
	} {
		got := keys(filterRows(rows, tc.query, tc.prFilter, tc.mine, tc.assignee))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The five-minute refresh reorders the rows under the cursor.
func TestReloadKeepsTheCursorOnItsRow(t *testing.T) {
	rows := func(keys ...string) []Row {
		var out []Row
		for _, k := range keys {
			out = append(out, issueRow(jira.Issue{Key: k}))
		}
		return out
	}
	m := &Board{
		PrFilter: "all",
		InFlight: map[ViewKind]bool{},
		LastLoad: map[ViewKind]time.Time{},
		Details:  map[string][]string{},
		DetailOK: map[string]bool{},
		issues:   rows("FLD-1", "FLD-2", "FLD-3"),
		cursor:   1,
	}
	m.Update(loadedMsg{which: tickets, rows: rows("FLD-4", "FLD-3", "FLD-1", "FLD-2")})
	if row, _ := m.current(); row.Key != "FLD-2" {
		t.Errorf("cursor on %s after the reload, want FLD-2", row.Key)
	}
	// The other view's reload leaves it alone.
	m.Update(loadedMsg{which: Prs, rows: []Row{prRow(github.Pr{Key: "app#1"})}})
	if row, _ := m.current(); row.Key != "FLD-2" {
		t.Errorf("cursor on %s after the PRs loaded, want FLD-2", row.Key)
	}
}

// The list is rebuilt on every poll while I pick a row or type a reply.
func TestQueueKeepsItsPlaceAcrossRebuilds(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	q := &Queue{
		Details: map[string][]string{},
		State: state.State{
			Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}, "FLD-2": {Dir: "/w/2", Session: "s2"}, "repo#9": {Dir: "/w/9", Session: "s9"}},
		},
		sessions: []rex.Session{{ID: "s1", Label: "fld-1-a", State: "idle"}, {ID: "s2", Label: "fld-2-b", State: "idle"}, {ID: "s9", Label: "review-repo-9", State: "working"}},
		prs:      []github.Pr{{Key: "repo#9", Mine: true, Review: "changes"}},
	}
	q.rebuild()
	at := func(key string, kind core.ItemKind) int {
		return slices.IndexFunc(q.items, func(it core.QueueItem) bool { return it.Key == key && it.Kind == kind })
	}

	// A review agent shares its key with the PR it reviews, which sorts above it.
	q.cursor = at("repo#9", core.AgentItem)
	q.rebuild()
	if it, _ := q.current(); it.Kind != core.AgentItem || it.Key != "repo#9" {
		t.Errorf("the cursor moved from repo#9's agent to %+v", it)
	}

	// A reply started on FLD-1 goes to FLD-1, even if its row is gone by the time it is sent.
	q.cursor = at("FLD-1", core.AgentItem)
	q.input(tea.KeyPressMsg{Code: 'f', Text: "f"})
	q.feedbackInput(tea.KeyPressMsg{Code: 'o', Text: "o"})
	delete(q.State.Dispatched, "FLD-1")
	q.rebuild()
	if it, _ := q.current(); it.Key == "FLD-1" {
		t.Fatal("FLD-1 is still listed")
	}
	if r := q.feedback; r == nil || r.key != "FLD-1" || r.session != "s1" || r.text != "o" {
		t.Fatalf("reply = %+v, want FLD-1's in s1", r)
	}
	q.feedbackInput(tea.KeyPressMsg{Code: tea.KeyEnter})
	if q.feedback != nil || !strings.Contains(q.status, "FLD-1") {
		t.Errorf("after enter: reply %+v, status %q", q.feedback, q.status)
	}
}

// An agents result must not schedule another poll: focus and dispatch poll too, and each extra
// reschedule would start another loop of `rex do` calls.
func TestAgentsResultDoesNotReschedule(t *testing.T) {
	m := &Board{Agents: map[string]string{}}
	if _, cmd := m.Update(agentsMsg{states: map[string]string{"fld-1": "working"}}); cmd != nil {
		t.Error("agentsMsg returned a command")
	}
	if m.Agents["fld-1"] != "working" {
		t.Errorf("agents = %v", m.Agents)
	}
	// It carries the state file too, which the queue and other boards write; a failed listing of
	// the sessions keeps the last one.
	m.Update(agentsMsg{state: state.State{Dispatched: map[string]state.Dispatched{"FLD-9": {Dir: "/w"}}}})
	if m.State.Dispatched["FLD-9"].Dir != "/w" || m.Agents["fld-1"] != "working" {
		t.Errorf("state = %+v, agents = %v", m.State, m.Agents)
	}
	// Outside Rex: in it, the queue's first state is also reported to Rex.
	t.Setenv("REX_BLOCK", "")
	q := &Queue{Details: map[string][]string{}}
	if _, cmd := q.Update(queueStateMsg{state.State{}, nil, true}); cmd != nil {
		t.Error("queueStateMsg with no items returned a command")
	}
}

// A Jira or GitHub call that failed isn't a ticket or PR that is still open.
func TestCleanupReportsWhatItCouldNotCheck(t *testing.T) {
	old := paths.StateFile
	paths.StateFile = filepath.Join(t.TempDir(), "state.json")
	t.Cleanup(func() { paths.StateFile = old })
	failed := []string{"FLD-1: not signed in", "FLD-2: not signed in"}

	m := &Board{}
	m.openCleanup(core.CleanupMsg{Failed: failed})
	if m.cleanup != nil || m.StatusColor != tui.Red || !strings.Contains(m.status, "2 of the dispatched worktrees: FLD-1: not signed in") {
		t.Errorf("nothing found, two unchecked: status %q, view %v", m.status, m.cleanup)
	}
	m.openCleanup(core.CleanupMsg{Candidates: []core.CleanupCandidate{{Key: "FLD-3", Dir: "/w/3"}}, Failed: failed})
	if m.cleanup == nil || !strings.Contains(m.status, "FLD-1: not signed in") {
		t.Errorf("one found, two unchecked: status %q, view %v", m.status, m.cleanup)
	}
	m.openCleanup(core.CleanupMsg{})
	if m.StatusColor != tui.Green {
		t.Errorf("all checked, nothing found: status %q", m.status)
	}
}

// Cleaning up removes a worktree, but of a dispatch that ran in the main checkout only the record.
func TestCleanupKeepsTheMainCheckout(t *testing.T) {
	testkit.TempState(t)
	root := t.TempDir()
	repo, worktree := filepath.Join(root, "repo"), filepath.Join(root, "repo-fld-1")
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", worktree)

	for dir, wantMain := range map[string]bool{repo: true, worktree: false} {
		owns, main, err := git.Owner(dir)
		if err != nil {
			t.Fatal(err)
		}
		// The temporary directory is behind a symlink on macOS.
		want, _ := filepath.EvalSymlinks(repo)
		if got, _ := filepath.EvalSymlinks(owns); got != want || main != wantMain {
			t.Errorf("owner(%s) = %s, main %t; want %s, main %t", dir, got, main, want, wantMain)
		}
	}

	testkit.MarkDispatched(t, "FLD-1", worktree)
	testkit.MarkDispatched(t, "FLD-2", repo)
	testkit.MarkDispatched(t, "FLD-3", repo)
	m := &Board{cleanup: &core.CleanupView{
		Items: []core.CleanupCandidate{
			{Key: "FLD-1", Dir: worktree, Repo: repo},
			{Key: "FLD-2", Dir: repo, Repo: repo, Main: true},
			{Key: "FLD-3", Dir: repo, Repo: repo, Main: true},
		},
		Picked: map[int]bool{0: true, 1: true},
	}}
	msg := m.removeWorktrees()().(core.CleanedMsg)
	if msg.Removed != 1 || msg.Forgotten != 1 || len(msg.Errs) != 0 {
		t.Fatalf("cleaned = %+v", msg)
	}
	if paths.Exists(worktree) {
		t.Error("the worktree is still there")
	}
	if !paths.Exists(filepath.Join(repo, ".git")) {
		t.Error("the main checkout is gone")
	}
	if s := state.Load(); !maps.Equal(s.Dispatched, map[string]state.Dispatched{"FLD-3": {Dir: repo, Title: "FLD-3"}}) {
		t.Errorf("dispatched = %v, want only the unticked FLD-3", s.Dispatched)
	}
	if paths.Exists(state.EvidenceDir("FLD-1")) || paths.Exists(state.EvidenceDir("FLD-2")) || !paths.Exists(state.EvidenceDir("FLD-3")) {
		t.Error("the reports of the cleaned dispatches should go, FLD-3's stay")
	}
}

// A worktree removed by hand has nothing left to list its report.
func TestCleanupDiscardsGoneWorktrees(t *testing.T) {
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", filepath.Join(t.TempDir(), "gone"))
	m := &Board{State: state.Load()}
	if msg := m.findCleanup()().(core.CleanupMsg); len(msg.Candidates) != 0 || len(msg.Failed) != 0 || msg.Err != nil {
		t.Fatalf("cleanup = %+v", msg)
	}
	if s := state.Load(); len(s.Dispatched) != 0 {
		t.Errorf("state = %+v", s)
	}
	if paths.Exists(state.EvidenceDir("FLD-1")) {
		t.Error("its report is still there")
	}
}

// A second agent on a ticket whose first is still open takes a second enter.
func TestDispatchAsksBeforeASecondAgent(t *testing.T) {
	testkit.TempState(t)
	m := &Board{
		State:    state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}}, RepoByProject: map[string]string{}},
		Agents:   map[string]string{"s1": "working"},
		Repos:    []string{"/r/one"},
		Details:  map[string][]string{},
		DetailOK: map[string]bool{},
	}
	enter, down := tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyDown}
	m.openForm(issueRow(jira.Issue{Key: "FLD-1"}))
	if cmd := m.formInput(enter); cmd != nil || m.form.busy || !strings.Contains(m.status, "still open (working)") {
		t.Fatalf("first enter: cmd %v, busy %t, status %q", cmd != nil, m.form.busy, m.status)
	}
	// Any other key takes the confirmation back.
	m.formInput(down)
	if cmd := m.formInput(enter); cmd != nil || m.form.busy {
		t.Fatal("enter after another key dispatched")
	}
	if cmd := m.formInput(enter); cmd == nil || !m.form.busy {
		t.Fatal("the second enter didn't dispatch")
	}

	// A ticket without an open session goes at once.
	m.openForm(issueRow(jira.Issue{Key: "FLD-2"}))
	if cmd := m.formInput(enter); cmd == nil || !m.form.busy {
		t.Fatal("FLD-2 didn't dispatch on the first enter")
	}
}

func TestTruncatedPrList(t *testing.T) {
	m := &Board{
		Tab: Prs, PrFilter: "all", width: 80, height: 20,
		InFlight: map[ViewKind]bool{}, LastLoad: map[ViewKind]time.Time{},
		Details: map[string][]string{}, DetailOK: map[string]bool{},
	}
	m.Update(loadedMsg{which: Prs, rows: []Row{prRow(github.Pr{Key: "app#1"})}, truncated: true})
	if !strings.Contains(m.status, "first 500 open PRs") {
		t.Errorf("status = %q", m.status)
	}
	if header := shell.FirstLine(m.View().Content); !strings.Contains(header, "1 of 1+") {
		t.Errorf("header = %q", header)
	}
	m.Update(loadedMsg{which: Prs, rows: []Row{prRow(github.Pr{Key: "app#1"})}})
	if header := shell.FirstLine(m.View().Content); strings.Contains(header, "+") || m.status != "" {
		t.Errorf("after a full load: header %q, status %q", header, m.status)
	}
}

// poteto-mode is the second option: off when the form opens, and space on its row turns it on
// without touching the worktree option.
func TestFormTogglesPotetoMode(t *testing.T) {
	m := &Board{State: state.State{RepoByProject: map[string]string{}}, Repos: []string{"/r/one"}}
	tab, space := tea.KeyPressMsg{Code: tea.KeyTab}, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	m.openForm(issueRow(jira.Issue{Key: "FLD-1"}))
	f := m.form
	if f.poteto {
		t.Fatal("poteto-mode starts on")
	}
	m.formInput(tab)
	m.formInput(tab)
	m.formInput(space)
	if !f.poteto || !f.worktree {
		t.Fatalf("after tab, tab, space: poteto %t, worktree %t", f.poteto, f.worktree)
	}
	if form := strings.Join(m.renderForm(100, 40), "\n"); !strings.Contains(form, tui.Fg(tui.Green, "[x]")+" poteto-mode") {
		t.Errorf("the form doesn't show poteto-mode ticked:\n%s", form)
	}
	// Two more tabs reach the context, where a space is text.
	m.formInput(tab)
	m.formInput(tab)
	m.formInput(space)
	if f.context != " " || !f.poteto {
		t.Errorf("context %q, poteto %t", f.context, f.poteto)
	}

	// A PR's one option is fix: tab goes from the agent to it, to the context and back.
	m.openForm(prRow(github.Pr{Key: "o/r#1"}))
	m.formInput(tab)
	m.formInput(tab)
	m.formInput(space)
	m.formInput(tab)
	if f := m.form; f.context != " " || f.poteto || f.fix || f.field != fieldAgent {
		t.Errorf("review form: context %q, poteto %t, fix %t, field %d", f.context, f.poteto, f.fix, f.field)
	}
}

// fix it on a PR's form turns the review into a fix, on the PR's branch.
func TestFormTogglesFix(t *testing.T) {
	m := &Board{State: state.State{RepoByProject: map[string]string{}}, Repos: []string{"/r/one"}}
	tab, space := tea.KeyPressMsg{Code: tea.KeyTab}, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	m.openForm(prRow(github.Pr{Key: "app#1", Checkout: "/w/app", Number: 1, Branch: "li/fld-1-x"}))
	if form := strings.Join(m.renderForm(140, 40), "\n"); !strings.Contains(form, "/w/app-pr-1") || !strings.Contains(m.Keys(), "enter review") {
		t.Errorf("a review form:\n%s\nkeys %q", form, m.Keys())
	}
	m.formInput(tab)
	m.formInput(space)
	if !m.form.fix || m.form.worktree != true {
		t.Fatalf("after tab, space: fix %t", m.form.fix)
	}
	form := strings.Join(m.renderForm(140, 40), "\n")
	for _, want := range []string{tui.Fg(tui.Green, "[x]") + " fix it", "li/fld-1-x", "/w/app-fix-1"} {
		if !strings.Contains(form, want) {
			t.Errorf("the fix form lacks %q:\n%s", want, form)
		}
	}
	if !strings.Contains(m.Keys(), "enter fix") {
		t.Errorf("the fix form's keys: %q", m.Keys())
	}
}

// The form's agent follows the repo I move to, until I pick one myself.
func TestFormAgentFollowsTheRepo(t *testing.T) {
	skilled, plain := testkit.SkillRepo(t, "fld-tdd"), testkit.SkillRepo(t)
	m := &Board{State: state.State{RepoByProject: map[string]string{}, AgentByRepo: map[string]string{plain: core.AgentAuto}}, Repos: []string{plain, skilled}}
	tab, right, left := tea.KeyPressMsg{Code: tea.KeyTab}, tea.KeyPressMsg{Code: tea.KeyRight}, tea.KeyPressMsg{Code: tea.KeyLeft}
	agent := func() string { return core.Agents[m.form.agent].Label }

	m.openForm(issueRow(jira.Issue{Key: "FLD-1"}))
	if agent() != core.AgentAuto {
		t.Fatalf("the form opens on %s for a repo last dispatched in with auto", agent())
	}
	for range fieldRepo {
		m.formInput(tab)
	}
	m.formInput(right)
	if agent() != core.AgentClaude {
		t.Fatalf("on a repo never dispatched in the agent is %s", agent())
	}
	if form := strings.Join(m.renderForm(100, 40), "\n"); !strings.Contains(form, "ships Claude Code skills") {
		t.Errorf("the form doesn't name the repo's skills:\n%s", form)
	}
	m.formInput(left)
	if agent() != core.AgentAuto {
		t.Fatalf("back on the first repo the agent is %s", agent())
	}

	// Picked by hand, it stays.
	m.openForm(issueRow(jira.Issue{Key: "FLD-1"}))
	m.formInput(right)
	picked := agent()
	for range fieldRepo {
		m.formInput(tab)
	}
	m.formInput(right)
	if agent() != picked {
		t.Errorf("moving repo changed the agent I picked, %s, to %s", picked, agent())
	}

	// A review takes its agent from the PR's checkout.
	m.openForm(prRow(github.Pr{Key: "o/r#1", Checkout: skilled}))
	if agent() != core.AgentClaude {
		t.Errorf("a review in a repo with skills opens on %s", agent())
	}
}

// enter on a PR goes to the agent of the ticket its title or branch names.
func TestPrAgent(t *testing.T) {
	q := &Queue{
		State: state.State{
			Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}, "FLD-2": {Dir: "/w/2", Session: "s2", Title: "Two"}},
		},
		all: []core.QueueItem{{Kind: core.AgentItem, Key: "FLD-1", Agent: "idle", Session: "s1"}},
	}
	if it, ok := q.prAgent(github.Pr{Summary: "Fix it", Branch: "rf/fld-1-fix-it"}); !ok || it.Agent != "idle" {
		t.Errorf("by branch: got %+v, %t", it, ok)
	}
	// Dropped from the queue: built from the state, closed.
	if it, ok := q.prAgent(github.Pr{Summary: "[FLD-2] Two"}); !ok || it.Agent != "" || it.Dir != "/w/2" || it.Title != "Two" {
		t.Errorf("dropped: got %+v, %t", it, ok)
	}
	if _, ok := q.prAgent(github.Pr{Summary: "FLD-3 not dispatched"}); ok {
		t.Error("an undispatched ticket has no agent")
	}
	if _, ok := q.prAgent(github.Pr{Summary: "Bump deps"}); ok {
		t.Error("a PR without a key has no agent")
	}
}

// The queue asks the board for a dispatch form on a ticket; one the board holds needs no fetch.
func TestRequestForm(t *testing.T) {
	issue := jira.Issue{Key: "FLD-7", Summary: "Seven"}
	m := &Board{issues: []Row{issueRow(issue)}}
	if cmd := m.requestForm("FLD-7"); cmd != nil {
		t.Error("a loaded ticket needs no fetch")
	}
	if m.form == nil || m.form.row.Key != "FLD-7" {
		t.Fatalf("form = %+v, want FLD-7", m.form)
	}
	m.form = nil
	if cmd := m.requestForm("FLD-8"); cmd == nil || m.form != nil || !strings.Contains(m.status, "FLD-8") {
		t.Errorf("a ticket the board hasn't loaded: cmd nil %t, form %v, status %q; want a fetch", cmd == nil, m.form, m.status)
	}
}

// ^t opens a task form on the context field; it won't dispatch until the task says something.
func TestTaskForm(t *testing.T) {
	testkit.TempState(t)
	m := &Board{
		State:    state.State{RepoByProject: map[string]string{"FLD": "/r/two"}, AgentByRepo: map[string]string{}},
		Repos:    []string{"/r/one", "/r/two"},
		issues:   []Row{issueRow(jira.Issue{Key: "FLD-1"})},
		Details:  map[string][]string{},
		DetailOK: map[string]bool{},
		Agents:   map[string]string{},
	}
	m.boardInput(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	f := m.form
	if f == nil || !f.task || f.field != fieldContext || m.formRepo() != "/r/two" {
		t.Fatalf("form = %+v, repo %s", f, m.formRepo())
	}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	if cmd := m.formInput(enter); cmd != nil || f.busy || !strings.Contains(m.status, "Describe the task") {
		t.Fatalf("empty task: cmd %t, busy %t, status %q", cmd != nil, f.busy, m.status)
	}
	m.paste("Add a flag")
	if form := strings.Join(m.renderForm(100, 40), "\n"); !strings.Contains(form, "New task") || !strings.Contains(form, "Add a flag") {
		t.Errorf("form:\n%s", form)
	}
	if cmd := m.formInput(enter); cmd == nil || !f.busy {
		t.Fatal("the task didn't dispatch")
	}
	// The agent is remembered for the repo; the project's repo stays the ticket dispatches' choice.
	if s := state.Load(); len(s.RepoByProject) != 0 || s.AgentByRepo["/r/two"] == "" {
		t.Errorf("state = %+v", s)
	}
}

// A fix's key keeps it apart from a review of the same PR: its evidence, its kind, and the PR's
// queue row leads to it.
func TestFixKey(t *testing.T) {
	if state.EvidenceDir("fix:reports-app#1260") == state.EvidenceDir("reports-app#1260") {
		t.Error("a fix and a review share an evidence directory")
	}
	if got := cli.KindName(core.QueueItem{Kind: core.AgentItem, Key: "fix:reports-app#1260"}); got != "fix" {
		t.Errorf("kind = %q", got)
	}
	if got := cli.KindName(core.QueueItem{Kind: core.AgentItem, Key: "reports-app#1260"}); got != "review" {
		t.Errorf("a review's kind = %q", got)
	}
	q := &Queue{State: state.State{
		Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}, "fix:app#5": {Dir: "/w/1", Session: "s2"}},
	}}
	if it, ok := q.prAgent(github.Pr{Key: "app#5", Branch: "rf/fld-1-x"}); !ok || it.Key != "fix:app#5" {
		t.Errorf("prAgent = %+v, %t; want the fix", it, ok)
	}
	m := &Board{State: state.State{Dispatched: map[string]state.Dispatched{"fix:app#5": {Dir: "/w/1"}}}}
	if got := m.agentKey("app#5"); got != "fix:app#5" {
		t.Errorf("agentKey = %q", got)
	}
	m.State.Dispatched["app#5"] = state.Dispatched{Dir: "/w/app-pr-5"}
	if got := m.agentKey("app#5"); got != "app#5" {
		t.Errorf("agentKey with a review = %q", got)
	}
}

// What asks for me outranks what waits to be read, and agents at work report nothing.
func TestRexStatus(t *testing.T) {
	for _, c := range []struct {
		needs, review int
		want          string
	}{
		{2, 1, "\x1b]7501;state=blocked:app=foreman:msg=MiBuZWVkIHlvdQ==\x1b\\"},
		{0, 3, "\x1b]7501;state=done:app=foreman:msg=MyB0byByZXZpZXc=\x1b\\"},
		{0, 0, "\x1b]7501;state=idle:app=foreman\x1b\\"},
	} {
		if got := rexStatus(c.needs, c.review); got != c.want {
			t.Errorf("rexStatus(%d, %d) = %q, want %q", c.needs, c.review, got, c.want)
		}
	}
}

// The closed agents fold into one row that counts them.
func TestFoldClosed(t *testing.T) {
	items := []core.QueueItem{
		{Key: "FLD-1", Group: core.Idle},
		{Key: "FLD-2", Group: core.Closed},
		{Key: "FLD-3", Group: core.Closed},
	}
	got := foldClosed(items, false)
	if len(got) != 2 || got[0].Key != "FLD-1" || got[1].Fold != 2 {
		t.Errorf("folded: %+v", got)
	}
	if got := foldClosed(items, true); len(got) != 3 {
		t.Errorf("shown: %+v", got)
	}
	if got := foldClosed(items[:1], false); len(got) != 1 || got[0].Fold != 0 {
		t.Errorf("nothing closed: %+v", got)
	}
	if detail := strings.Join(foldDetail(items), "\n"); !strings.Contains(detail, "FLD-2") || !strings.Contains(detail, "FLD-3") || strings.Contains(detail, "FLD-1") {
		t.Errorf("fold detail:\n%s", detail)
	}
}

// c shows the closed agents, and enter on the fold does too.
func TestQueueFoldKeys(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	t.Setenv("REX_BLOCK", "")
	q := &Queue{Details: map[string][]string{}, State: state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1"}, "FLD-2": {Dir: "/w/2"}}}}
	q.rebuild()
	if len(q.items) != 1 || q.items[0].Fold != 2 || q.count(core.Closed) != 2 {
		t.Fatalf("rows: %+v", q.items)
	}
	q.input(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(q.items) != 2 || !q.showClosed {
		t.Fatalf("after enter on the fold: %+v", q.items)
	}
	q.input(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if len(q.items) != 1 {
		t.Errorf("after c: %+v", q.items)
	}
}

// Each item that waits on me is a record of its own, with what it waits for; the rest have none.
func TestItemRecords(t *testing.T) {
	got := itemRecords([]core.QueueItem{
		{Key: "FLD-1", Title: "One", Group: core.NeedsYou, Agent: "blocked"},
		{Key: "repo#9", Group: core.ToReview, Kind: core.PrItem, Pr: &github.Pr{Status: "approved", Category: "Done"}},
		{Key: "FLD-4", Group: core.ToReview, Agent: "idle"},
		{Key: "FLD-5", Group: core.Working, Agent: "working"},
	})
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	want := map[string]string{
		"FLD-1":     "\x1b]7501;state=blocked:id=FLD-1:app=foreman:kind=permission:title=" + b64("FLD-1: One") + ":msg=" + b64("waits on a prompt") + "\x1b\\",
		"pr-repo-9": "\x1b]7501;state=done:id=pr-repo-9:app=foreman:title=" + b64("repo#9") + ":msg=" + b64("PR approved") + "\x1b\\",
		"FLD-4":     "\x1b]7501;state=done:id=FLD-4:app=foreman:title=" + b64("FLD-4") + ":msg=" + b64("report ready") + "\x1b\\",
	}
	if !maps.Equal(got, want) {
		t.Errorf("itemRecords:\n%q\nwant\n%q", got, want)
	}
}

// An item that stops waiting on me has its record cleared, and nothing is sent when nothing changed.
func TestReportClearsRecords(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:x")
	q := &Queue{all: []core.QueueItem{{Key: "FLD-1", Group: core.ToReview, Agent: "idle"}}}
	if q.report() == nil || q.records["FLD-1"] == "" {
		t.Fatalf("first report: records %q", q.records)
	}
	if q.report() != nil {
		t.Error("an unchanged queue reported again")
	}
	q.all = nil
	raw, ok := q.report()().(tea.RawMsg)
	if !ok || !strings.Contains(fmt.Sprint(raw.Msg), "state=clear:id=FLD-1") || len(q.records) != 0 {
		t.Errorf("after the item left: %q, records %q", raw, q.records)
	}
}

// What a blocked pane asks heads its detail, with the token y and n check before pressing a key.
func TestPromptDetail(t *testing.T) {
	screen := "old output\n────────────\n Bash command\n   rm -rf build\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"
	it := core.QueueItem{Key: "FLD-1", Agent: "blocked"}
	lines, seen := promptDetail(it, func(core.QueueItem) (string, error) { return screen, nil })
	if text := strings.Join(lines, "\n"); !strings.Contains(text, "rm -rf build") || !strings.Contains(text, "1. Yes") {
		t.Errorf("prompt:\n%s", text)
	}
	if seen != core.SeenToken("blocked", screen) {
		t.Errorf("seen %q", seen)
	}
	if lines, seen := promptDetail(it, func(core.QueueItem) (string, error) { return "", errors.New("no pane") }); lines != nil || seen != "" {
		t.Errorf("an unreadable pane: %q, %q", lines, seen)
	}
}

// y on a row whose prompt isn't shown presses nothing.
func TestPromptKeysNeedTheShownPrompt(t *testing.T) {
	q := &Queue{Details: map[string][]string{}, seen: map[string]string{}}
	q.all = []core.QueueItem{{Key: "FLD-1", Group: core.NeedsYou, Agent: "blocked", Sig: "s"}}
	q.items = q.all
	if cmd := q.input(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd != nil || !strings.Contains(q.status, "no prompt") {
		t.Errorf("y without a shown prompt: cmd %v, status %q", cmd != nil, q.status)
	}
	q.seen[detailKey(q.items[0])] = "blocked-abcd"
	if cmd := q.input(tea.KeyPressMsg{Code: 'y', Text: "y"}); cmd == nil || q.seen[detailKey(q.items[0])] != "" {
		t.Errorf("y with a shown prompt: cmd %v, seen %q", cmd != nil, q.seen)
	}
}

// A status line clears after its time, an error later than a note, and not while work is under way.
func TestStatusExpires(t *testing.T) {
	m := &Board{InFlight: map[ViewKind]bool{}}
	m.say("Marked", tui.Overlay)
	m.expireStatus()
	if m.status == "" {
		t.Error("a fresh status was cleared")
	}
	m.statusAt = time.Now().Add(-30 * time.Second)
	m.expireStatus()
	if m.status != "" {
		t.Errorf("status %q after 30s", m.status)
	}
	m.say("Failed", tui.Red)
	m.statusAt = time.Now().Add(-30 * time.Second)
	m.expireStatus()
	if m.status == "" {
		t.Error("an error was cleared after 30s")
	}
	m.say("Checking…", tui.Subtext)
	m.statusAt = time.Now().Add(-time.Hour)
	m.expireStatus()
	if m.status == "" {
		t.Error("a line about work under way was cleared")
	}
}

// ? lists the keys only while the filter is empty, and any key goes back.
func TestBoardHelp(t *testing.T) {
	m := &Board{InFlight: map[ViewKind]bool{}, Details: map[string][]string{}, width: 100, height: 40}
	m.boardInput(tea.KeyPressMsg{Code: '?', Text: "?"})
	if !m.help || !strings.Contains(m.View().Content, "clean up the worktrees") {
		t.Fatalf("after ?: help %t", m.help)
	}
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if m.help || m.query != "" {
		t.Errorf("after a key: help %t, query %q", m.help, m.query)
	}
	m.query = "why"
	m.boardInput(tea.KeyPressMsg{Code: '?', Text: "?"})
	if m.help || m.query != "why?" {
		t.Errorf("? in a filter: help %t, query %q", m.help, m.query)
	}
}

// The board's filter is such a field, and what is pasted lands at its cursor.
func TestBoardFilterEdits(t *testing.T) {
	m := &Board{InFlight: map[ViewKind]bool{}}
	for _, k := range []string{"a", "c", "left", "b"} {
		m.boardInput(testkit.Key(k))
	}
	if m.query != "abc" {
		t.Errorf("query %q, want abc", m.query)
	}
	m.paste("X Y")
	if m.query != "abX Yc" {
		t.Errorf("after a paste: %q", m.query)
	}
}

// The screen of an agent ends on what it last wrote, not on its input box.
func TestWithoutInputBox(t *testing.T) {
	rule := strings.Repeat("─", 40)
	screen := []string{"⏺ Done with the fix.", "", "✻ Worked for 5m", "", rule, "❯ ", rule, "  ⏸ manual mode on"}
	if got := withoutInputBox(screen); !slices.Equal(got, screen[:3]) {
		t.Errorf("withoutInputBox: %q", got)
	}
	plain := []string{"$ make", "ok", rule, "done"}
	if got := withoutInputBox(plain); !slices.Equal(got, plain) {
		t.Errorf("a screen with one rule: %q", got)
	}
}

// The board opens where it was left.
func TestBoardViewIsRemembered(t *testing.T) {
	m := &Board{InFlight: map[ViewKind]bool{}, PrFilter: "all", prsLoaded: true}
	m.boardInput(tea.KeyPressMsg{Code: tea.KeyTab})
	m.boardInput(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if b := state.Load().Board; b == nil || !b.Prs || b.PrFilter != "requested" {
		t.Errorf("saved view: %+v", b)
	}
}

// A list filtered to one person leaves the assignee column out.
func TestBoardHidesAssigneeWhenMine(t *testing.T) {
	m := &Board{InFlight: map[ViewKind]bool{}, Details: map[string][]string{}, State: state.Load(),
		issues: []Row{{Key: "FLD-1", Summary: "One", Status: "Open", Assignee: "Ana Lopes", Issue: &jira.Issue{Mine: true}}}}
	if board := strings.Join(m.renderBoard(100, 30), "\n"); !strings.Contains(board, "Ana Lopes") {
		t.Errorf("everyone's board lacks the assignee:\n%s", board)
	}
	m.Mine = true
	if board := strings.Join(m.renderBoard(100, 30), "\n"); strings.Contains(board, "Ana Lopes") {
		t.Errorf("my board names the assignee:\n%s", board)
	}
}

// A working agent's row says what it reports doing.
func TestQueueRowShowsWhatAgentDoes(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	t.Setenv("REX_BLOCK", "")
	q := &Queue{Details: map[string][]string{}, width: 100, height: 30,
		State:    state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}}},
		sessions: []rex.Session{{ID: "s1", Label: "fld-1", State: "working", Msg: "Running the tests"}}}
	q.rebuild()
	if rows := strings.Join(q.render(98, 29), "\n"); !strings.Contains(rows, "Running the tests") {
		t.Errorf("rows:\n%s", rows)
	}
}
