package cleanup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// What decides whether a finished PR's worktree goes by itself: its PR over, and nothing there that
// could be lost or that someone still works in.
func TestAutoVerdict(t *testing.T) {
	clean := worktreeFacts{PrBranch: "rf/fld-1-a", Branch: "rf/fld-1-a"}
	for _, state := range []string{"MERGED", "CLOSED", "OPEN"} {
		for _, tc := range []struct {
			name string
			set  func(*worktreeFacts)
			why  string
		}{
			{"clean", func(*worktreeFacts) {}, ""},
			{"dirty", func(f *worktreeFacts) { f.Changed = true }, "uncommitted changes"},
			{"untracked", func(f *worktreeFacts) { f.Untracked = true }, "untracked files"},
			{"unpushed", func(f *worktreeFacts) { f.Unpushed = true }, "commits origin doesn't have"},
			{"agent working", func(f *worktreeFacts) { f.Running = "working" }, "agent working"},
			{"agent asking", func(f *worktreeFacts) { f.Running = "blocked" }, "agent blocked"},
			{"the main checkout", func(f *worktreeFacts) { f.Main, f.Branch = true, "develop" }, "the main checkout"},
			{"made by hand", func(f *worktreeFacts) { f.Foreign = true }, "not a worktree foreman made"},
			{"on another branch", func(f *worktreeFacts) { f.Branch = "rf/fld-1-b" }, "on rf/fld-1-b, not rf/fld-1-a"},
			{"detached", func(f *worktreeFacts) { f.Branch = "" }, "detached, not on rf/fld-1-a"},
			{"a review, detached", func(f *worktreeFacts) { f.Review, f.Branch = true, "" }, ""},
			{"a review on a branch", func(f *worktreeFacts) { f.Review = true }, "on rf/fld-1-a, not the PR's head"},
			{"unreadable", func(f *worktreeFacts) { f.Unknown = "not a git repository" }, "couldn't check: not a git repository"},
			{"everything", func(f *worktreeFacts) { f.Changed, f.Untracked, f.Unpushed, f.Running = true, true, true, "working" },
				"agent working, uncommitted changes, untracked files, commits origin doesn't have"},
		} {
			f := clean
			f.PrState = state
			tc.set(&f)
			remove, why := autoVerdict(f)
			wantRemove, wantWhy := tc.why == "", tc.why
			if state == "OPEN" {
				wantRemove, wantWhy = false, ""
			}
			if remove != wantRemove || why != wantWhy {
				t.Errorf("%s, %s: remove %t, why %q; want %t, %q", state, tc.name, remove, why, wantRemove, wantWhy)
			}
		}
	}
}

func TestForemanWorktree(t *testing.T) {
	for dir, want := range map[string]bool{
		"/w/app-fld-1786": true, "/w/app-pr-12": true, "/w/app-fix-12": true, "/w/app-task-3": true,
		"/w/app": false, "/w/app-scratch": false, "/w/app-fld-1786/sub": false, "/w/other-fld-1": false, "/x/app-fld-1": false,
	} {
		if got := foremanWorktree("/w/app", dir); got != want {
			t.Errorf("%s: %t, want %t", dir, got, want)
		}
	}
}

