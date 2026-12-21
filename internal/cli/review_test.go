package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/paths"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// foreman dispatch --review puts a reviewer on the commits an agent made since its dispatch,
// as a task in a worktree of its own at the head of that work.
func TestDispatchReviewsUnpushedWork(t *testing.T) {
	rex := rextest.Use(t)
	testkit.TempState(t)
	root := t.TempDir()
	oldRoots := paths.RepoRoots
	paths.RepoRoots = []string{root}
	t.Cleanup(func() { paths.RepoRoots = oldRoots })
	origin, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "tool")
	testkit.Git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "remote", "add", "origin", origin)
	testkit.Git(t, repo, "push", "-q", "origin", "main")
	if err := RunDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	work := repo + "-task-1"
	if err := RunDispatch([]string{"--review", "task:tool-1", "--agent", "claude"}); err == nil || !strings.Contains(err.Error(), "no commit since it was dispatched") {
		t.Errorf("a review of work with no commit: %v", err)
	}
	testkit.Git(t, work, "commit", "-q", "--allow-empty", "-m", "add the flag")
	head := testkit.Git(t, work, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(state.EvidenceDir("task:tool-1"), "report.md"), []byte("# Added\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The key in any case, as the other commands take it.
	if err := RunDispatch([]string{"--review", "TASK:tool-1", "--agent", "claude", "look", "at", "the", "parsing"}); err != nil {
		t.Fatal(err)
	}
	d, ok := state.Load().Dispatched["task:tool-2"]
	if !ok || d.Title != "Review task:tool-1: Add a flag" || d.Dir != repo+"-task-2" || d.StartedFrom != "" {
		t.Fatalf("the review's dispatch: %+v, %t", d, ok)
	}
	if got := testkit.Git(t, d.Dir, "rev-parse", "HEAD"); got != head || testkit.Git(t, d.Dir, "branch", "--show-current") != "" {
		t.Errorf("the review's worktree is on %s; want the work's head %s, detached", got, head)
	}
	if _, started := rex.Cmds["task-tool-2-review-task-tool"]; !started {
		t.Errorf("sessions started: %v", rex.Cmds)
	}
	b, err := os.ReadFile(agents.PromptFile("task:tool-2"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`# task:tool-2: "Review task:tool-1: Add a flag"`,
		"reviewing what an agent did on task:tool-1, before any of it is pushed. Do not change it.",
		"..HEAD`, the 1 commit it made since it was dispatched.",
		"What it was asked: `" + agents.PromptFile("task:tool-1") + "`.",
		"What it says it did: `" + filepath.Join(state.EvidenceDir("task:tool-1"), "report.md") + "`.",
		"## Extra context from me\n\nlook at the parsing",
		"Do not commit, push, or message the agent.",
		state.EvidenceDir("task:tool-2") + "/report.md",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the review's prompt lacks %q:\n%s", want, b)
		}
	}
	// What --review doesn't take.
	_, _ = state.Update(func(s *state.State) { s.Dispatched["tool#3"] = state.Dispatched{Dir: work} })
	for _, bad := range [][]string{
		{"--review", "task:tool-9"}, {"--review", "tool#3"}, {"--review", "task:tool-1", "--repo", "tool"},
		{"--review", "task:tool-1", "--ticket", "FLD-1"}, {"--review", "task:tool-1", "--title", "x"},
	} {
		if err := RunDispatch(append(bad, "--agent", "claude")); err == nil {
			t.Errorf("foreman dispatch %v: want an error", bad)
		}
	}
}
