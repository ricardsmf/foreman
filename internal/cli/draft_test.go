package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"foreman/internal/config"
	"foreman/internal/dispatch"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// fakeGh puts a gh on PATH that answers a PR's view, lists pending as my pending review and keeps
// what is posted in the file it returns.
func fakeGh(t *testing.T, pending string) (posted string) {
	t.Helper()
	bin := t.TempDir()
	posted = filepath.Join(bin, "posted.json")
	testkit.WriteFile(t, filepath.Join(bin, "gh"), `#!/bin/sh
case "$*" in
"pr view"*) echo '{"url":"https://github.com/o/app/pull/7","headRefName":"li/x","baseRefName":"main"}' ;;
"api --paginate"*) printf %s '`+pending+`' ;;
"api --method POST repos/o/app/pulls/7/reviews --input -") cat > "`+posted+`"; echo '{"html_url":"https://x/7#r1"}' ;;
*) echo "gh $*" >&2; exit 1 ;;
esac
`)
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return posted
}

// A review's agent leaves its findings on the PR as a pending review, which nothing submits, and
// only when I dispatched it for that and have none pending there.
func TestDraftReview(t *testing.T) {
	testkit.TempState(t)
	root := t.TempDir()
	oldRoots, oldPrRoots := paths.RepoRoots, config.PrRoots
	paths.RepoRoots, config.PrRoots = []string{root}, []string{root}
	t.Cleanup(func() { paths.RepoRoots, config.PrRoots = oldRoots, oldPrRoots })
	repo := filepath.Join(root, "app")
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "remote", "add", "origin", "https://github.com/o/app.git")
	testkit.WriteFile(t, filepath.Join(repo, "a.txt"), "one\n")
	testkit.Git(t, repo, "add", ".")
	testkit.Git(t, repo, "commit", "-q", "-m", "base")
	testkit.Git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	testkit.WriteFile(t, filepath.Join(repo, "a.txt"), "one\ntwo\n")
	testkit.Git(t, repo, "commit", "-q", "-am", "the PR")
	testkit.MarkDispatched(t, "app#7", repo)
	testkit.WriteFile(t, dispatch.DraftFile("app#7"), `{"body":"Fine.","comments":[{"path":"a.txt","line":2,"body":"Why two?"},{"path":"a.txt","line":9,"body":"Elsewhere"}]}`)
	posted := fakeGh(t, "")

	argv := []string{"--key", "app#7"}
	if err := RunDraftReview(argv, io.Discard); err == nil || !strings.Contains(err.Error(), "wasn't dispatched to draft") {
		t.Errorf("a review I didn't ask a draft of: %v", err)
	}
	if _, err := state.Update(func(s *state.State) { s.Change("app#7", func(d *state.Dispatched) { d.Drafts = true }) }); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := RunDraftReview(argv, &out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(posted)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if event, submits := got["event"]; submits || got["commit_id"] != testkit.Git(t, repo, "rev-parse", "HEAD") || len(got["comments"].([]any)) != 1 ||
		!strings.Contains(got["body"].(string), "`a.txt:9`: Elsewhere") {
		t.Errorf("posted %s, event %v", b, event)
	}
	if !strings.Contains(out.String(), "pending review on app#7 with 1 comment") || state.Load().Dispatched["app#7"].Drafted != "https://x/7#r1" {
		t.Errorf("said %q, recorded %q", out.String(), state.Load().Dispatched["app#7"].Drafted)
	}
	if evs := testkit.EventsOf(testkit.LoggedEvents(t), "review-drafted"); len(evs) != 1 {
		t.Errorf("logged %v", evs)
	}

	posted = fakeGh(t, "https://x/7#r0")
	if err := RunDraftReview(argv, io.Discard); err == nil || !strings.Contains(err.Error(), "pending on app#7 already") {
		t.Errorf("with one pending: %v", err)
	}
	if paths.Exists(posted) {
		t.Error("it posted over my pending review")
	}
}

// Between two loads of the PRs the agents are listed with those last loaded.
func TestAgentsWithLastPrs(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	old := openPrs
	t.Cleanup(func() { openPrs = old })
	openPrs = func() ([]github.Pr, bool, error) {
		return []github.Pr{{Key: "app#7", Requested: true, Assignee: "ana", Since: time.Now()}}, false, nil
	}
	list := func(argv ...string) string {
		t.Helper()
		var out strings.Builder
		if err := RunAgents(argv, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := list("--last-prs"); got != "" {
		t.Errorf("before any load: %q", got)
	}
	want := list("--prs", "--upkeep")
	if !strings.HasPrefix(want, "owed       app#7") {
		t.Errorf("loaded: %q", want)
	}
	openPrs = func() ([]github.Pr, bool, error) { t.Error("asked GitHub"); return nil, false, nil }
	if got := list("--last-prs"); got != want {
		t.Errorf("last loaded: %q, want %q", got, want)
	}
	if got := list(); got != "" {
		t.Errorf("without PRs: %q", got)
	}
	if err := RunAgents([]string{"--prs", "--last-prs"}, io.Discard); err == nil {
		t.Error("took both")
	}
}
