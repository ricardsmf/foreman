package github_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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

// When a PR asked for my review: of me by name, else of my team, else since it was made.
func TestAskedAt(t *testing.T) {
	for _, tc := range []struct{ name, events, want string }{
		{"by name", `{"createdAt":"2026-12-18T10:00:00Z","requestedReviewer":{"login":"Me"}},{"createdAt":"2026-12-19T10:00:00Z","requestedReviewer":{"slug":"fld"}}`, "2026-12-18T10:00:00Z"},
		{"again", `{"createdAt":"2026-12-18T10:00:00Z","requestedReviewer":{"login":"me"}},{"createdAt":"2026-12-20T10:00:00Z","requestedReviewer":{"login":"me"}}`, "2026-12-20T10:00:00Z"},
		{"of my team, then someone else", `{"createdAt":"2026-12-18T10:00:00Z","requestedReviewer":{"slug":"fld"}},{"createdAt":"2026-12-19T10:00:00Z","requestedReviewer":{"login":"ana"}}`, "2026-12-18T10:00:00Z"},
		{"unsaid", `{"createdAt":"2026-12-19T10:00:00Z","requestedReviewer":null}`, "2026-12-17T10:00:00Z"},
	} {
		var p github.PrNode
		if err := json.Unmarshal([]byte(`{"createdAt":"2026-12-17T10:00:00Z","timelineItems":{"nodes":[`+tc.events+`]}}`), &p); err != nil {
			t.Fatal(err)
		}
		if got := p.AskedAt("me").Format(time.RFC3339); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// A comment stays where the diff shows its line, on the side it names; another goes to the body.
func TestReviewDraftOnDiff(t *testing.T) {
	const diff = `diff --git a/a.ts b/a.ts
--- a/a.ts
+++ b/a.ts
@@ -10,3 +10,4 @@ func x
 ten
-eleven
+--- a/not-a-file
+twelve
 thirteen
\ No newline at end of file
diff --git a/gone.ts b/gone.ts
--- a/gone.ts
+++ /dev/null
@@ -1 +0,0 @@
-only
`
	d := github.ReviewDraft{Body: "Fine.", Comments: []github.ReviewComment{
		{Path: "a.ts", Line: 12, StartLine: 11, Body: "both"},
		{Path: "a.ts", Line: 13, StartLine: 2, Body: "context"},
		{Path: "a.ts", Line: 11, Side: "left", Body: "removed"},
		{Path: "gone.ts", Line: 1, Side: "LEFT", Body: "deleted"},
		{Path: "a.ts", Line: 14, Body: "past the hunk"},
		{Path: "b.ts", Line: 1, Body: "another file"},
	}}.OnDiff(diff)
	var got []string
	for _, c := range d.Comments {
		got = append(got, c.Body+" "+c.Side)
	}
	if want := "both RIGHT, context RIGHT, removed LEFT, deleted LEFT"; strings.Join(got, ", ") != want {
		t.Errorf("on the diff: %q, want %s", got, want)
	}
	if d.Comments[0].StartLine != 11 || d.Comments[1].StartLine != 0 {
		t.Errorf("starts at %d and %d", d.Comments[0].StartLine, d.Comments[1].StartLine)
	}
	if want := "Fine.\n\nOn lines outside the diff:\n\n- `a.ts:14`: past the hunk\n- `b.ts:1`: another file"; d.Body != want {
		t.Errorf("body %q, want %q", d.Body, want)
	}
}
