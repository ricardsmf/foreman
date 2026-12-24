package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"foreman/internal/agents"
	"foreman/internal/config"
	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/jira/jiratest"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// run is a command's output.
func run(t *testing.T, cmd func([]string, *bytes.Buffer) error, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := cmd(args, &out)
	return out.String(), err
}

func status(a []string, out *bytes.Buffer) error { return RunStatus(a, out) }
func assign(a []string, out *bytes.Buffer) error { return RunAssign(a, out) }
func tell(a []string, out *bytes.Buffer) error   { return RunTell(a, out) }
func diff(a []string, out *bytes.Buffer) error   { return RunDiff(a, out) }

func TestStatusAndAssign(t *testing.T) {
	reply := func(tool string, args map[string]any) (string, bool) {
		switch args["name"] {
		case "listJiraIssueTransitions":
			return jiratest.TransitionsReply, false
		case "getJiraCurrentUser":
			return jiratest.MeReply, false
		case "listJiraIssueAssignableUsers":
			return jiratest.UsersReply, false
		}
		return "{}", false
	}
	// A command closes its connection, so each gets one of its own.
	var asked []func(tool string) []string
	old := newJira
	newJira = func() *jira.Jira {
		jc, f := jiratest.New(t, reply)
		asked = append(asked, f.Sent)
		return jc
	}
	t.Cleanup(func() { newJira = old })
	all := func(tool string) []string {
		var out []string
		for _, sent := range asked {
			out = append(out, sent(tool)...)
		}
		return out
	}
	writes := func(tool string) int { return len(all(tool)) }

	if out, err := run(t, status, "fld-1"); err != nil || !strings.Contains(out, "IN REVIEW") || !strings.Contains(out, "via Send to review") {
		t.Errorf("status lists %q, %v", out, err)
	}
	if out, err := run(t, assign, "--json", "FLD-1"); err != nil || !strings.Contains(out, "acc-ana") || strings.Contains(out, "acc-gone") {
		t.Errorf("assign lists %q, %v", out, err)
	}
	for _, bad := range [][]string{{"FLD-1", "nowhere"}, {"app#1", "done"}, {}, {"FLD-1", ""}} {
		if _, err := run(t, status, bad...); err == nil {
			t.Errorf("status %q: want an error", bad)
		}
	}
	if n := writes("transitionJiraIssue") + writes("editJiraIssue"); n != 0 {
		t.Fatalf("%d writes before any was asked for", n)
	}
	// By its status, its transition's name or its id.
	for _, to := range []string{"in review", "send to review", "101"} {
		if out, err := run(t, status, "FLD-1", to); err != nil || !strings.HasPrefix(out, "✓ FLD-1 is ") {
			t.Errorf("status %q: %q, %v", to, out, err)
		}
	}
	sent := all("transitionJiraIssue")
	if len(sent) != 3 {
		t.Fatalf("sent %q", sent)
	}
	jiratest.SameJSON(t, sent[0], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-1","transitionId":"101"}`)
	for who, id := range map[string]string{"me": `{"accountId":"acc-me"}`, "Ana Lopes": `{"accountId":"acc-ana"}`, "acc-ana": `{"accountId":"acc-ana"}`, "none": "null"} {
		before := writes("editJiraIssue")
		if _, err := run(t, assign, "FLD-1", who); err != nil {
			t.Errorf("assign %s: %v", who, err)
			continue
		}
		jiratest.SameJSON(t, all("editJiraIssue")[before], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-1","fields":{"assignee":`+id+`}}`)
	}
}

// The upkeep logs a new report once, keeps the glance, and drops what is stale.
func TestUpkeep(t *testing.T) {
	rextest.Use(t, rex.Session{ID: "s2", Label: "fld-1-x", Panes: []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: "idle"})}})
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", t.TempDir())
	_, _ = state.Update(func(s *state.State) { s.Dismissed["pr:app#1"] = "old" })
	if err := os.MkdirAll(state.EvidenceDir("FLD-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.WriteFile(t, filepath.Join(state.EvidenceDir("FLD-1"), "report.md"), "# Did it\n")
	old := rex.Client
	t.Cleanup(func() { rex.Client = old })
	reported := func() int {
		n := 0
		for _, e := range eventlog.Read() {
			if e.Key == "FLD-1" && e.Kind == "reported" {
				n++
			}
		}
		return n
	}
	if err := RunAgents([]string{"--json"}, &bytes.Buffer{}); err != nil || reported() != 0 || ReadGlance() != nil {
		t.Errorf("without --upkeep: %v, %d reports logged, glance %v", err, reported(), ReadGlance())
	}
	for range 2 {
		if err := RunAgents([]string{"--json", "--upkeep"}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	if reported() != 1 {
		t.Errorf("the report was logged %d times", reported())
	}
	if s := state.Load().Dispatched["FLD-1"].Session; s != "s2" {
		t.Errorf("its session is %q, want the one found by its label", s)
	}
	g := ReadGlance()
	if g == nil || !slices.Equal(g.Review, []string{"FLD-1"}) {
		t.Fatalf("glance %+v", g)
	}
	if g.Kept(time.Now().Add(queue.GlanceKept + time.Second)) {
		t.Error("a glance nothing keeps any more is believed")
	}
	var says bytes.Buffer
	keepPrs(nil, &says)
	if _, ok := state.Load().Dismissed["pr:app#1"]; ok || says.Len() != 0 {
		t.Errorf("a stale mark stayed: %t; said %q", ok, says.String())
	}
	// The PRs as last loaded stay in the glance of the next read of the agents.
	keepPrs([]github.Pr{{Key: "app#7", Mine: true, Conflict: true, Base: "main"}}, &says)
	if err := RunAgents([]string{"--upkeep"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if g := ReadGlance(); g == nil || !slices.Equal(g.Needs, []string{"pr:app#7"}) {
		t.Errorf("glance with a PR that conflicts: %+v", g)
	}
}

// The merges the log has are looked for on main until they are there, and each is logged once.
func TestKeepOnMain(t *testing.T) {
	testkit.TempState(t)
	now := time.Now()
	_, _ = state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"] = state.Dispatched{ID: "a", Pr: "app#1", PrEnded: "merged"}
		s.Dispatched["FLD-6"] = state.Dispatched{ID: "a", Pr: "app#7", PrEnded: "merged"}
		s.Dispatched["FLD-2"] = state.Dispatched{ID: "new"}
	})
	if err := eventlog.Write(
		eventlog.Entry{At: now.Add(-5 * 24 * time.Hour), Key: "FLD-1", Dispatch: "a", Kind: "pr-merged", Text: "app#1"},
		eventlog.Entry{At: now, Key: "FLD-6", Dispatch: "a", Kind: "pr-merged", Text: "app#6"},
		eventlog.Entry{At: now, Key: "FLD-2", Dispatch: "old", Kind: "pr-merged", Text: "app#2"},
		eventlog.Entry{At: now, Key: "fix:app#3", Dispatch: "a", Kind: "pr-merged"},
		eventlog.Entry{At: now, Key: "app#4", Dispatch: "a", Kind: "pr-merged"},
		eventlog.Entry{At: now.Add(-31 * 24 * time.Hour), Key: "FLD-5", Dispatch: "a", Kind: "pr-merged", Text: "app#5"},
	); err != nil {
		t.Fatal(err)
	}
	var asked []string
	old := onMain
	onMain = func(keys []string) (map[string]bool, error) {
		asked = append(asked, strings.Join(keys, " "))
		return map[string]bool{"app#1": true, "app#2": true, "app#6": true}, nil
	}
	t.Cleanup(func() { onMain = old })
	keepOnMain(now)
	keepOnMain(now)
	if !slices.Equal(asked, []string{"app#1 app#6 app#2 app#3", "app#3"}) {
		t.Errorf("asked of %q", asked)
	}
	if evs := testkit.EventsOf(testkit.LoggedEvents(t), eventlog.KindOnMain); len(evs) != 3 || !strings.HasPrefix(evs[0]["at"].(string), now.Add(-5*24*time.Hour).Format("2006-01-02")) {
		t.Errorf("logged %v; want each once, and the first ever at their merge", evs)
	}
	// FLD-2 was dispatched again since, and FLD-6's last PR isn't the one that got there.
	if s := state.Load(); !s.Dispatched["FLD-1"].OnMain || s.Dispatched["FLD-2"].OnMain || s.Dispatched["FLD-6"].OnMain {
		t.Errorf("marked %+v; want the dispatch that merged alone", s.Dispatched)
	}
	// Two blocks may find it at once.
	late := []eventlog.Entry{{At: now, Key: "fix:app#3", Dispatch: "a", Kind: "pr-merged"}}
	eventlog.NoteOnMain(late)
	eventlog.NoteOnMain(late)
	if evs := testkit.EventsOf(testkit.LoggedEvents(t), eventlog.KindOnMain); len(evs) != 4 {
		t.Errorf("logged %d; want one more", len(evs))
	}
}

// next does the step the row names, and none when the change has moved on since.
func TestNext(t *testing.T) {
	fake := rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: "idle"})}})
	testkit.TempState(t)
	dir := filepath.Join(t.TempDir(), "reports-app")
	testkit.Git(t, "/", "init", "-q", "-b", "rf/x", dir)
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	start := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
	testkit.MarkDispatched(t, "task:reports-app-1", dir)
	_, _ = state.Update(func(s *state.State) {
		s.Change("task:reports-app-1", func(d *state.Dispatched) { d.Session, d.StartedFrom = "s1", start })
	})
	bin := t.TempDir()
	testkit.WriteFile(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"$*\" >> "+bin+"/ran\n")
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var prs []github.Pr
	old := openPrs
	openPrs = func() ([]github.Pr, bool, error) { return prs, false, nil }
	t.Cleanup(func() { openPrs = old })
	next := func(a []string, out *bytes.Buffer) error { return RunNext(a, out) }
	told := func(want string) {
		t.Helper()
		if n := len(fake.Calls); n == 0 || !strings.HasPrefix(fake.Calls[n-1], "submit s1 block:1 ") || !strings.Contains(fake.Calls[n-1], want) || strings.Contains(fake.Calls[n-1], "\n") {
			t.Errorf("rex: %q; want a line with %q", fake.Calls, want)
		}
		fake.Calls = nil
	}

	// The scope of what it is to build comes first, when the dispatch asked for one.
	_, _ = state.Update(func(s *state.State) {
		s.Change("task:reports-app-1", func(d *state.Dispatched) { d.StartedFrom, d.Scoping = testkit.Git(t, dir, "rev-parse", "HEAD"), true })
	})
	if _, err := run(t, next, "--step", "build says something else", "task:reports-app-1"); err == nil || len(fake.Calls) != 0 {
		t.Errorf("another scope than the one shown: %v, rex %q", err, fake.Calls)
	}
	if out, err := run(t, next, "--step", "build", "task:reports-app-1"); err != nil || !strings.Contains(out, "to build its scope") || state.Load().Dispatched["task:reports-app-1"].Scoping {
		t.Errorf("a scope: %q, %v; still to approve %t", out, err, state.Load().Dispatched["task:reports-app-1"].Scoping)
	}
	told("Your scope is approved.")
	if _, err := run(t, next, "task:reports-app-1"); err == nil || !strings.Contains(err.Error(), "no next step") {
		t.Errorf("approved, with nothing built: %v", err)
	}
	_, _ = state.Update(func(s *state.State) {
		s.Change("task:reports-app-1", func(d *state.Dispatched) { d.StartedFrom = start })
	})

	if out, err := run(t, next, "--step", "check", "task:reports-app-1"); err != nil || !strings.Contains(out, "Told task:reports-app-1 to run its oracles") {
		t.Errorf("built: %q, %v", out, err)
	}
	told("foreman oracle run")
	if err := RunOracle([]string{"claim", "--key", "task:reports-app-1", "works", "green"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, next, "--step", "check", "task:reports-app-1"); err == nil || !strings.Contains(err.Error(), "moved on: its next step is now to have it open a draft PR") || len(fake.Calls) != 0 {
		t.Errorf("a step passed since: %v, rex %q", err, fake.Calls)
	}
	if _, err := run(t, next, "--step", "pr", "task:reports-app-1"); err != nil {
		t.Error(err)
	}
	told("Open every PR as a draft: I mark it ready.")

	p := github.Pr{Key: "reports-app#7", Repo: "o/reports-app", Number: 7, Summary: "x", Mine: true, Draft: true, Branch: "rf/x", Base: "develop", Checkout: dir, Head: testkit.Git(t, dir, "rev-parse", "HEAD")}
	_, _ = state.Update(func(s *state.State) { s.Change("task:reports-app-1", func(d *state.Dispatched) { d.Pr = p.Key }) })
	prs = []github.Pr{p}
	if _, err := run(t, next, "--step", "ready reports-app#6", "task:reports-app-1"); err == nil || !strings.Contains(err.Error(), "moved on") {
		t.Errorf("shown with another PR: %v", err)
	}
	for _, key := range []string{"reports-app#7", "task:reports-app-1"} {
		if out, err := run(t, next, "--step", map[string]string{"reports-app#7": "ready", "task:reports-app-1": "ready reports-app#7"}[key], key); err != nil || !strings.Contains(out, "reports-app#7 is ready for review") {
			t.Errorf("ready, from %s: %q, %v", key, out, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(bin, "ran")); string(b) != strings.Repeat("pr ready 7 --repo o/reports-app\n", 2) {
		t.Errorf("gh ran %q", b)
	}
	prs[0].Draft, prs[0].CI, prs[0].Failing = false, "failed", []string{"test"}
	if _, err := run(t, next, "reports-app#7"); err != nil {
		t.Error(err)
	}
	told("CI fails on PR #7, on this branch: test.")
	prs[0].CI = "passed"
	if _, err := run(t, next, "reports-app#7"); err == nil || !strings.Contains(err.Error(), "no next step") {
		t.Errorf("waiting on reviewers: %v", err)
	}
	if _, err := run(t, next, "FLD-404"); err == nil || !strings.Contains(err.Error(), "no agent or PR") {
		t.Errorf("an unknown key: %v", err)
	}
	// Nobody on the branch: what a fix is to be told, for the caller that starts one.
	prs[0].CI, prs[0].Branch = "failed", "rf/other"
	out, err := run(t, next, "reports-app#7")
	var exit ExitError
	if !errors.As(err, &exit) || exit.Code != noAgentOnBranch || !strings.HasPrefix(out, "CI fails on PR #7") {
		t.Errorf("nobody on the branch: %q, %v", out, err)
	}
}

// failingSubmit types what it is given, then says that it didn't.
type failingSubmit struct{ *rextest.Fake }

func (f failingSubmit) Submit(session, block, text string) error {
	_ = f.Fake.Submit(session, block, text)
	return errors.New("timed out")
}

// Failed CI goes back to the ticket's agent that opened the PR, once a commit and twice before it
// waits on me, and to nobody else.
func TestKeepCI(t *testing.T) {
	fake := rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: "idle"})}})
	testkit.TempState(t)
	repo := func(name string) (dir, start, head string) {
		dir = filepath.Join(t.TempDir(), name)
		testkit.Git(t, "/", "init", "-q", "-b", "rf/x", dir)
		testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
		start = testkit.Git(t, dir, "rev-parse", "HEAD")
		testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
		return dir, start, testkit.Git(t, dir, "rev-parse", "HEAD")
	}
	dir, start, head := repo("reports-app")
	failed := github.Pr{Key: "reports-app#7", Number: 7, Mine: true, Branch: "rf/x", Base: "develop", Checkout: dir, Head: head, CI: "failed", Failing: []string{"test"}}
	dispatched := func(key, dir, start string) {
		testkit.MarkDispatched(t, key, dir)
		_, _ = state.Update(func(s *state.State) {
			s.Change(key, func(d *state.Dispatched) { d.Session, d.StartedFrom, d.Pr, d.OpensPr = "s1", start, failed.Key, true })
		})
	}
	keep := func(p github.Pr) int {
		t.Helper()
		fake.Calls = nil
		said := keepCI([]github.Pr{p})
		sent := 0
		for _, c := range fake.Calls {
			if strings.HasPrefix(c, "submit s1 block:1 CI fails on PR #7") {
				sent++
			}
		}
		if sent != len(said) {
			t.Errorf("sent %d, said %q", sent, said)
		}
		return sent
	}

	dispatched("task:reports-app-1", dir, start)
	if n := keep(failed); n != 0 {
		t.Errorf("a task's PR: sent %d", n)
	}
	_, _ = state.Update(func(s *state.State) { delete(s.Dispatched, "task:reports-app-1") })

	dispatched("FLD-1", dir, start)
	opens := func(is bool) {
		_, _ = state.Update(func(s *state.State) { s.Change("FLD-1", func(d *state.Dispatched) { d.OpensPr = is }) })
	}
	opens(false)
	if n := keep(failed); n != 0 {
		t.Errorf("a PR its agent wasn't told to open: sent %d", n)
	}
	opens(true)
	if n := keep(failed); n != 1 {
		t.Errorf("a ticket's PR: sent %d", n)
	}
	if n := keep(failed); n != 0 {
		t.Errorf("the same commit again: sent %d", n)
	}
	if evs := testkit.EventsOf(testkit.LoggedEvents(t), eventlog.KindReply); len(evs) != 1 || evs[0]["by"] != eventlog.ByForeman {
		t.Errorf("logged %+v", evs)
	}
	next := func() github.Pr {
		testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "fix")
		p := failed
		p.Head = testkit.Git(t, dir, "rev-parse", "HEAD")
		return p
	}
	if n := keep(next()); n != 1 {
		t.Errorf("its fix fails too: sent %d", n)
	}
	third := next()
	if n := keep(third); n != 0 {
		t.Errorf("after two tries it waits on me: sent %d", n)
	}
	passed := third
	passed.CI = "passed"
	keep(passed)
	if n := keep(next()); n != 1 {
		t.Errorf("failed again after it passed: sent %d", n)
	}

	fake.Open[0].Panes = []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: "working"})}
	if n := keep(next()); n != 0 {
		t.Errorf("a working agent: sent %d", n)
	}
	fake.Open[0].Panes = []rex.Pane{rextest.Pane("block:9", true)}
	if n := keep(next()); n != 0 {
		t.Errorf("a shell left in its session: sent %d", n)
	}
	fake.Open[0].Panes = []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: "idle"})}
	_, _ = state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) {
			d.StartedFrom, d.Scoping, d.CIAsks = testkit.Git(t, dir, "rev-parse", "HEAD"), true, 0
		})
	})
	unscoped := failed
	unscoped.Head = testkit.Git(t, dir, "rev-parse", "HEAD")
	if n := keep(unscoped); n != 0 {
		t.Errorf("a scope I haven't approved: sent %d", n)
	}
	_, _ = state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) { d.StartedFrom, d.Scoping = start, false })
	})
	// One that arrived though Rex said it failed doesn't go out without end.
	fake.Calls = nil
	rex.Client = failingSubmit{fake}
	for range 5 {
		keepCI([]github.Pr{unscoped})
	}
	rex.Client = fake
	sent := 0
	for _, c := range fake.Calls {
		if strings.HasPrefix(c, "submit ") {
			sent++
		}
	}
	if sent != ciTries {
		t.Errorf("a send that fails: sent %d, want %d", sent, ciTries)
	}
	_, _ = state.Update(func(s *state.State) { s.Change("FLD-1", func(d *state.Dispatched) { d.CIAsks = 0 }) })
	shared := next()
	shared.Branch = "develop"
	// Its agent is on that branch too, or it would be left alone for that.
	testkit.Git(t, dir, "checkout", "-q", "-b", "develop")
	if n := keep(shared); n != 0 {
		t.Errorf("a shared branch: sent %d", n)
	}

	other, start, head := repo("tool")
	failed.Checkout, failed.Head = other, head
	dispatched("FLD-1", other, start)
	if n := keep(failed); n != 0 {
		t.Errorf("a repo whose agents may not push: sent %d", n)
	}
}

