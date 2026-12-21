package place

import (
	"path/filepath"
	"testing"

	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/testkit"
)

// Without a recorded start, or with one the repo no longer has, the diff starts where the branch
// forked from its upstream.
func TestDiffFromFallsBackToTheMergeBase(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "branch", "rf/fld-6-thing")
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "develop moves on")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	cwd, _, err := git.PrepareWorktree(repo, repo+"-fld-6", jira.Issue{Key: "FLD-6", Summary: "Thing"}, "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	fork := testkit.Git(t, cwd, "rev-parse", "HEAD")
	testkit.Git(t, cwd, "commit", "-q", "--allow-empty", "-m", "work")

	for name, started := range map[string]string{
		"none recorded": "",
		"gone":          "0123456789abcdef0123456789abcdef01234567",
	} {
		if got := DiffFrom(cwd, false, started); got != fork {
			t.Errorf("%s: diffFrom = %s, want the merge-base with the upstream %s", name, got, fork)
		}
	}
}
