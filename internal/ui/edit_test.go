package ui

import (
	"encoding/json"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/config"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/jira/jiratest"
	"foreman/internal/tui"
)

func TestTransitionItems(t *testing.T) {
	var data struct {
		Data struct {
			Transitions []jira.Transition `json:"transitions"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(jiratest.TransitionsReply), &data); err != nil {
		t.Fatal(err)
	}
	items := transitionItems(data.Data.Transitions)
	want := []pickItem{
		{id: "21", value: "IN PROGRESS", category: "In Progress", search: "In Progress"},
		{id: "101", value: "IN REVIEW", category: "In Progress", note: "via Send to review", search: "Send to review"},
		{id: "201", value: "BLOCKED", category: "Blocked", search: "Blocked"},
		{id: "31", value: "DONE", category: "Done", search: "Done"},
	}
	if len(items) != len(want) {
		t.Fatalf("items = %+v", items)
	}
	for n := range want {
		if items[n] != want[n] {
			t.Errorf("item %d = %+v, want %+v", n, items[n], want[n])
		}
	}
}

var ctrlW = tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl}

var ctrlY = tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}

var enter = tea.KeyPressMsg{Code: tea.KeyEnter}

var down = tea.KeyPressMsg{Code: tea.KeyDown}

func typed(s string) tea.KeyPressMsg { return tea.KeyPressMsg{Code: rune(s[0]), Text: s} }

// press sends the key to the board and returns the picker's command, which the test runs itself.
func press(t *testing.T, m *Board, k tea.KeyPressMsg) tea.Cmd {
	t.Helper()
	if m.picker != nil {
		return m.pickerInput(k)
	}
	return m.boardInput(k)
}

func boardOn(j *jira.Jira, issues ...jira.Issue) *Board {
	m := &Board{Jira: j, Details: map[string][]string{}, DetailOK: map[string]bool{}, InFlight: map[ViewKind]bool{}}
	for _, i := range issues {
		m.issues = append(m.issues, issueRow(i))
	}
	return m
}

// searchReply answers the read-back of one ticket, and the search for which of them are mine.
func searchReply(args map[string]any, status, category, assignee string, mine bool) string {
	jql, _ := args["jql"].(string)
	if strings.Contains(jql, "currentUser()") {
		if !mine {
			return `{"issues":[],"isLast":true}`
		}
		return `{"issues":[{"key":"FLD-2","fields":{"summary":"Second"}}],"isLast":true}`
	}
	who := "null"
	if assignee != "" {
		who = `{"displayName":"` + assignee + `"}`
	}
	return `{"issues":[{"key":"FLD-2","fields":{"summary":"Second","status":{"name":"` + status +
		`","statusCategory":{"name":"` + category + `"}},"assignee":` + who + `}}],"isLast":true}`
}

func TestBoardChangesStatus(t *testing.T) {
	j, f := jiratest.New(t, func(tool string, args map[string]any) (string, bool) {
		switch tool {
		case "executeRead":
			return jiratest.TransitionsReply, false
		case "transitionJiraIssue":
			return "ok", false
		case "searchJiraIssuesUsingJql":
			return searchReply(args, "IN REVIEW", "In Progress", "Ana Lopes", false), false
		}
		return "unexpected " + tool, true
	})
	m := boardOn(j, jira.Issue{Key: "FLD-1", Status: "TO DO"}, jira.Issue{Key: "FLD-2", Summary: "Second", Status: "TO DO", Category: "To Do", Assignee: "Ana Lopes"})
	m.cursor = 1
	m.Details["FLD-2"] = []string{"# FLD-2: Second", "Status: TO DO"}

	cmd := press(t, m, ctrlW)
	if m.picker == nil || m.picker.kind != pickStatus || m.picker.row.Key != "FLD-2" {
		t.Fatalf("picker = %+v", m.picker)
	}
	m.Update(cmd())
	for _, k := range []tea.KeyPressMsg{typed("r"), typed("e"), typed("v")} {
		press(t, m, k)
	}
	if got := m.choices(); len(got) != 1 || got[0].value != "IN REVIEW" {
		t.Fatalf("choices for %q = %+v", m.picker.query, got)
	}
	cmd = press(t, m, enter)
	if !m.picker.busy {
		t.Fatal("the picker isn't busy while the write runs")
	}
	m.Update(cmd())

	sent := f.Sent("transitionJiraIssue")
	if len(sent) != 1 {
		t.Fatalf("sent %d transitions", len(sent))
	}
	jiratest.SameJSON(t, sent[0], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-2","transitionId":"101"}`)
	if m.picker != nil {
		t.Error("the picker stayed open")
	}
	row := m.issues[1]
	if row.Key != "FLD-2" || row.Status != "IN REVIEW" || row.Category != "In Progress" || row.Issue.Status != "IN REVIEW" {
		t.Errorf("row = %+v", row)
	}
	if _, cached := m.Details["FLD-2"]; cached {
		t.Error("the detail still shows the old status")
	}
	if m.StatusColor != tui.Green || !strings.Contains(m.status, "FLD-2 is IN REVIEW") {
		t.Errorf("status = %q", m.status)
	}
}

func TestBoardChangeErrorStaysOnRow(t *testing.T) {
	j, f := jiratest.New(t, func(tool string, args map[string]any) (string, bool) {
		if tool == "executeRead" {
			return jiratest.TransitionsReply, false
		}
		return "You do not have permission to transition this issue", true
	})
	m := boardOn(j, jira.Issue{Key: "FLD-2", Status: "TO DO", Category: "To Do"})
	m.Update(press(t, m, ctrlW)())
	m.Update(press(t, m, enter)())
	if len(f.Sent("searchJiraIssuesUsingJql")) != 0 {
		t.Error("read the ticket back after a failed write")
	}
	if m.issues[0].Status != "TO DO" {
		t.Errorf("row status = %q after a failed write", m.issues[0].Status)
	}
	if m.StatusColor != tui.Red || !strings.Contains(m.status, "FLD-2: changing the status") || !strings.Contains(m.status, "permission") {
		t.Errorf("status = %q", m.status)
	}
	if m.picker == nil || m.picker.busy {
		t.Errorf("picker = %+v, want it open to try again", m.picker)
	}
}

func TestBoardChangesAssignee(t *testing.T) {
	var queries []string
	j, f := jiratest.New(t, func(tool string, args map[string]any) (string, bool) {
		switch tool {
		case "executeRead":
			if args["name"] == "getJiraCurrentUser" {
				return jiratest.MeReply, false
			}
			in, _ := args["inputs"].(map[string]any)
			q, _ := in["query"].(string)
			queries = append(queries, q)
			return jiratest.UsersReply, false
		case "editJiraIssue":
			return `{"key":"FLD-2"}`, false
		case "searchJiraIssuesUsingJql":
			return searchReply(args, "TO DO", "To Do", "Ricardo Ferreira", true), false
		}
		return "unexpected " + tool, true
	})
	m := boardOn(j, jira.Issue{Key: "FLD-2", Summary: "Second", Status: "TO DO", Category: "To Do", Assignee: "Ana Lopes"})

	m.Update(press(t, m, ctrlY)())
	got := m.choices()
	// Me first, then unassigned, then the rest without me twice and without inactive accounts.
	if len(got) != 3 || !got[0].me || got[0].id != "acc-me" || got[1].id != "" || got[1].note != "unassigned" || got[2].id != "acc-ana" {
		t.Fatalf("choices = %+v", got)
	}

	// Typing asks Jira once it pauses; the search's result only counts while it is the latest.
	press(t, m, typed("a"))
	tick := press(t, m, typed("n"))
	if tick == nil {
		t.Fatal("typing doesn't search")
	}
	if cmd, _ := m.pickerUpdate(pickSearchMsg{seq: m.picker.seq - 1}); cmd != nil {
		t.Error("an older keystroke's search ran")
	}
	cmd, _ := m.pickerUpdate(pickSearchMsg{seq: m.picker.seq})
	m.Update(cmd())
	if queries[len(queries)-1] != "an" {
		t.Errorf("searched %q, want the query", queries)
	}
	if got := m.choices(); len(got) != 1 || got[0].id != "acc-ana" {
		t.Errorf("choices for %q = %+v", m.picker.query, got)
	}

	// Back to an empty query: me is one key away.
	press(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	press(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m.Update(press(t, m, enter)())
	sent := f.Sent("editJiraIssue")
	if len(sent) != 1 {
		t.Fatalf("sent %d edits", len(sent))
	}
	jiratest.SameJSON(t, sent[0], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-2","fields":{"assignee":{"accountId":"acc-me"}}}`)
	row := m.issues[0]
	if row.Assignee != "Ricardo Ferreira" || !row.isMine() {
		t.Errorf("row = %+v, mine %v", row, row.isMine())
	}
	if !strings.Contains(m.status, "FLD-2 is assigned to Ricardo Ferreira") {
		t.Errorf("status = %q", m.status)
	}

	// Unassigning: the second choice.
	m.Update(press(t, m, ctrlY)())
	press(t, m, down)
	m.Update(press(t, m, enter)())
	sent = f.Sent("editJiraIssue")
	jiratest.SameJSON(t, sent[len(sent)-1], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-2","fields":{"assignee":null}}`)
}

func TestPickerIsForTickets(t *testing.T) {
	m := &Board{Tab: Prs, prs: []Row{prRow(github.Pr{Key: "repo#1"})}}
	if cmd := press(t, m, ctrlW); cmd != nil || m.picker != nil {
		t.Error("the status picker opened on a PR")
	}
}