func TestTell(t *testing.T) {
	fake := rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{rextest.Pane("block:1", true, rex.Record{State: "idle"})}})
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "rf/fld-1-x")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.MarkDispatched(t, "FLD-1", dir)
	prs := []github.Pr{
		{Key: "app#7", Summary: "FLD-1 one", Number: 7, Branch: "rf/fld-1-x", Base: "develop", Mine: true, Conflict: true},
		{Key: "app#8", Summary: "FLD-1 two", Number: 8, Branch: "rf/other", Base: "develop", Mine: true, Conflict: true},
		{Key: "app#9", Summary: "Someone's", Branch: "x", Conflict: true},
	}
	old := openPrs
	openPrs = func() ([]github.Pr, bool, error) { return prs, false, nil }
	t.Cleanup(func() { openPrs = old })
	if out, err := run(t, tell, "merge-base", "app#7"); err != nil || !strings.Contains(out, "Told FLD-1 to merge develop into #7") {
		t.Errorf("told %q, %v", out, err)
	}
	if !slices.ContainsFunc(fake.Calls, func(c string) bool { return strings.HasPrefix(c, "submit s1 block:1 PR #7") }) {
		t.Errorf("rex: %q", fake.Calls)
	}
	out, err := run(t, tell, "merge-base", "app#8")
	var exit ExitError
	if !errors.As(err, &exit) || exit.Code != noAgentOnBranch || !strings.HasPrefix(out, "PR #8") {
		t.Errorf("nobody on the branch: %q, %v; want exit 3 and what a fix is told", out, err)
	}
	for _, bad := range []struct{ what, pr, want string }{
		{"threads", "app#7", "has no review threads"},
		{"merge-base", "app#9", "is no open PR of yours"},
		{"rebase", "app#7", "takes merge-base, threads or ci"},
	} {
		if _, err := run(t, tell, bad.what, bad.pr); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("tell %s %s: %v; want %q", bad.what, bad.pr, err, bad.want)
		}
	}
}

