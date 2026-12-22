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

	"foreman/internal/config"
	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/jira/jiratest"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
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
	old := myPrs
	myPrs = func() ([]github.Pr, error) { return prs, nil }
	t.Cleanup(func() { myPrs = old })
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
	for _, bad := range [][]string{{"threads", "app#7"}, {"merge-base", "app#9"}, {"rebase", "app#7"}} {
		if _, err := run(t, tell, bad...); err == nil {
			t.Errorf("tell %q: want an error", bad)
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
