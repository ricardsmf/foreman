package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// inboxThreads is the Inbox's list of threads, less what foreman doesn't read: two that wait on
// an answer, one answered, and one whose session is no file's name.
const inboxThreads = `{"serverSession": "7b48", "version": "0.29.17", "sections": [
 {"id": "waiting", "label": "Waiting on you", "threads": [
  {"thread_id": "msg_2", "subject": "Ports", "author": {"kind": "agent", "host": "claude-code", "session": "s-two"},
   "questions": {"open": 2, "picked": 0, "prompt": "Which port does the server take?"}, "waiting_since": "2026-12-03T12:20:00.000Z"},
  {"thread_id": "msg_1", "subject": "Foreman trial 2", "author": {"kind": "agent", "host": "claude-code", "session": "s-one"},
   "questions": {"open": 1, "picked": 0, "prompt": "Should the queue row show this question?"}, "waiting_since": "2026-12-03T12:15:57.775Z"}]},
 {"id": "quiet", "label": "Quiet", "threads": [
  {"thread_id": "msg_0", "subject": "Answered", "author": {"kind": "agent", "session": "s-one"},
   "questions": {"open": 0, "prompt": null}, "waiting_since": null},
  {"thread_id": "msg_9", "subject": "Elsewhere", "author": {"kind": "agent", "session": "../s-one"},
   "questions": {"open": 1, "prompt": "Where?"}, "waiting_since": null}]}]}`

// useInbox puts an Inbox that lists threads in place of the one that runs on this Mac, and
// returns its address.
func useInbox(t *testing.T, threads string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The Inbox refuses a request from another page, which is what an Origin says it is.
		if r.URL.Path != "/api/inbox/threads" || r.URL.Query().Get("archived") != "exclude" || r.Header.Get("Origin") != "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, threads)
	}))
	old := inboxRegistry
	inboxRegistry = filepath.Join(t.TempDir(), "inbox", "inbox.json")
	registry, _ := json.Marshal(map[string]any{"v": 1, "pid": 1, "url": srv.URL + "/"})
	putLines(t, inboxRegistry, string(registry))
	t.Cleanup(func() {
		srv.Close()
		inboxRegistry = old
		setInbox(nil)
	})
	return srv.URL
}