func TestDiff(t *testing.T) {
	fake := rextest.Use(t)
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "main")
	testkit.WriteFile(t, filepath.Join(dir, "a"), "one\n")
	testkit.Git(t, dir, "add", ".")
	testkit.Git(t, dir, "commit", "-q", "-m", "base")
	start := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.MarkDispatched(t, "FLD-1", dir)
	_, _ = state.Update(func(s *state.State) { s.Change("FLD-1", func(d *state.Dispatched) { d.StartedFrom = start }) })
	t.Setenv("REX_BLOCK", "block:q")
	if _, err := run(t, diff, "--beside", "FLD-1"); err == nil || len(fake.Calls) != 0 {
		t.Errorf("a pane opened on no change: %v, %q", err, fake.Calls)
	}
	testkit.WriteFile(t, filepath.Join(dir, "a"), "two\n")
	if out, err := run(t, diff, "--beside", "FLD-1"); err != nil || !strings.Contains(out, "✓ Opened FLD-1's diff") {
		t.Errorf("beside: %q, %v", out, err)
	}
	if len(fake.Calls) != 1 || !strings.HasPrefix(fake.Calls[0], "split block:q ") || !strings.HasSuffix(fake.Calls[0], "\x00diff\x00--hold\x00FLD-1") {
		t.Errorf("rex: %q", fake.Calls)
	}
	old := inTerminal
	t.Cleanup(func() { inTerminal = old })
	var ran []string
	inTerminal = func(name string, args ...string) error { ran = append([]string{name}, args...); return nil }
	if _, err := run(t, diff, "FLD-1"); err != nil || !slices.Equal(ran, []string{"git", "-C", dir, "diff", start}) {
		t.Errorf("ran %q, %v", ran, err)
	}
}

