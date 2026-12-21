package git

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/testkit"
)

func TestTicketBranch(t *testing.T) {
	remotes := []string{
		"origin/develop",
		"origin/li/FLD-1675-live", // newest first
		"origin/li/FLD-1675-old",
		"origin/rf/fld-16750-other",
		"upstream/FLD-1676-fork",
		"origin/rf/fld-1676-mine",
	}
	for key, want := range map[string][]string{
		"FLD-1675": {"li/FLD-1675-live", "li/FLD-1675-old"},
		"FLD-1676": {"rf/fld-1676-mine"}, // not the fork's
		"FLD-167":  nil,                  // a prefix of another key
		"FLD-9999": nil,
	} {
		if got := ticketBranches(remotes, key); !slices.Equal(got, want) {
			t.Errorf("ticketBranches(%s) = %q, want %q", key, got, want)
		}
	}
}

func TestBaseBranch(t *testing.T) {
	for _, tc := range []struct {
		remotes    []string
		originHead string
		want       string
	}{
		{[]string{"origin/main", "origin/develop"}, "origin/main", "origin/develop"},
		{[]string{"origin/main", "origin/trunk"}, "origin/trunk", "origin/trunk"},
		{[]string{"origin/master"}, "", "origin/master"},
		{[]string{"origin/feature"}, "", ""},
	} {
		if got := BaseBranch(tc.remotes, tc.originHead); got != tc.want {
			t.Errorf("baseBranch(%v, %q) = %q, want %q", tc.remotes, tc.originHead, got, tc.want)
		}
	}
}

// TestPrepareWorktreeKeepsLocalCommits: an existing local ticket branch with unpushed commits is
// checked out as is, not reset to origin's.
func TestPrepareWorktreeKeepsLocalCommits(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "branch", "li/FLD-7-thing")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	testkit.Git(t, repo, "branch", "li/FLD-7-thing", "origin/li/FLD-7-thing")
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "unpushed")
	testkit.Git(t, repo, "branch", "-f", "li/FLD-7-thing", "HEAD")
	testkit.Git(t, repo, "reset", "-q", "--hard", "origin/develop")
	unpushed := testkit.Git(t, repo, "rev-parse", "li/FLD-7-thing")

	cwd := repo + "-fld-7"
	_, branch, err := PrepareWorktree(repo, cwd, jira.Issue{Key: "FLD-7", Summary: "Thing"}, "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if branch != "li/FLD-7-thing" {
		t.Errorf("branch = %q", branch)
	}
	if got := testkit.Git(t, cwd, "rev-parse", "HEAD"); got != unpushed {
		t.Errorf("worktree HEAD = %s, want the unpushed %s", got, unpushed)
	}
}

func TestPrepareWorktreeNewBranch(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "main", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, root, "clone", "-q", origin, repo)

	cwd := repo + "-fld-8"
	_, branch, err := PrepareWorktree(repo, cwd, jira.Issue{Key: "FLD-8", Summary: "New thing"}, "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if branch != "rf/fld-8-new-thing" {
		t.Errorf("branch = %q", branch)
	}
	if got, want := testkit.Git(t, cwd, "rev-parse", "HEAD"), testkit.Git(t, repo, "rev-parse", "origin/main"); got != want {
		t.Errorf("new branch starts at %s, want origin/main %s", got, want)
	}
}

// A ticket branch checked out in a worktree made by hand is worked on there; git won't check it out twice.
func TestPrepareWorktreeReusesTheBranchsWorktree(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "branch", "rf/fld-9-accents")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	byHand := filepath.Join(root, "repo-accents")
	testkit.Git(t, repo, "worktree", "add", "-q", "--track", "-b", "rf/fld-9-accents", byHand, "origin/rf/fld-9-accents")

	dir, branch, err := PrepareWorktree(repo, repo+"-fld-9", jira.Issue{Key: "FLD-9", Summary: "Accents"}, "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	// macOS temp dirs sit behind a symlink; git reports the resolved path.
	want, _ := filepath.EvalSymlinks(byHand)
	if got, _ := filepath.EvalSymlinks(dir); got != want || branch != "rf/fld-9-accents" {
		t.Errorf("got %s on %s, want %s on rf/fld-9-accents", dir, branch, byHand)
	}
	if paths.Exists(repo + "-fld-9") {
		t.Error("created a second worktree")
	}
}

