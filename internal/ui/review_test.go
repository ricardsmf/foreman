package ui

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"foreman/internal/agents"
	"foreman/internal/cli"
	"foreman/internal/dispatch"
	"foreman/internal/evidence"
	"foreman/internal/jira"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// foreman oracle records each run, and the queue counts the oracles as they stand: how many
// are green, and which are green without ever having been red.
func TestOracleCountsAndFlagsNeverRed(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", "/w/app-fld-1")
	record := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := cli.RunOracle(append([]string{"--key", "FLD-1"}, args...), &out); err != nil {
			t.Fatalf("foreman oracle %v: %v", args, err)
		}
		return out.String()
	}
	if got := record("login test", "red", "expected", "200,", "got 500"); got != "FLD-1: 0/1 green\n" {
		t.Errorf("a red run printed %q", got)
	}
	if got := record("Login Test", "GREEN", "passes"); got != "FLD-1: 1/1 green\n" {
		t.Errorf("the same oracle green, whatever its case, printed %q", got)
	}
	if got := record("written to fit", "green"); !strings.HasPrefix(got, "FLD-1: 2/2 green, 1 never red\n") || !strings.Contains(got, `"written to fit" is green and was never recorded red`) {
		t.Errorf("a green run never red printed %q", got)
	}
	record("--stays-green", "lint", "green")
	record("still failing", "red", "times out")
	oracles := evidence.ReadOracles("FLD-1")
	if len(oracles) != 4 || evidence.OracleCount(oracles) != "3/4 green, 1 never red" {
		t.Fatalf("the oracles: %+v, %q", oracles, evidence.OracleCount(oracles))
	}
	if o := oracles[0]; o.Name != "login test" || o.Result != evidence.Green || !o.WasRed || o.Note != "passes" || o.NeverRed() {
		t.Errorf("the first: %+v", o)
	}
	if !oracles[1].NeverRed() || oracles[2].NeverRed() || oracles[3].NeverRed() {
		t.Errorf("never red: %t %t %t; want only the one written to fit", oracles[1].NeverRed(), oracles[2].NeverRed(), oracles[3].NeverRed())
	}
	for _, bad := range [][]string{{"name"}, {"name", "yellow"}, {"--stays-green", "name", "red"}, {" ", "green"}} {
		if err := cli.RunOracle(append([]string{"--key", "FLD-1"}, bad...), &bytes.Buffer{}); err == nil {
			t.Errorf("foreman oracle %q: want an error", bad)
		}
	}

	// The queue's row, its detail and foreman agents carry them.
	q := &Queue{Details: map[string][]string{}, width: 120, height: 30, State: state.Load()}
	q.rebuild()
	if screen := ansi.Strip(q.content()); !strings.Contains(screen, "3/4 green, 1 never red") {
		t.Errorf("the row lacks the count:\n%s", screen)
	}
	detail := strings.Join(itemDetail(q.all[0]), "\n")
	for _, want := range []string{"## Oracles", "- ✓ `login test` green, was red: passes", "- ✓ `written to fit` green, **never red**", "- ✓ `lint` green, stays green", "- ✗ `still failing` **red**: times out"} {
		if !strings.Contains(detail, want) {
			t.Errorf("the detail lacks %q:\n%s", want, detail)
		}
	}
	if info := cli.AgentInfoOf(q.all[0], q.State); len(info.Oracles) != 4 || info.Oracles[1].WasRed {
		t.Errorf("agents --json: %+v", info.Oracles)
	}
	// Every oracle green and seen red reads green; any other count stands out.
	if mark := evidence.OracleMark(oracles[:1]); !strings.Contains(testkit.Looks(mark), "fg=ansi2") {
		t.Errorf("all green: %q", mark)
	}
	if mark := evidence.OracleMark(oracles); !strings.Contains(testkit.Looks(mark), "fg=ansi3") {
		t.Errorf("some not green: %q", mark)
	}
	// A task's and a ticket's agent are told to record them, without a permission prompt.
	task := dispatch.TaskPrompt("task:app-1", "t", "do it", "/w", "b", true, "")
	ticket := dispatch.TicketPrompt(dispatch.Dispatch{Issue: jira.Issue{Key: "FLD-1"}, Agent: agents.Claude}, "/w", "b", "the ticket", "")
	for _, p := range []string{task, ticket} {
		if !strings.Contains(p, "## Oracles") || !strings.Contains(p, "`foreman oracle \"<name>\" red") || !strings.Contains(p, "--stays-green") {
			t.Errorf("the prompt doesn't say how to record an oracle:\n%s", p)
		}
	}
}

// r opens the agent's work since its dispatch in codiff, split right of the agent's pane, which
// takes the comments; a closed agent has to be resumed first.
func TestReviewInCodiff(t *testing.T) {
	fake := rextest.Use(t)
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "main")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	start := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "the work")
	testkit.MarkDispatched(t, "FLD-1", dir)
	_, _ = state.Update(func(s *state.State) {
		s.Change("FLD-1", func(d *state.Dispatched) { d.Session, d.ID, d.StartedFrom = "s1", "a", start })
	})
	q := &Queue{Details: map[string][]string{}, width: 100, height: 30, State: state.Load(),
		sessions: []rex.Session{{ID: "s1", Label: "fld-1", State: "idle", Block: "b1"}}}
	q.rebuild()
	press := func() tea.Cmd {
		_, cmd := q.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
		return cmd
	}
	review := press()
	if review == nil {
		t.Fatalf("r: no review opened: %q", q.status)
	}
	if msg := review(); msg != nil {
		t.Fatalf("r: %+v", msg)
	}
	split := "split b1 " + strings.Join([]string{shell.Which("codiff"), "--tui", "--here", "--from-block", "b1", "--branch", start, dir}, "\x00")
	if len(fake.Calls) != 2 || fake.Calls[0] != split || fake.Calls[1] != "show s1" {
		t.Errorf("rex: %q", fake.Calls)
	}

	// No commit to diff from, codiff shows the uncommitted changes.
	if got := cli.ReviewCmd(dir, "b1", ""); slices.Contains(got, "--branch") || got[len(got)-1] != dir {
		t.Errorf("no from: %q", got)
	}

	// A closed agent has no pane to take the comments.
	fake.Calls = nil
	q.sessions = nil
	q.rebuild()
	if cmd := press(); cmd != nil || !strings.Contains(q.status, "enter resumes it") {
		t.Errorf("r on a closed agent: %q", q.status)
	}
	if len(fake.Calls) != 0 {
		t.Errorf("rex: %q", fake.Calls)
	}

	// What r doesn't take.
	if cmd := q.openReview(queue.Item{Kind: queue.AgentItem, Key: "app#3", Dir: dir}); cmd != nil {
		t.Error("r reviewed a review agent's work")
	}
}

// deliverNow runs a sequence's first command, which sends, and returns the status it reports.
// bubbletea's sequence is a slice of commands of a type it keeps to itself.
func deliverNow(t *testing.T, cmd tea.Cmd) string {
	t.Helper()
	msg := cmd()
	for {
		if status, ok := msg.(queueStatusMsg); ok {
			return status.text
		}
		v := reflect.ValueOf(msg)
		if v.Kind() != reflect.Slice || v.Len() == 0 {
			t.Fatalf("no status from %T", msg)
		}
		first, ok := v.Index(0).Interface().(tea.Cmd)
		if !ok {
			t.Fatalf("no command in %T", msg)
		}
		msg = first()
	}
}