// foreman oracle claim records a result the agent saw, and its report lists the oracles as they
// stand: how many are green, and which are green without ever having been red.
func TestOracleClaimsAndFlagsNeverRed(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", "/w/app-fld-1")
	record := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := RunOracle(append([]string{"claim", "--key", "FLD-1"}, args...), &out); err != nil {
			t.Fatalf("foreman oracle claim %v: %v", args, err)
		}
		return out.String()
	}
	if got := record("login test", "red", "expected", "200,", "got 500"); got != "FLD-1: 0/1 green\n" {
		t.Errorf("a red run printed %q", got)
	}
	if got := record("Login Test", "GREEN", "passes"); got != "FLD-1: 1/1 green, 1 claimed\n" {
		t.Errorf("the same oracle green, whatever its case, printed %q", got)
	}
	if got := record("written to fit", "green"); !strings.HasPrefix(got, "FLD-1: 2/2 green, 2 claimed, 1 never red\n") || !strings.Contains(got, `"written to fit" is green and was never recorded red`) {
		t.Errorf("a green run never red printed %q", got)
	}
	record("--stays-green", "lint", "green")
	record("still failing", "red", "times out")
	oracles := evidence.ReadOracles("FLD-1", "", "")
	if len(oracles) != 4 || evidence.OracleCount(oracles) != "3/4 green, 3 claimed, 1 never red" {
		t.Fatalf("the oracles: %+v, %q", oracles, evidence.OracleCount(oracles))
	}
	if o := oracles[0]; o.Name != "login test" || o.Result != evidence.Green || !o.WasRed || o.Note != "passes" || o.NeverRed() {
		t.Errorf("the first: %+v", o)
	}
	if !oracles[1].NeverRed() || oracles[2].NeverRed() || oracles[3].NeverRed() {
		t.Errorf("never red: %t %t %t; want only the one written to fit", oracles[1].NeverRed(), oracles[2].NeverRed(), oracles[3].NeverRed())
	}
	for _, bad := range [][]string{{"name"}, {"name", "yellow"}, {"--stays-green", "name", "red"}, {" ", "green"}} {
		if err := RunOracle(append([]string{"--key", "FLD-1"}, bad...), &bytes.Buffer{}); err == nil {
			t.Errorf("foreman oracle %q: want an error", bad)
		}
	}

	// The report ends with them.
	report, err := run(t, func(a []string, out *bytes.Buffer) error { return RunReport(a, out) }, "FLD-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# done", "## Oracles", "3/4 green, 3 claimed, 1 never red", "- ✓ `login test` green, was red, claimed: passes", "- ✓ `written to fit` green, **never red**, claimed", "- ✓ `lint` green, stays green, claimed", "- ✗ `still failing` **red**, claimed: times out"} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	// A task's and a ticket's agent are told how.
	task := dispatch.TaskPrompt("/w", "task:app-1", "t", "do it", "/w", "b", true, "")
	ticket := dispatch.TicketPrompt("/w", dispatch.Dispatch{Issue: jira.Issue{Key: "FLD-1"}, Agent: agents.Claude}, "/w", "b", "the ticket", "")
	for _, p := range []string{task, ticket} {
		if !strings.Contains(p, "## Oracles") || !strings.Contains(p, "`foreman oracle run \"<name>\" -- <command>`") || !strings.Contains(p, "`foreman oracle claim \"<name>\" red") || !strings.Contains(p, "--stays-green") {
			t.Errorf("the prompt doesn't say how to record an oracle:\n%s", p)
		}
	}
}

