package cli

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"foreman/internal/github"
	"foreman/internal/jira"
)

func TestTickets(t *testing.T) {
	old := searchTickets
	t.Cleanup(func() { searchTickets = old })
	asked := ""
	searchTickets = func(jql string) ([]jira.Issue, bool, error) {
		asked = jql
		return []jira.Issue{{Key: "ABC-1", Summary: "[Reports App][Tests] fix the sync", Status: "To Do", Assignee: "Ana", Mine: true}}, true, nil
	}
	var out strings.Builder
	if err := RunTickets([]string{"--json", "abc"}, &out); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Tickets   []ticketInfo
		Truncated bool
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Tickets) != 1 || !got.Truncated || !strings.Contains(asked, "project = ABC") {
		t.Fatalf("asked %q, got %+v", asked, got)
	}
	if i := got.Tickets[0]; i.Title != "Fix the sync" || strings.Join(i.Tags, ",") != "Reports App,Tests" || !i.Mine || !strings.HasSuffix(i.URL, "/browse/ABC-1") {
		t.Errorf("%+v", i)
	}
	searchTickets = func(string) ([]jira.Issue, bool, error) { return nil, false, errors.New("signed out") }
	if err := RunTickets(nil, io.Discard); err == nil || !strings.Contains(err.Error(), "Jira: signed out") {
		t.Errorf("a failed search: %v", err)
	}
}

func TestPrs(t *testing.T) {
	old := openPrs
	t.Cleanup(func() { openPrs = old })
	openPrs = func() ([]github.Pr, bool, error) {
		return []github.Pr{{Key: "app#7", Summary: "fix: [ABC-1] the sync", Assignee: "ana", Requested: true, Status: "review", URL: "https://x/7"}}, false, nil
	}
	var out strings.Builder
	if err := RunPrs([]string{"--json"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"key": "app#7"`, `"title": "The sync"`, `"requested": true`, `"author": "ana"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %s in %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "since") {
		t.Errorf("a PR with no date gives one: %s", out.String())
	}
}

func TestShowTicket(t *testing.T) {
	old := ticketText
	t.Cleanup(func() { ticketText = old })
	ticketText = func(key string) (string, error) { return "# " + key, nil }
	var out strings.Builder
	if err := RunShow([]string{"abc-1"}, &out); err != nil || out.String() != "# ABC-1\n" {
		t.Errorf("%q, %v", out.String(), err)
	}
	if err := RunShow([]string{"app#x"}, io.Discard); err == nil {
		t.Error("app#x names no PR")
	}
}