// A worktree removed by hand, not through git, is still registered with its branch checked out:
// it isn't reused, and the branch gets a worktree again.
func TestPrepareWorktreeForgetsAGoneWorktree(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "branch", "rf/fld-9-accents")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	cwd := repo + "-fld-9"
	issue := jira.Issue{Key: "FLD-9", Summary: "Accents"}
	if _, _, err := PrepareWorktree(repo, cwd, issue, "", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(cwd); err != nil {
		t.Fatal(err)
	}
	dir, branch, err := PrepareWorktree(repo, cwd, issue, "", func(string) {})
	if err != nil || dir != cwd || branch != "rf/fld-9-accents" {
		t.Fatalf("got %s on %s, %v; want %s on rf/fld-9-accents", dir, branch, err, cwd)
	}
	if got := testkit.Git(t, cwd, "branch", "--show-current"); got != "rf/fld-9-accents" {
		t.Errorf("the new worktree is on %q", got)
	}
}

// A ticket branch that was never pushed outlives its worktree's cleanup: dispatching the ticket
// again checks it out with the agent's commits, whatever the ticket's summary reads by then.
func TestPrepareWorktreeTakesTheLocalTicketBranch(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "main", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	cwd := repo + "-fld-8"
	if _, _, err := PrepareWorktree(repo, cwd, jira.Issue{Key: "FLD-8", Summary: "New thing"}, "", func(string) {}); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, cwd, "commit", "-q", "--allow-empty", "-m", "the agent's work")
	work := testkit.Git(t, cwd, "rev-parse", "HEAD")
	testkit.Git(t, repo, "worktree", "remove", cwd)
	testkit.Git(t, repo, "branch", "rf/fld-80-other")

	dir, branch, err := PrepareWorktree(repo, cwd, jira.Issue{Key: "FLD-8", Summary: "Renamed since"}, "", func(string) {})
	if err != nil || dir != cwd || branch != "rf/fld-8-new-thing" {
		t.Fatalf("got %s on %s, %v; want %s on rf/fld-8-new-thing", dir, branch, err, cwd)
	}
	if got := testkit.Git(t, cwd, "rev-parse", "HEAD"); got != work {
		t.Errorf("HEAD = %s, want the agent's commit %s", got, work)
	}
}

// A ticket with several branches goes back to the one its worktree was last on: the one cleanup
// recorded, or the one git still lists for a worktree removed by hand. With neither, or once
// origin no longer has that branch, it takes the most recently committed.
func TestPrepareWorktreeGoesBackToItsBranch(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	// A day apart: branches committed in the same second sort by name.
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "branch", "rf/fld-4-page")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-02T00:00:00Z")
	testkit.Git(t, origin, "checkout", "-q", "-b", "rf/fld-4-page-docs")
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "docs")
	testkit.Git(t, origin, "checkout", "-q", "develop")
	testkit.Git(t, root, "clone", "-q", origin, repo)

	cwd, issue := repo+"-fld-4", jira.Issue{Key: "FLD-4", Summary: "Page"}
	on := func(what, last, want string) {
		t.Helper()
		if _, branch, err := PrepareWorktree(repo, cwd, issue, last, func(string) {}); err != nil || branch != want {
			t.Errorf("%s: on %q, %v; want %s", what, branch, err, want)
		}
	}
	on("nothing known", "", "rf/fld-4-page-docs")
	testkit.Git(t, repo, "worktree", "remove", cwd)
	on("the branch cleanup recorded", "rf/fld-4-page", "rf/fld-4-page")
	if err := os.RemoveAll(cwd); err != nil {
		t.Fatal(err)
	}
	on("a worktree removed by hand", "", "rf/fld-4-page")
	testkit.Git(t, repo, "worktree", "remove", cwd)
	on("a recorded branch origin no longer has", "rf/fld-4-gone", "rf/fld-4-page-docs")
}