// foreman oracle run runs the command, exits as it does, and records that with the code it ran on:
// once other code is committed the result is stale.
func TestOracleRun(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "rf/fld-1-x")
	write := func(name, text string) { testkit.WriteFile(t, filepath.Join(dir, name), text) }
	commit := func() { testkit.Git(t, dir, "add", "-A"); testkit.Git(t, dir, "commit", "-q", "-m", "work") }
	write("code", "broken\n")
	commit()
	testkit.MarkDispatched(t, "FLD-1", dir)
	oracle := func(args ...string) (string, int) {
		t.Helper()
		out, err := run(t, func(a []string, out *bytes.Buffer) error { return RunOracle(a, out) }, append([]string{"run", "--key", "FLD-1"}, args...)...)
		var exit ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("oracle run %v: %v", args, err)
		}
		return out, exit.Code
	}
	count := func() string {
		t.Helper()
		_, items, err := liveItems()
		if err != nil || len(items) != 1 {
			t.Fatalf("items: %+v, %v", items, err)
		}
		return evidence.OracleCount(items[0].Oracles)
	}
	check := []string{"works", "--", "sh", "-c", "cat " + filepath.Join(dir, "code") + "; grep -q fixed " + filepath.Join(dir, "code") + " || exit 3"}
	if out, code := oracle(check...); code != 3 || out != "broken\nFLD-1: 0/1 green\n" {
		t.Errorf("red: exit %d, printed %q", code, out)
	}
	// Green on code not committed yet, and still once that is what is committed.
	write("code", "fixed\n")
	write("new", "a test\n")
	write("scratch", "never committed\n")
	if out, code := oracle(check...); code != 0 || out != "fixed\nFLD-1: 1/1 green\n" {
		t.Errorf("green: exit %d, printed %q", code, out)
	}
	if staged := testkit.Git(t, dir, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("it staged %q", staged)
	}
	testkit.Git(t, dir, "add", "code", "new")
	testkit.Git(t, dir, "commit", "-q", "-m", "fix")
	if got := count(); got != "1/1 green" {
		t.Errorf("once committed: %q", got)
	}
	// Another command under the name was never red.
	if out, _ := oracle("works", "--", "true"); !strings.Contains(out, "1/1 green, 1 never red") {
		t.Errorf("another command under the name: %q", out)
	}
	if out, _ := oracle(check...); !strings.HasSuffix(out, "FLD-1: 1/1 green\n") {
		t.Errorf("the first command again: %q", out)
	}
	for _, change := range []struct {
		what string
		do   func()
	}{
		{"changed", func() { write("code", "fixed twice\n") }},
		{"added", func() { write("more", "x\n") }},
		{"removed", func() { _ = os.Remove(filepath.Join(dir, "new")) }},
	} {
		oracle(check...)
		change.do()
		testkit.Git(t, dir, "add", "-A", ":!scratch")
		testkit.Git(t, dir, "commit", "-q", "-m", change.what)
		for range 2 { // the second time as remembered
			if got := count(); got != "0/1 green, 1 stale" {
				t.Errorf("with a file %s: %q", change.what, got)
			}
		}
	}
	report, err := run(t, func(a []string, out *bytes.Buffer) error { return RunReport(a, out) }, "FLD-1")
	if err != nil || !strings.Contains(report, "- ○ `works` green, was red, **stale**: the code changed since ") {
		t.Errorf("the report, %v:\n%s", err, report)
	}
	for _, bad := range [][]string{{"run", "works"}, {"run", "works", "--"}, {"run", "--", "true"}, {"run", "--key", "FLD-1", "works", "--", "no-such-command-here"}} {
		if err := RunOracle(bad, &bytes.Buffer{}); err == nil {
			t.Errorf("foreman oracle %q: want an error", bad)
		}
	}
	if got := count(); got != "0/1 green, 1 stale" {
		t.Errorf("a command that can't start was recorded: %q", got)
	}
}