// The queue's PR load removes the worktrees of PRs that ended, foreman's and clean, and deletes a
// branch only at the PR's head; the rest stay, each with why, said once.
func TestAutoCleanup(t *testing.T) {
	rx := rextest.Use(t,
		rex.Session{ID: "s1", Label: "fld-1-a", State: "idle"},
		rex.Session{ID: "s5", Label: "fix-app-5-x", State: "working"},
	)
	testkit.TempState(t)
	root := t.TempDir()
	seed, origin, repo := filepath.Join(root, "seed"), filepath.Join(root, "origin.git"), filepath.Join(root, "app")
	testkit.Git(t, root, "init", "-q", "-b", "develop", seed)
	if err := os.WriteFile(filepath.Join(seed, ".gitignore"), []byte("node_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "app.txt"), []byte("app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, seed, "add", ".")
	testkit.Git(t, seed, "commit", "-q", "-m", "base")
	testkit.Git(t, root, "clone", "-q", "--bare", seed, origin)
	testkit.Git(t, root, "clone", "-q", origin, repo)

	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// pushed makes a branch with a commit of its own, pushes it and checks it out in dir.
	pushed := func(branch, dir string) string {
		t.Helper()
		testkit.Git(t, repo, "branch", branch, "origin/develop")
		testkit.Git(t, repo, "worktree", "add", "-q", dir, branch)
		write(filepath.Join(dir, branch+".txt"), branch)
		testkit.Git(t, dir, "add", ".")
		testkit.Git(t, dir, "commit", "-q", "-m", branch)
		testkit.Git(t, dir, "push", "-q", "-u", "origin", branch)
		return testkit.Git(t, dir, "rev-parse", "HEAD")
	}
	wt := func(name string) string { return repo + "-" + name }
	outcomes := map[string]github.PrOutcome{}
	dispatch := func(key, dir, pr, session string) {
		t.Helper()
		if _, err := state.Update(func(s *state.State) {
			s.Dispatched[key] = state.Dispatched{Dir: dir, Pr: pr, Session: session, Title: key, ID: "d-" + key}
		}); err != nil {
			t.Fatal(err)
		}
	}
	ended := func(num, state, head, branch string) {
		outcomes[num] = github.PrOutcome{State: state, Head: head, Branch: branch}
	}

	// Merged and clean, ignored files aside: it goes, with its branch and its idle agent's session.
	head := pushed("rf/fld-1-a", wt("fld-1"))
	write(filepath.Join(wt("fld-1"), "node_modules", "x.js"), "x")
	dispatch("FLD-1", wt("fld-1"), "app#1", "s1")
	ended("1", "MERGED", head, "rf/fld-1-a")
	// Merged with a tracked file changed.
	head = pushed("rf/fld-2-a", wt("fld-2"))
	write(filepath.Join(wt("fld-2"), "app.txt"), "changed")
	dispatch("FLD-2", wt("fld-2"), "app#2", "")
	ended("2", "MERGED", head, "rf/fld-2-a")
	// Closed with an untracked file.
	head = pushed("rf/fld-3-a", wt("fld-3"))
	write(filepath.Join(wt("fld-3"), "notes.md"), "mine")
	dispatch("FLD-3", wt("fld-3"), "app#3", "")
	ended("3", "CLOSED", head, "rf/fld-3-a")
	// Merged, with a commit made after the push.
	head = pushed("rf/fld-4-a", wt("fld-4"))
	testkit.Git(t, wt("fld-4"), "commit", "-q", "--allow-empty", "-m", "not pushed")
	dispatch("FLD-4", wt("fld-4"), "app#4", "")
	ended("4", "MERGED", head, "rf/fld-4-a")
	// A fix whose agent still works.
	head = pushed("rf/fld-5-a", wt("fix-5"))
	dispatch("fix:app#5", wt("fix-5"), "", "s5")
	ended("5", "MERGED", head, "rf/fld-5-a")
	// Still open: not touched, even were GitHub to say otherwise.
	head = pushed("rf/fld-6-a", wt("fld-6"))
	dispatch("FLD-6", wt("fld-6"), "app#6", "")
	ended("6", "MERGED", head, "rf/fld-6-a")
	// Merged at a commit someone pushed after mine: the worktree goes, the branch, behind, stays.
	mine := pushed("rf/fld-7-a", wt("fld-7"))
	later := testkit.Git(t, repo, "commit-tree", mine+"^{tree}", "-p", mine, "-m", "theirs")
	testkit.Git(t, repo, "push", "-q", "origin", later+":refs/heads/rf/fld-7-a")
	dispatch("FLD-7", wt("fld-7"), "app#7", "")
	ended("7", "MERGED", later, "rf/fld-7-a")
	// A review, detached at the PR's head.
	testkit.Git(t, repo, "worktree", "add", "-q", "--detach", wt("pr-8"), mine)
	dispatch("app#8", wt("pr-8"), "", "")
	ended("8", "MERGED", mine, "li/thing")
	// Squash-merged, its branch deleted on origin and pruned: the PR's head still covers it.
	head = pushed("rf/fld-9-a", wt("fld-9"))
	testkit.Git(t, repo, "push", "-q", "origin", "--delete", "rf/fld-9-a")
	testkit.Git(t, repo, "fetch", "-q", "--prune")
	dispatch("FLD-9", wt("fld-9"), "app#9", "")
	ended("9", "MERGED", head, "rf/fld-9-a")
	// A fix in a worktree I made by hand.
	byHand := filepath.Join(root, "scratch")
	head = pushed("rf/fld-10-a", byHand)
	dispatch("fix:app#10", byHand, "", "")
	ended("10", "MERGED", head, "rf/fld-10-a")

	// On an agent host: its directory is one there, whatever this machine has at that path.
	head = pushed("rf/fld-11-a", wt("fld-11"))
	dispatch("FLD-11", wt("fld-11"), "app#11", "")
	if _, err := state.Update(func(s *state.State) { s.Change("FLD-11", func(d *state.Dispatched) { d.Host = "vps" }) }); err != nil {
		t.Fatal(err)
	}
	ended("11", "MERGED", head, "rf/fld-11-a")

	asked := []string{}
	old := github.Outcome
	github.Outcome = func(dir, num string) (github.PrOutcome, error) {
		asked = append(asked, num)
		return outcomes[num], nil
	}
	t.Cleanup(func() { github.Outcome = old })

	said := Auto([]github.Pr{{Key: "app#6"}})
	if slices.Contains(asked, "6") {
		t.Error("asked GitHub about an open PR")
	}
	if _, ok := state.Load().Dispatched["FLD-11"]; !ok || !paths.Exists(wt("fld-11")) || slices.Contains(asked, "11") {
		t.Error("removed what is at the path of a dispatch on an agent host")
	}
	for _, name := range []string{"fld-1", "fld-7", "pr-8", "fld-9"} {
		if paths.Exists(wt(name)) {
			t.Errorf("%s stayed", name)
		}
	}
	s := state.Load()
	for key, why := range map[string]string{
		"FLD-2": "uncommitted changes", "FLD-3": "untracked files", "FLD-4": "commits origin doesn't have",
		"fix:app#5": "agent working", "FLD-6": "", "fix:app#10": "not a worktree foreman made",
	} {
		d, ok := s.Dispatched[key]
		if !ok || !paths.Exists(d.Dir) || d.Kept != why {
			t.Errorf("%s: dispatched %t, kept %q, want %q", key, ok, d.Kept, why)
		}
	}
	for _, key := range []string{"FLD-1", "FLD-7", "app#8", "FLD-9"} {
		if _, ok := s.Dispatched[key]; ok {
			t.Errorf("%s is still dispatched", key)
		}
	}
	branches := testkit.Git(t, repo, "branch", "--format=%(refname:short)")
	for branch, want := range map[string]bool{"rf/fld-1-a": false, "rf/fld-9-a": false, "rf/fld-7-a": true, "rf/fld-4-a": true, "rf/fld-2-a": true} {
		if got := slices.Contains(strings.Fields(branches), branch); got != want {
			t.Errorf("branch %s there: %t, want %t", branch, got, want)
		}
	}
	if s.Branches["FLD-7"] != "rf/fld-7-a" || s.Branches["FLD-1"] != "" {
		t.Errorf("branches noted for the next dispatch: %v", s.Branches)
	}
	if !slices.Contains(rx.Calls, "kill s1") || slices.Contains(rx.Calls, "kill s5") {
		t.Errorf("sessions closed: %q", rx.Calls)
	}
	for _, want := range []string{
		"Removed the worktrees of FLD-1 (#1 merged, branch deleted); FLD-7 (#7 merged, branch kept); FLD-9 (#9 merged, branch deleted); app#8 (#8 merged, detached)",
		"FLD-2 (#2 merged): uncommitted changes", "FLD-3 (#3 closed): untracked files", "fix:app#5 (#5 merged): agent working",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("the status lacks %q:\n%s", want, said)
		}
	}
	if d := s.Dispatched["fix:app#5"]; d.Ended != "merged" {
		t.Errorf("a fix's end isn't noted: %+v", d)
	}

	// What it kept it says once; once pushed, the next load removes it.
	if again := Auto([]github.Pr{{Key: "app#6"}}); again != "" {
		t.Errorf("said again: %s", again)
	}
	testkit.Git(t, wt("fld-4"), "push", "-q")
	outcomes["4"] = github.PrOutcome{State: "MERGED", Head: testkit.Git(t, wt("fld-4"), "rev-parse", "HEAD"), Branch: "rf/fld-4-a"}
	if said := Auto([]github.Pr{{Key: "app#6"}}); !strings.Contains(said, "FLD-4 (#4 merged, branch deleted)") || paths.Exists(wt("fld-4")) {
		t.Errorf("after the push: %q, worktree there %t", said, paths.Exists(wt("fld-4")))
	}
}

// Without Rex, a running agent can't be told from a finished one: nothing goes.
func TestAutoCleanupWithoutRex(t *testing.T) {
	rx := rextest.Use(t)
	rx.Down = 1
	testkit.TempState(t)
	repo := filepath.Join(t.TempDir(), "app")
	testkit.Git(t, filepath.Dir(repo), "init", "-q", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", repo+"-fix-1")
	_, _ = state.Update(func(s *state.State) { s.Dispatched["fix:app#1"] = state.Dispatched{Dir: repo + "-fix-1"} })
	old := github.Outcome
	github.Outcome = func(string, string) (github.PrOutcome, error) { return github.PrOutcome{State: "MERGED"}, nil }
	t.Cleanup(func() { github.Outcome = old })
	if said := Auto(nil); said != "" || state.Load().Dispatched["fix:app#1"].Kept != "" || !paths.Exists(repo+"-fix-1") || rx.Lists != 1 {
		t.Errorf("said %q, Rex listed %d times", said, rx.Lists)
	}
}