// The Inbox's threads with an open question are what waits on me, the longest wait first; no
// Inbox, or one that is gone, leaves nothing.
func TestReadInbox(t *testing.T) {
	url := useInbox(t, inboxThreads)
	since := time.Date(2026, 12, 3, 12, 15, 57, 775e6, time.UTC)
	want := []inboxAsk{
		{Thread: "msg_1", Prompt: "Should the queue row show this question?", Open: 1, Since: since, URL: url + "/#thread=msg_1", session: "s-one"},
		{Thread: "msg_2", Prompt: "Which port does the server take?", Open: 2, Since: time.Date(2026, 12, 3, 12, 20, 0, 0, time.UTC), URL: url + "/#thread=msg_2", session: "s-two"},
	}
	if got := readInbox(); !slices.Equal(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	putLines(t, inboxRegistry, `{"v": 1, "url": "http://127.0.0.1:1/"}`)
	if got := readInbox(); got != nil {
		t.Errorf("an Inbox that is gone: got %+v", got)
	}
	if err := os.Remove(inboxRegistry); err != nil {
		t.Fatal(err)
	}
	if got := readInbox(); got != nil {
		t.Errorf("no Inbox: got %+v", got)
	}
}

// A question an agent has open in the Inbox puts its row under needs you, with the question, and
// i opens its thread; x sets it aside until the agent asks again.
func TestQueueShowsInboxQuestions(t *testing.T) {
	useFakeRex(t)
	tempState(t)
	tempHome(t)
	t.Setenv("REX_BLOCK", "")
	var opened []string
	oldOpen := openURL
	openURL = func(u string) { opened = append(opened, u) }
	t.Cleanup(func() { openURL = oldOpen })
	url := useInbox(t, inboxThreads)

	// A task's directory is its agent's alone; a dispatch with no worktree shares the checkout.
	task, checkout := filepath.Join(home, "tasks", "task-1"), filepath.Join(home, "w", "app")
	if err := os.MkdirAll(filepath.Join(checkout, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	putLines(t, filepath.Join(claudeProjectDir(task), "s-one.jsonl"), "{}")
	putLines(t, filepath.Join(claudeProjectDir(checkout), "s-two.jsonl"), "{}")
	state, err := updateState(func(s *State) {
		s.Dispatched["task:1"] = Dispatched{Dir: task, Session: "s1", Title: "A trial"}
		s.Dispatched["FLD-2"] = Dispatched{Dir: checkout, Session: "s2"}
	})
	if err != nil {
		t.Fatal(err)
	}
	q := &queueModel{details: map[string][]string{}, width: 100, height: 30, state: state,
		sessions: []rexSession{{ID: "s1", Label: "task-1", State: "done"}, {ID: "s2", Label: "fld-2", State: "idle"}}}
	item := func(key string) queueItem {
		t.Helper()
		it, err := findItem(q.all, key)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}

	q.rebuild()
	if it := item("task:1"); it.Group != idle || len(it.Inbox) != 0 {
		t.Errorf("before the Inbox is read: group %s, %d questions", groupNames[it.Group], len(it.Inbox))
	}
	setInbox(readInbox())
	q.rebuild()
	it, _ := q.current()
	if it.Key != "task:1" || it.Group != needsYou || len(it.Inbox) != 1 || it.Inbox[0].Thread != "msg_1" {
		t.Fatalf("the first row = %s under %s, asking %+v; want task:1 under needs you, asking in msg_1", it.Key, groupNames[it.Group], it.Inbox)
	}
	if other := item("FLD-2"); other.Group != idle || len(other.Inbox) != 0 {
		t.Errorf("a dispatch in a main checkout: group %s, asking %+v; want idle, with no question", groupNames[other.Group], other.Inbox)
	}
	rows := strings.Join(q.render(98, 29), "\n")
	for _, want := range []string{"asks in the Inbox", "Should the queue row show this question?", "i opens its thread"} {
		if !strings.Contains(rows, want) {
			t.Errorf("the rows lack %q:\n%s", want, rows)
		}
	}
	if keys := q.keys(); !strings.Contains(keys, "i open its Inbox thread") {
		t.Errorf("the keys lack i: %q", keys)
	}
	if text := strings.Join(itemDetail(it), "\n"); !strings.Contains(text, "# Asks in the Plannotator Inbox") || !strings.Contains(text, url+"/#thread=msg_1") {
		t.Errorf("the whole text lacks the question and its thread:\n%s", text)
	}
	if record := itemRecords(q.all)["task-1"]; !strings.Contains(record, "state=blocked") || !strings.Contains(record, "kind=question") {
		t.Errorf("its record for Rex = %q; want blocked on a question", record)
	}
	if b, _ := json.Marshal(agentInfoOf(it, q.state)); !strings.Contains(string(b), `"inbox":[{"thread":"msg_1","prompt":"Should the queue row show this question?","open":1,`) {
		t.Errorf("agents --json lacks the question: %s", b)
	}

	press := func(k rune) {
		if cmd := q.input(tea.KeyPressMsg{Code: k, Text: string(k)}); cmd != nil {
			cmd()
		}
	}
	press('i')
	if want := []string{url + "/#thread=msg_1"}; !slices.Equal(opened, want) {
		t.Errorf("i opened %v; want %v", opened, want)
	}
	q.input(tea.KeyPressMsg{Code: tea.KeyDown})
	press('i')
	if on, _ := q.current(); on.Key != "FLD-2" || len(opened) != 1 || !strings.Contains(q.status, "asks nothing") {
		t.Errorf("i on an agent that asks nothing: on %s, opened %v, status %q", on.Key, opened, q.status)
	}

	q.input(tea.KeyPressMsg{Code: tea.KeyUp})
	press('x')
	if it := item("task:1"); it.Group != idle || len(it.Inbox) != 1 {
		t.Errorf("after x: group %s, %d questions; want idle, the question still open", groupNames[it.Group], len(it.Inbox))
	}
	if _, what := itemLabel(item("task:1")); strings.Contains(what, "Inbox") {
		t.Errorf("after x its row still reads %q", what)
	}
	later := readInbox()
	later[0].Since = later[0].Since.Add(time.Hour)
	setInbox(later)
	q.rebuild()
	if it := item("task:1"); it.Group != needsYou {
		t.Errorf("asked again: group %s; want needs you", groupNames[it.Group])
	}
	setInbox(nil)
	q.rebuild()
	if it := item("task:1"); it.Group != idle {
		t.Errorf("answered: group %s; want idle", groupNames[it.Group])
	}
}