// The report ends with what I told the current dispatch: an earlier run's stays in the log only.
func TestReportShowsTheLatestDispatchsMessages(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	dir := t.TempDir()
	for _, text := range []string{"First run", "Second run"} {
		if err := evidence.Reset("FLD-1"); err != nil {
			t.Fatal(err)
		}
		dispatch.MarkDispatched("FLD-1", "One", dir, "s1", agents.Claude, "", "")
		_ = eventlog.Append("FLD-1", eventlog.Entry{By: eventlog.ByMe, Kind: eventlog.KindReply, Text: text})
	}
	if err := os.MkdirAll(state.EvidenceDir("FLD-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.WriteFile(t, filepath.Join(state.EvidenceDir("FLD-1"), "report.md"), "# Did it\n")
	out, err := run(t, func(a []string, out *bytes.Buffer) error { return RunReport(a, out) }, "FLD-1")
	if err != nil || !strings.Contains(out, "## Messages") || !strings.Contains(out, "Second run") || strings.Contains(out, "First run") {
		t.Errorf("report: %v\n%s", err, out)
	}
	// The timeline is the latest dispatch's unless another is named.
	log := func(a []string, out *bytes.Buffer) error { return RunLog(a, out) }
	if out, err := run(t, log, "fld-1"); err != nil || !strings.Contains(out, "**dispatched**") || !strings.Contains(out, "Second run") || strings.Contains(out, "First run") {
		t.Errorf("log: %v\n%s", err, out)
	}
	if _, err := run(t, log, "FLD-404"); err == nil {
		t.Error("log of an unknown key: want an error")
	}
}

// codiff opens the agent's work since its dispatch right of the agent's pane, which takes the
// comments; a closed agent has to be resumed first.
func TestCodiff(t *testing.T) {
	fake := rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1", Panes: []rex.Pane{rextest.Pane("b1", true, rex.Record{State: "idle"})}})
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "main")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	start := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "the work")
	testkit.MarkDispatched(t, "FLD-1", dir)
	testkit.MarkDispatched(t, "app#3", dir)
	_, _ = state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) { d.Session, d.StartedFrom = "s1", start })
	})
	codiff := func(a []string, out *bytes.Buffer) error { return RunCodiff(a, out) }
	if out, err := run(t, codiff, "FLD-1"); err != nil || out != "s1\n" {
		t.Errorf("codiff: %q, %v; want the session to go to", out, err)
	}
	split := "split b1 " + strings.Join([]string{shell.Which("codiff"), "--tui", "--here", "--from-block", "b1", "--branch", start, dir}, "\x00")
	if !slices.Equal(fake.Calls, []string{split}) {
		t.Errorf("rex: %q", fake.Calls)
	}
	// No commit to diff from, codiff shows the uncommitted changes.
	if got := ReviewCmd(dir, "b1", ""); slices.Contains(got, "--branch") || got[len(got)-1] != dir {
		t.Errorf("no from: %q", got)
	}
	fake.Calls, fake.Open = nil, nil
	if _, err := run(t, codiff, "FLD-1"); err == nil || !strings.Contains(err.Error(), "resume it") {
		t.Errorf("a closed agent: %v", err)
	}
	if _, err := run(t, codiff, "app#3"); err == nil || !strings.Contains(err.Error(), "codiff is for the work of") || len(fake.Calls) != 0 {
		t.Errorf("a review agent's work: %v, rex %q", err, fake.Calls)
	}
}

