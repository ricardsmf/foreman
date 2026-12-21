package jira_test

import (
	"context"
	"strings"
	"testing"

	"foreman/internal/config"
	"foreman/internal/jira/jiratest"
)

func TestTransitionPayload(t *testing.T) {
	// transitionJiraIssue's reply isn't decoded: a write that worked mustn't fail on its wording.
	j, f := jiratest.New(t, func(string, map[string]any) (string, bool) { return "Transitioned FLD-1 to IN REVIEW", false })
	if err := j.Transition(context.Background(), "FLD-1", "101"); err != nil {
		t.Fatal(err)
	}
	sent := f.Sent("transitionJiraIssue")
	if len(sent) != 1 {
		t.Fatalf("sent %d transitions, want 1", len(sent))
	}
	jiratest.SameJSON(t, sent[0], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-1","transitionId":"101"}`)
}

func TestAssignPayload(t *testing.T) {
	j, f := jiratest.New(t, func(string, map[string]any) (string, bool) { return `{"key":"FLD-1"}`, false })
	ctx := context.Background()
	if err := j.Assign(ctx, "FLD-1", "acc-ana"); err != nil {
		t.Fatal(err)
	}
	if err := j.Assign(ctx, "FLD-1", ""); err != nil {
		t.Fatal(err)
	}
	sent := f.Sent("editJiraIssue")
	if len(sent) != 2 {
		t.Fatalf("sent %d edits, want 2", len(sent))
	}
	jiratest.SameJSON(t, sent[0], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-1","fields":{"assignee":{"accountId":"acc-ana"}}}`)
	// Unassigning sends an explicit null, which is how editJiraIssue clears a field.
	jiratest.SameJSON(t, sent[1], `{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-1","fields":{"assignee":null}}`)
}

func TestWriteErrorIsReported(t *testing.T) {
	j, _ := jiratest.New(t, func(string, map[string]any) (string, bool) { return "Transition 999 is not valid", true })
	err := j.Transition(context.Background(), "FLD-1", "999")
	if err == nil || !strings.Contains(err.Error(), "Transition 999 is not valid") {
		t.Fatalf("err = %v, want Jira's message", err)
	}
}

func TestPickListPayloads(t *testing.T) {
	j, f := jiratest.New(t, func(tool string, args map[string]any) (string, bool) {
		switch args["name"] {
		case "listJiraIssueTransitions":
			return jiratest.TransitionsReply, false
		case "listJiraIssueAssignableUsers":
			return jiratest.UsersReply, false
		case "getJiraCurrentUser":
			return jiratest.MeReply, false
		}
		return "unexpected " + tool, true
	})
	ctx := context.Background()
	ts, err := j.Transitions(ctx, "FLD-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 4 || ts[1].ID != "101" || ts[1].To.Name != "IN REVIEW" || ts[1].To.StatusCategory.Key != "indeterminate" {
		t.Errorf("transitions = %+v", ts)
	}
	users, err := j.AssignableUsers(ctx, "FLD-1", " ana ")
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[1].AccountID != "acc-ana" {
		t.Errorf("users = %+v, want the two active ones", users)
	}
	if _, err := j.AssignableUsers(ctx, "FLD-1", ""); err != nil {
		t.Fatal(err)
	}
	me, err := j.CurrentUser(ctx)
	if err != nil || me.AccountID != "acc-me" || me.DisplayName != "Ricardo Ferreira" {
		t.Errorf("currentUser = %+v, %v", me, err)
	}

	sent := f.Sent("executeRead")
	if len(sent) != 4 {
		t.Fatalf("sent %d reads, want 4", len(sent))
	}
	jiratest.SameJSON(t, sent[0], `{"cloudId":"`+config.CloudID+`","name":"listJiraIssueTransitions","inputs":{"cloudId":"`+config.CloudID+`","issueIdOrKey":"FLD-1"}}`)
	jiratest.SameJSON(t, sent[1], `{"cloudId":"`+config.CloudID+`","name":"listJiraIssueAssignableUsers","inputs":{"cloudId":"`+config.CloudID+`","issueKey":"FLD-1","query":"ana"}}`)
	jiratest.SameJSON(t, sent[2], `{"cloudId":"`+config.CloudID+`","name":"listJiraIssueAssignableUsers","inputs":{"cloudId":"`+config.CloudID+`","issueKey":"FLD-1"}}`)
	jiratest.SameJSON(t, sent[3], `{"cloudId":"`+config.CloudID+`","name":"getJiraCurrentUser","inputs":{"cloudId":"`+config.CloudID+`"}}`)
}
