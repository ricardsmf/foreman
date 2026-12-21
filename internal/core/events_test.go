package core

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// What happened in a dispatch stays in the log through its cleanup and the key's next dispatch,
// and each line names the dispatch it belongs to.
func TestEventSurvivesDiscardAndRedispatch(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir()
	MarkDispatched("FLD-1", "One", dir, "s1", AgentClaude, "abc")
	if err := AppendLog("FLD-1", LogEntry{By: ByMe, Kind: KindReply, Text: "Use Postgres"}); err != nil {
		t.Fatal(err)
	}
	discard(map[string]string{"FLD-1": "done"}, ByMe)
	if err := ResetEvidence("FLD-1"); err != nil {
		t.Fatal(err)
	}
	MarkDispatched("FLD-1", "One again", dir, "s2", AgentClaude, "def")

	evs := testkit.LoggedEvents(t)
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, fmt.Sprint(e["kind"]))
	}
	if got := strings.Join(kinds, " "); got != "dispatched reply cleaned-up dispatched" {
		t.Fatalf("kinds = %q", got)
	}
	first, second := evs[0], evs[3]
	if first["dispatch"] == "" || first["dispatch"] == second["dispatch"] {
		t.Errorf("dispatches %v and %v aren't told apart", first["dispatch"], second["dispatch"])
	}
	if evs[1]["dispatch"] != first["dispatch"] || evs[1]["key"] != "FLD-1" || evs[1]["text"] != "Use Postgres" {
		t.Errorf("the reply: %v", evs[1])
	}
	if first["title"] != "One" || first["agent"] != AgentClaude || first["dir"] != dir || first["startedFrom"] != "abc" {
		t.Errorf("dispatched: %v", first)
	}
}

// foreman's commands and the queue append from separate processes: no line is torn.
func TestEventsAppendWholeAcrossProcesses(t *testing.T) {
	const writers, each = 4, 25
	if name := os.Getenv("FOREMAN_TEST_EVENT_WRITER"); name != "" {
		paths.StateFile, paths.EvidenceRoot = os.Getenv("FOREMAN_TEST_STATE_FILE"), os.Getenv("FOREMAN_TEST_EVIDENCE")
		long := strings.Repeat(name, 64*1024/len(name))
		for n := range each {
			if err := AppendLog("FLD-1", LogEntry{By: ByAgent, Kind: KindReply, Text: fmt.Sprint(n, long)}); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", t.TempDir())
	var cmds []*exec.Cmd
	for n := range writers {
		cmd := exec.Command(os.Args[0], "-test.run=^TestEventsAppendWholeAcrossProcesses$")
		cmd.Env = append(os.Environ(), fmt.Sprintf("FOREMAN_TEST_EVENT_WRITER=W%d", n), "FOREMAN_TEST_STATE_FILE="+paths.StateFile, "FOREMAN_TEST_EVIDENCE="+paths.EvidenceRoot)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(testkit.EventsOf(testkit.LoggedEvents(t), "reply")); got != writers*each {
		t.Errorf("%d of %d lines logged", got, writers*each)
	}
}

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
	MarkDispatched("FLD-1", "One", dir, "s1", AgentClaude, "")
	MarkDispatched("app#5", "A review", dir, "s2", AgentClaude, "")
	prs := []github.Pr{{Key: "app#5", URL: "https://github.com/o/app/pull/5", Mine: true, Branch: "feat", Checkout: dir}}
	s := state.Load()
	for range 2 {
		s = NotePrs(s, prs)
		noteEnded("FLD-1", "done")
	}
	evs := testkit.LoggedEvents(t)
	if got := testkit.EventsOf(evs, "pr-opened"); len(got) != 1 || got[0]["key"] != "FLD-1" || got[0]["text"] != "app#5 https://github.com/o/app/pull/5" {
		t.Errorf("pr-opened: %v", got)
	}
	if got := testkit.EventsOf(evs, "ticket-done"); len(got) != 1 || got[0]["dispatch"] != s.Dispatched["FLD-1"].ID {
		t.Errorf("ticket-done: %v", got)
	}
}
