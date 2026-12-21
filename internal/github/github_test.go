package github_test

import (
	"strings"
	"testing"

	"foreman/internal/github"
	"foreman/internal/github/githubtest"
)

func TestJiraKey(t *testing.T) {
	v := &github.PrView{HeadRefName: "li/fld-1675-feedback"}
	if got := github.JiraKey(github.Pr{Summary: "Fix reports"}, v); got != "FLD-1675" {
		t.Errorf("key from branch = %q", got)
	}
	if got := github.JiraKey(github.Pr{Summary: "[OO-12] Fix"}, v); got != "OO-12" {
		t.Errorf("title wins over branch: %q", got)
	}
	if got := github.JiraKey(github.Pr{Summary: "Bump deps"}, nil); got != "" {
		t.Errorf("no key = %q", got)
	}
}

func TestChecks(t *testing.T) {
	var v github.PrView
	if github.Checks(v) != nil {
		t.Fatal("no checks should give no section")
	}
	v.StatusCheckRollup = []struct {
		Name       string `json:"name"`
		Context    string `json:"context"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		State      string `json:"state"`
	}{
		{Name: "lint", Conclusion: "SUCCESS"},
		{Name: "test", Conclusion: "FAILURE"},
		{Context: "deploy", State: "PENDING"},
	}
	got := strings.Join(github.Checks(v), "\n")
	for _, want := range []string{"✗ **test** failure", "● deploy running", "1/3 passed"} {
		if !strings.Contains(got, want) {
			t.Errorf("checks missing %q:\n%s", want, got)
		}
	}
}

func TestDiscussionMarkdown(t *testing.T) {
	md := github.DiscussionMarkdown(githubtest.Discussion(t))
	for _, want := range []string{
		"**ana** (2026-11-10), changes requested:\n\n> Needs tests.\n>\n> ## Also\n> rename it",
		"### `src/a.ts:12`\n\n**ana** (d1):\n\n> Off by one\n\n**li** (d2):\n\n> Why?",
		"### `src/b.ts:4` (outdated: the code moved since)",
		"_1 resolved threads left out._",
		"## Conversation\n\n**ghost** (2026-11-11):\n\n> ping",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("lacks %q:\n%s", want, md)
		}
	}
	for _, unwanted := range []string{"Done already", "bo", "commented"} {
		if strings.Contains(md, unwanted) {
			t.Errorf("shows %q:\n%s", unwanted, md)
		}
	}
	if md := github.DiscussionMarkdown(github.PrDiscussion{}); !strings.Contains(md, "## Unresolved review threads\n\n_None._") {
		t.Errorf("an empty discussion:\n%s", md)
	}
}