// The agent on the PR's branch gets the PR's threads in a file and is told to address them; a
// closed one is resumed on it, and one that waits on a prompt is left alone.
func TestTellThreads(t *testing.T) {
	session := func(state string) rex.Session {
		return rex.Session{ID: "s1", Label: "fld-1", Panes: []rex.Pane{rextest.Pane("b1", true, rex.Record{State: state})}}
	}
	fake := rextest.Use(t, session("idle"))
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "rf/fld-1-x")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.MarkDispatched(t, "FLD-1", dir)
	_, _ = state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) { d.Session, d.Agent = "s1", agents.Claude })
	})
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\ncat <<'EOF'\n"+`{"data":{"repository":{"pullRequest":{
  "reviews":{"totalCount":0,"nodes":[]},
  "comments":{"totalCount":0,"nodes":[]},
  "reviewThreads":{"totalCount":2,"nodes":[
    {"isResolved":false,"isOutdated":false,"path":"src/a.go","line":12,"originalLine":12,
     "comments":{"totalCount":1,"nodes":[{"author":{"login":"ana"},"body":"Name this better.","createdAt":"2026-11-25"}]}},
    {"isResolved":true,"isOutdated":false,"path":"src/b.go","line":3,"originalLine":3,
     "comments":{"totalCount":1,"nodes":[{"author":{"login":"ana"},"body":"Done already.","createdAt":"2026-11-25"}]}}]}}}}}`+"\nEOF\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	p := github.Pr{Key: "app#7", Repo: "me/app", Summary: "FLD-1 one", Number: 7, Branch: "rf/fld-1-x", Base: "develop", Mine: true, Threads: 2}
	old := openPrs
	openPrs = func() ([]github.Pr, bool, error) { return []github.Pr{p}, false, nil }
	t.Cleanup(func() { openPrs = old })

	file := dispatch.ThreadsFile("FLD-1")
	ask := dispatch.ThreadsAsk(p, file)
	for _, want := range []string{"PR #7, on this branch, has review threads to answer", file, "Address each unresolved thread",
		"Once they are green, push the branch with a plain `git push`, never with force", "reply on each thread you addressed", "resolve the threads you fixed",
		"With one still red, don't push, reply or resolve", dispatch.AskFirst} {
		if !strings.Contains(ask, want) {
			t.Errorf("the ask lacks %q: %s", want, ask)
		}
	}
	if strings.Contains(ask, "\n") {
		t.Errorf("the ask has a newline, which a pane takes as enter: %q", ask)
	}
	// Someone else's PR, or a shared branch, waits for me to push, reply and resolve.
	for _, other := range []github.Pr{{Number: 7, Branch: p.Branch}, {Number: 7, Branch: "release/3.1", Mine: true}} {
		if ask := dispatch.ThreadsAsk(other, file); !strings.Contains(ask, "Don't push, reply to or resolve") || strings.Contains(ask, "git push") {
			t.Errorf("mine %t on %s: %s", other.Mine, other.Branch, ask)
		}
	}

	if out, err := run(t, tell, "threads", "app#7"); err != nil || out != "✓ Told FLD-1 to address #7's review threads\n" {
		t.Errorf("said %q, %v", out, err)
	}
	if !slices.Equal(fake.Calls, []string{"submit s1 b1 " + ask}) {
		t.Errorf("typed into the pane: %q", fake.Calls)
	}
	written, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Review threads on me/app#7", "### `src/a.go:12`", "> Name this better.", "1 resolved threads left out"} {
		if !strings.Contains(string(written), want) {
			t.Errorf("%s lacks %q:\n%s", file, want, written)
		}
	}
	if strings.Contains(string(written), "Done already.") {
		t.Errorf("%s shows a resolved thread:\n%s", file, written)
	}
	if log := eventlog.MessageLines(eventlog.ReadMessages("FLD-1")); len(log) != 3 || !strings.HasSuffix(log[2], "**me sends**: address #7's review threads") {
		t.Errorf("the log: %q", log)
	}

	// A prompt would take what is typed as its answer.
	fake.Calls, fake.Open = nil, []rex.Session{session("blocked")}
	if _, err := run(t, tell, "threads", "app#7"); err == nil || !strings.Contains(err.Error(), "answer it first") || len(fake.Calls) != 0 {
		t.Errorf("a blocked agent: %v, typed %q", err, fake.Calls)
	}
	fake.Open = nil
	if out, err := run(t, tell, "threads", "app#7"); err != nil || out != "✓ Resumed FLD-1 to address #7's review threads\n" {
		t.Errorf("said %q, %v", out, err)
	}
	if cmd := fake.Cmds["fld-1-fld-1"]; len(cmd) == 0 || cmd[len(cmd)-1] != ask || !slices.Contains(cmd, "--continue") {
		t.Errorf("resumed with %q; want the conversation continued on the ask", cmd)
	}
}

// Once an agent whose prompt I marked reviewed is at work again, the mark goes: the next prompt shows.
func TestUpkeepForgetsAPassedStop(t *testing.T) {
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", t.TempDir())
	at := func(status string) []rex.Session {
		return []rex.Session{{ID: "s1", Label: "fld-1-a", State: status, Kind: "permission"}}
	}
	sig := queue.Items(state.Load(), at("blocked"), nil)[0].Sig
	if _, err := state.Update(func(s *state.State) { s.Dismissed["FLD-1"] = sig }); err != nil {
		t.Fatal(err)
	}
	if keepAgents(at("blocked")); state.Load().Dismissed["FLD-1"] != sig {
		t.Fatal("forgot the mark while it still asks")
	}
	keepAgents(at("working"))
	if got := state.Load().Dismissed; len(got) != 0 {
		t.Errorf("marks %v", got)
	}
}