// A local ticket branch that was pushed and is gone from origin was merged or dropped there: the
// ticket dispatched again gets a new branch beside it, from where new work starts.
func TestPrepareWorktreeLeavesABranchOriginDropped(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "main", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "checkout", "-q", "-b", "rf/fld-8-new-thing")
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "merged long ago")
	testkit.Git(t, origin, "checkout", "-q", "main")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	testkit.Git(t, repo, "branch", "--track", "rf/fld-8-new-thing", "origin/rf/fld-8-new-thing")
	testkit.Git(t, origin, "branch", "-q", "-D", "rf/fld-8-new-thing")

	cwd := repo + "-fld-8"
	_, branch, err := PrepareWorktree(repo, cwd, jira.Issue{Key: "FLD-8", Summary: "New thing"}, "", func(string) {})
	if err != nil || branch != "rf/fld-8-new-thing-2" {
		t.Fatalf("on %q, %v; want a new rf/fld-8-new-thing-2", branch, err)
	}
	if got, want := testkit.Git(t, cwd, "rev-parse", "HEAD"), testkit.Git(t, repo, "rev-parse", "origin/main"); got != want {
		t.Errorf("the new branch starts at %s, want origin/main %s", got, want)
	}
}

// A task's branch is named after its title, numbered when that name is taken here or on origin.
func TestPrepareTaskWorktree(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "branch", "rf/add-a-flag-2")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	testkit.Git(t, repo, "branch", "rf/add-a-flag")

	cwd := repo + "-task-1"
	branch, err := PrepareTaskWorktree(repo, cwd, "Add a flag", 1, "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if branch != "rf/add-a-flag-3" {
		t.Errorf("branch = %q, want rf/add-a-flag-3: -1 is local, -2 on origin", branch)
	}
	if got, want := testkit.Git(t, cwd, "rev-parse", "HEAD"), testkit.Git(t, repo, "rev-parse", "origin/develop"); got != want {
		t.Errorf("the task starts at %s, want origin/develop %s", got, want)
	}
	if _, err := PrepareTaskWorktree(repo, cwd, "Add a flag", 1, "", func(string) {}); err == nil {
		t.Error("reused an existing directory")
	}
}

// fixRepo is a clone of an origin with the PR branch feature/x, which gets a commit after the clone.
func fixRepo(t *testing.T) (root, repo, head string) {
	root = t.TempDir()
	origin := filepath.Join(root, "origin")
	repo = filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "checkout", "-q", "-b", "feature/x")
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "pr work")
	testkit.Git(t, origin, "checkout", "-q", "develop")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	pushed := testkit.Git(t, origin, "commit-tree", "feature/x^{tree}", "-p", "feature/x", "-m", "pushed after the clone")
	testkit.Git(t, origin, "update-ref", "refs/heads/feature/x", pushed)
	return root, repo, testkit.Git(t, origin, "rev-parse", "feature/x")
}

