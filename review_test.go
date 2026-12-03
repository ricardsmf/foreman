package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// foreman oracle records each run, and the queue counts the oracles as they stand: how many
// are green, and which are green without ever having been red.
func TestOracleCountsAndFlagsNeverRed(t *testing.T) {
	useFakeRex(t)
	tempState(t)
	dispatched(t, "FLD-1", "/w/app-fld-1")
	record := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runOracle(append([]string{"--key", "FLD-1"}, args...), &out); err != nil {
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
	oracles := readOracles("FLD-1")
	if len(oracles) != 4 || oracleCount(oracles) != "3/4 green, 1 never red" {
		t.Fatalf("the oracles: %+v, %q", oracles, oracleCount(oracles))
	}
	if o := oracles[0]; o.Name != "login test" || o.Result != green || !o.WasRed || o.Note != "passes" || o.neverRed() {
		t.Errorf("the first: %+v", o)
	}
	if !oracles[1].neverRed() || oracles[2].neverRed() || oracles[3].neverRed() {
		t.Errorf("never red: %t %t %t; want only the one written to fit", oracles[1].neverRed(), oracles[2].neverRed(), oracles[3].neverRed())
	}
	for _, bad := range [][]string{{"name"}, {"name", "yellow"}, {"--stays-green", "name", "red"}, {" ", "green"}} {
		if err := runOracle(append([]string{"--key", "FLD-1"}, bad...), &bytes.Buffer{}); err == nil {
			t.Errorf("foreman oracle %q: want an error", bad)
		}
	}

	// The queue's row, its detail and foreman agents carry them.
	q := &queueModel{details: map[string][]string{}, width: 120, height: 30, state: loadState()}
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
	if info := agentInfoOf(q.all[0], q.state); len(info.Oracles) != 4 || info.Oracles[1].WasRed {
		t.Errorf("agents --json: %+v", info.Oracles)
	}
	// Every oracle green and seen red reads green; any other count stands out.
	if mark := oracleMark(oracles[:1]); !strings.Contains(looks(mark), "fg=ansi2") {
		t.Errorf("all green: %q", mark)
	}
	if mark := oracleMark(oracles); !strings.Contains(looks(mark), "fg=ansi3") {
		t.Errorf("some not green: %q", mark)
	}
	if !strings.Contains(orchestratorGuide, "neither `wasRed` nor `staysGreen`") || !strings.Contains(orchestratorGuide, "`--review KEY`") {
		t.Errorf("the orchestrator's guide doesn't say what to do with oracles, or how to have work reviewed:\n%s", orchestratorGuide)
	}
	// A task's and a ticket's agent are told to record them, without a permission prompt.
	task := taskPrompt("task:app-1", "t", "do it", agentClaude, "/w", "b", true, "")
	ticket := ticketPrompt(Dispatch{Issue: Issue{Key: "FLD-1"}, Agent: agentClaude}, "/w", "b", "the ticket", "")
	for _, p := range []string{task, ticket} {
		if !strings.Contains(p, "## Oracles") || !strings.Contains(p, "`foreman oracle \"<name>\" red") || !strings.Contains(p, "--stays-green") {
			t.Errorf("the prompt doesn't say how to record an oracle:\n%s", p)
		}
	}
}

// r opens the agent's work since its dispatch in plannotator review, one at a time; what I annotate
// there reaches the agent as review.md and a pointer typed into its pane, and an approval sends
// nothing.
func TestReviewInPlannotator(t *testing.T) {
	rex := useFakeRex(t)
	tempState(t)
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	start := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "the work")
	dispatched(t, "FLD-1", dir)
	_, _ = updateState(func(s *State) {
		s.change("FLD-1", func(d *Dispatched) { d.Session, d.ID, d.StartedFrom = "s1", "a", start })
	})
	var calls [][]string
	reply, fail := "", error(nil)
	old := plannotator
	t.Cleanup(func() { plannotator = old })
	plannotator = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, args)
		return []byte(reply), fail
	}
	q := &queueModel{details: map[string][]string{}, width: 100, height: 30, state: loadState(),
		sessions: []rexSession{{ID: "s1", Label: "fld-1", State: "idle", Block: "b1"}}}
	q.rebuild()
	press := func() tea.Cmd {
		_, cmd := q.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
		return cmd
	}
	review := press()
	if review == nil {
		t.Fatalf("r: no review started: %q", q.status)
	}
	if again := press(); again != nil || !strings.Contains(q.status, "open in Plannotator already") {
		t.Errorf("r again while the review is open: %q", q.status)
	}
	reply = `{"decision":"annotated","message":"## app.go:11\n\nwhy 3?"}`
	_, send := q.Update(review())
	if len(calls) != 1 {
		t.Fatalf("plannotator ran %d times; want once", len(calls))
	}
	args := calls[0]
	if args[0] != "review" || args[len(args)-1] != dir || argOf(args, "--base") != start ||
		argOf(args, "--diff-type") != "since-base" || argOf(args, "--title") != "FLD-1: FLD-1" || !slices.Contains(args, "--json") {
		t.Errorf("plannotator %q", args)
	}
	if send == nil {
		t.Fatalf("annotated: nothing sent: %q", q.status)
	}
	if said := deliverNow(t, send); said != "✓ Sent FLD-1 the review in its pane" {
		t.Errorf("said %q", said)
	}
	file := filepath.Join(evidenceDir("FLD-1"), "review.md")
	if b, err := os.ReadFile(file); err != nil || string(b) != "## app.go:11\n\nwhy 3?\n" {
		t.Errorf("review.md: %q, %v", b, err)
	}
	typed := "send s1 b1 I reviewed your changes and left my review in " + file + ". Read it and address each point."
	if len(rex.calls) != 2 || rex.calls[0] != typed || rex.calls[1] != "press s1 b1 enter" {
		t.Errorf("typed into the pane: %q", rex.calls)
	}
	if log := logLines(readLog("FLD-1")); len(log) != 3 || !strings.HasSuffix(log[2], "**me sends**: my review of its diff") {
		t.Errorf("the log: %q", log)
	}

	// Closed, the review can be opened again; an approval, a closed page and a failure send nothing.
	rex.calls = nil
	for _, tc := range []struct {
		reply  string
		fail   error
		status string
	}{
		{`{"decision":"approved","message":"# Code Review\nCode review completed — no changes requested."}`, nil, "✓ FLD-1: approved in Plannotator"},
		{`{"decision":"dismissed","message":"Review session closed without feedback."}`, nil, "nothing went to the agent"},
		{`{"decision":"annotated","message":""}`, nil, "nothing went to the agent"},
		{"", errors.New("plannotator review: no such folder\nmore"), "plannotator review: no such folder"},
	} {
		reply, fail = tc.reply, tc.fail
		review := press()
		if review == nil {
			t.Fatalf("r after the last review closed: %q", q.status)
		}
		if _, cmd := q.Update(review()); cmd != nil || !strings.Contains(q.status, tc.status) {
			t.Errorf("%s: status %q, sent %t", tc.reply, q.status, cmd != nil)
		}
	}
	if len(rex.calls) != 0 {
		t.Errorf("sent the agent %q", rex.calls)
	}
	// Approved with notes, the notes go as a review does.
	reply, fail = `{"decision":"approved","message":"# Code Review — Approved with Notes\nname it better"}`, nil
	if _, send := q.Update(press()()); send == nil || deliverNow(t, send) != "✓ Sent FLD-1 the review in its pane" {
		t.Errorf("approved with notes: %q", q.status)
	}

	// What r doesn't take.
	n := len(calls)
	if cmd := q.openReview(queueItem{Kind: agentItem, Key: "app#3", Dir: dir}); cmd != nil || len(calls) != n {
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

// foreman dispatch --review puts a reviewer on the commits an agent made since its dispatch,
// as a task in a worktree of its own at the head of that work.
func TestDispatchReviewsUnpushedWork(t *testing.T) {
	rex := useFakeRex(t)
	tempState(t)
	root := t.TempDir()
	oldRoots := repoRoots
	repoRoots = []string{root}
	t.Cleanup(func() { repoRoots = oldRoots })
	origin, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "tool")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	git(t, root, "init", "-q", "-b", "main", repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, repo, "remote", "add", "origin", origin)
	git(t, repo, "push", "-q", "origin", "main")
	if err := runDispatch([]string{"--repo", "tool", "--agent", "pi", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	work := repo + "-task-1"
	if err := runDispatch([]string{"--review", "task:tool-1", "--agent", "pi"}); err == nil || !strings.Contains(err.Error(), "no commit since it was dispatched") {
		t.Errorf("a review of work with no commit: %v", err)
	}
	git(t, work, "commit", "-q", "--allow-empty", "-m", "add the flag")
	head := git(t, work, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(evidenceDir("task:tool-1"), "report.md"), []byte("# Added\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The key in any case, as the other commands take it.
	if err := runDispatch([]string{"--review", "TASK:tool-1", "--agent", "pi", "look", "at", "the", "parsing"}); err != nil {
		t.Fatal(err)
	}
	d, ok := loadState().Dispatched["task:tool-2"]
	if !ok || d.Title != "Review task:tool-1: Add a flag" || d.Dir != repo+"-task-2" || d.StartedFrom != "" {
		t.Fatalf("the review's dispatch: %+v, %t", d, ok)
	}
	if got := git(t, d.Dir, "rev-parse", "HEAD"); got != head || git(t, d.Dir, "branch", "--show-current") != "" {
		t.Errorf("the review's worktree is on %s; want the work's head %s, detached", got, head)
	}
	if _, started := rex.cmds["task-tool-2-review-task-tool"]; !started {
		t.Errorf("sessions started: %v", rex.cmds)
	}
	b, err := os.ReadFile(promptFile("task:tool-2"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`# task:tool-2: "Review task:tool-1: Add a flag"`,
		"reviewing what an agent did on task:tool-1, before any of it is pushed. Do not change it.",
		"..HEAD`, the 1 commit it made since it was dispatched.",
		"What it was asked: `" + promptFile("task:tool-1") + "`.",
		"What it says it did: `" + filepath.Join(evidenceDir("task:tool-1"), "report.md") + "`.",
		"## Extra context from me\n\nlook at the parsing",
		"Do not commit, push, or message the agent.",
		evidenceDir("task:tool-2") + "/report.md",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the review's prompt lacks %q:\n%s", want, b)
		}
	}
	// What --review doesn't take.
	_, _ = updateState(func(s *State) { s.Dispatched["tool#3"] = Dispatched{Dir: work} })
	for _, bad := range [][]string{
		{"--review", "task:tool-9"}, {"--review", "tool#3"}, {"--review", "task:tool-1", "--repo", "tool"},
		{"--review", "task:tool-1", "--ticket", "FLD-1"}, {"--review", "task:tool-1", "--title", "x"},
	} {
		if err := runDispatch(append(bad, "--agent", "pi")); err == nil {
			t.Errorf("foreman dispatch %v: want an error", bad)
		}
	}
}