// A PR branch nobody has checked out gets a new worktree on a local branch tracking origin's, at
// origin's newest commit.
func TestPrepareFixWorktreeNewTrackingBranch(t *testing.T) {
	_, repo, head := fixRepo(t)
	cwd := repo + "-fix-7"
	dir, reused, err := PrepareFixWorktree(repo, cwd, "feature/x", "develop", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if dir != cwd || reused {
		t.Errorf("got %s, reused %t; want a new %s", dir, reused, cwd)
	}
	if got := testkit.Git(t, cwd, "branch", "--show-current"); got != "feature/x" {
		t.Errorf("branch = %q, want feature/x", got)
	}
	if got := testkit.Git(t, cwd, "rev-parse", "--abbrev-ref", "@{upstream}"); got != "origin/feature/x" {
		t.Errorf("upstream = %q", got)
	}
	if got := testkit.Git(t, cwd, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD = %s, want origin's current %s", got, head)
	}
}

// A PR branch checked out in a worktree, say the ticket's, is fixed there, whatever it holds, and
// gets origin's branch as its upstream when it has none.
func TestPrepareFixWorktreeReusesTheBranchsWorktree(t *testing.T) {
	root, repo, _ := fixRepo(t)
	byHand := filepath.Join(root, "repo-fld-1786")
	testkit.Git(t, repo, "worktree", "add", "-q", "--no-track", "-b", "feature/x", byHand, "origin/feature/x")
	if err := os.WriteFile(filepath.Join(byHand, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}

	dir, reused, err := PrepareFixWorktree(repo, repo+"-fix-7", "feature/x", "develop", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(byHand)
	if got, _ := filepath.EvalSymlinks(dir); got != want || !reused {
		t.Errorf("got %s, reused %t; want %s", dir, reused, byHand)
	}
	if paths.Exists(repo + "-fix-7") {
		t.Error("created a second worktree")
	}
	if !paths.Exists(filepath.Join(byHand, "wip.txt")) {
		t.Error("the reused worktree lost its uncommitted file")
	}
	if got := testkit.Git(t, byHand, "rev-parse", "--abbrev-ref", "@{upstream}"); got != "origin/feature/x" {
		t.Errorf("upstream = %q", got)
	}
}

// A local PR branch that isn't checked out is used as is: it may hold unpushed commits.
func TestPrepareFixWorktreeKeepsLocalCommits(t *testing.T) {
	_, repo, _ := fixRepo(t)
	testkit.Git(t, repo, "branch", "--no-track", "feature/x", "origin/feature/x")
	testkit.Git(t, repo, "checkout", "-q", "feature/x")
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "unpushed")
	unpushed := testkit.Git(t, repo, "rev-parse", "HEAD")
	testkit.Git(t, repo, "checkout", "-q", "develop")

	cwd := repo + "-fix-7"
	if _, _, err := PrepareFixWorktree(repo, cwd, "feature/x", "develop", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if got := testkit.Git(t, cwd, "rev-parse", "HEAD"); got != unpushed {
		t.Errorf("HEAD = %s, want the unpushed %s", got, unpushed)
	}
	if got := testkit.Git(t, cwd, "rev-parse", "--abbrev-ref", "@{upstream}"); got != "origin/feature/x" {
		t.Errorf("upstream = %q", got)
	}
}

func TestPrepareFixWorktreeRefusesAnotherCheckoutInItsPlace(t *testing.T) {
	_, repo, _ := fixRepo(t)
	cwd := repo + "-fix-7"
	testkit.Git(t, repo, "worktree", "add", "-q", "--detach", cwd, "origin/develop")
	if _, _, err := PrepareFixWorktree(repo, cwd, "feature/x", "develop", func(string) {}); err == nil || !strings.Contains(err.Error(), "isn't on feature/x") {
		t.Errorf("err = %v", err)
	}
}

// A PR branch whose worktree was removed by hand gets a worktree again, not the directory that
// is gone.
func TestPrepareFixWorktreeForgetsAGoneWorktree(t *testing.T) {
	root, repo, _ := fixRepo(t)
	byHand := filepath.Join(root, "repo-fld-1786")
	testkit.Git(t, repo, "worktree", "add", "-q", "--no-track", "-b", "feature/x", byHand, "origin/feature/x")
	if err := os.RemoveAll(byHand); err != nil {
		t.Fatal(err)
	}
	dir, reused, err := PrepareFixWorktree(repo, repo+"-fix-7", "feature/x", "develop", func(string) {})
	if err != nil || reused || dir != repo+"-fix-7" || !paths.Exists(dir) {
		t.Errorf("got %s, reused %t, %v; want a new worktree at %s", dir, reused, err, repo+"-fix-7")
	}
}
