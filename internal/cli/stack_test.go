package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foreman/internal/config"
	"foreman/internal/dispatch"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/platform"
	"foreman/internal/shell"
	"foreman/internal/testkit"
)

// stackPrs is my open PRs as github.OpenPrs reads them from testdata/stack-prs.json, a response to
// prsQuery: in reports-app the stack FLD-2019 #1634 ← FLD-2020 #1635 ← FLD-2021 #1636, with
// FLD-2021's docs #1637 and FLD-2174 #1702 both on #1636, someone else's #1650 on it too, and
// #1610 on develop; in locker-api a #1635 of its own.
func stackPrs(t *testing.T) []github.Pr {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"reports-app", "locker-api"} {
		dir := filepath.Join(root, name)
		testkit.Git(t, root, "init", "-q", dir)
		testkit.Git(t, dir, "remote", "add", "origin", "git@github.com:bloqit/"+name+".git")
	}
	oldRoots, oldPrRoots, oldLogin := paths.RepoRoots, config.PrRoots, github.Login
	paths.RepoRoots, config.PrRoots, github.Login = []string{root}, []string{root}, ""
	t.Cleanup(func() { paths.RepoRoots, config.PrRoots, github.Login = oldRoots, oldPrRoots, oldLogin })
	fixture, err := filepath.Abs(filepath.Join("testdata", "stack-prs.json"))
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	gh := "#!/bin/sh\nif [ \"$2\" = user ]; then echo rf; exit; fi\ncat '" + fixture + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	prs, _, err := github.OpenPrs()
	if err != nil {
		t.Fatal(err)
	}
	return prs
}

// stepLines is each step as its PR, the branch it is on and the base it merges, with the PR it is
// stacked on.
func stepLines(steps []syncStep) []string {
	var out []string
	for _, st := range steps {
		on := ""
		if st.On != nil {
			on = " on " + st.On.Key
		}
		out = append(out, st.Pr.Key+" "+st.Pr.Branch+" ← "+st.Pr.Base+on)
	}
	return out
}

// A sync walks from the PR named up its stack, each PR after the one it is stacked on, each
// merging the base GitHub gives it. PRs under it, beside it and others' stay out.
func TestFindStack(t *testing.T) {
	prs := stackPrs(t)
	for _, tc := range []struct {
		name, repo string
		n          int
		want       []string
	}{
		{"from the bottom", "reports-app", 1634, []string{
			"reports-app#1634 rf/FLD-2019-partner-role ← develop",
			"reports-app#1635 rf/FLD-2020-public-report-links ← rf/FLD-2019-partner-role on reports-app#1634",
			"reports-app#1636 rf/FLD-2021-partner-page ← rf/FLD-2020-public-report-links on reports-app#1635",
			"reports-app#1637 rf/FLD-2021-partner-page-docs ← rf/FLD-2021-partner-page on reports-app#1636",
			"reports-app#1702 rf/FLD-2174-partner-report-pdf ← rf/FLD-2021-partner-page on reports-app#1636",
		}},
		{"from the middle", "", 1636, []string{
			"reports-app#1636 rf/FLD-2021-partner-page ← rf/FLD-2020-public-report-links on reports-app#1635",
			"reports-app#1637 rf/FLD-2021-partner-page-docs ← rf/FLD-2021-partner-page on reports-app#1636",
			"reports-app#1702 rf/FLD-2174-partner-report-pdf ← rf/FLD-2021-partner-page on reports-app#1636",
		}},
		{"the top", "REPORTS-APP", 1702, []string{
			"reports-app#1702 rf/FLD-2174-partner-report-pdf ← rf/FLD-2021-partner-page on reports-app#1636",
		}},
		{"no stack", "reports-app", 1610, []string{"reports-app#1610 rf/fld-2008-submit-validation-guard ← develop"}},
		{"the same number in another repo", "locker-api", 1635, []string{"locker-api#1635 rf/oo-412-retry-the-unlock ← develop"}},
	} {
		steps, err := findStack(prs, tc.repo, tc.n)
		if got := stepLines(steps); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v\n%s\nwant:\n%s", tc.name, err, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
		if err == nil && steps[0].Pr.Checkout == "" {
			t.Errorf("%s: no checkout to sync in", tc.name)
		}
	}

	for _, tc := range []struct {
		repo string
		n    int
		want string
	}{
		{"", 1635, "#1635 is locker-api#1635 and reports-app#1635; pass --repo"},
		{"", 1650, "no open PR of yours is #1650"},
		{"locker-api", 1634, "no open PR of yours is #1634 in locker-api"},
	} {
		if _, err := findStack(prs, tc.repo, tc.n); err == nil || err.Error() != tc.want {
			t.Errorf("%s#%d: %v; want %q", tc.repo, tc.n, err, tc.want)
		}
	}
}

// Once #1634 is squash-merged, GitHub moves #1635 onto develop: #1635 merges develop, and the
// PRs on it carry that up.
func TestFindStackAfterTheBottomMerged(t *testing.T) {
	var prs []github.Pr
	for _, p := range stackPrs(t) {
		switch p.Key {
		case "reports-app#1634":
			continue
		case "reports-app#1635":
			p.Base = "develop"
		}
		prs = append(prs, p)
	}
	steps, err := findStack(prs, "reports-app", 1635)
	want := []string{
		"reports-app#1635 rf/FLD-2020-public-report-links ← develop",
		"reports-app#1636 rf/FLD-2021-partner-page ← rf/FLD-2020-public-report-links on reports-app#1635",
		"reports-app#1637 rf/FLD-2021-partner-page-docs ← rf/FLD-2021-partner-page on reports-app#1636",
		"reports-app#1702 rf/FLD-2174-partner-report-pdf ← rf/FLD-2021-partner-page on reports-app#1636",
	}
	if got := stepLines(steps); err != nil || !slices.Equal(got, want) {
		t.Errorf("%v\n%s\nwant:\n%s", err, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseStackPr(t *testing.T) {
	for _, tc := range []struct {
		arg, repo, wantRepo string
		wantN               int
		err                 bool
	}{
		{"1635", "", "", 1635, false},
		{"#1635", "", "", 1635, false},
		{"1635", "reports-app", "reports-app", 1635, false},
		{"reports-app#1635", "", "reports-app", 1635, false},
		{"reports-app#1635", "Reports-App", "reports-app", 1635, false},
		{"reports-app#1635", "locker-api", "", 0, true},
		{"FLD-2020", "", "", 0, true},
		{"#0", "", "", 0, true},
	} {
		repo, n, err := parseStackPr(tc.arg, tc.repo)
		if repo != tc.wantRepo || n != tc.wantN || (err != nil) != tc.err {
			t.Errorf("%q --repo %q: %q, %d, %v", tc.arg, tc.repo, repo, n, err)
		}
	}
}

// stackRepo is a GitHub-like origin with develop and the stack a ← b ← c, each a PR of mine, and a
// clone of it to sync from: a without a local branch, b checked out in a worktree of its own, c a
// local branch no worktree has. Each branch adds a file of its own.
func stackRepo(t *testing.T) (origin, repo, worktree string, steps []syncStep) {
	t.Helper()
	root := t.TempDir()
	origin, repo = filepath.Join(root, "origin"), filepath.Join(root, "app")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.WriteFile(t, filepath.Join(origin, "app.txt"), "one\n")
	testkit.Git(t, origin, "add", ".")
	testkit.Git(t, origin, "commit", "-q", "-m", "base")
	prev := "develop"
	for _, b := range []string{"rf/fld-1-a", "rf/fld-2-b", "rf/fld-3-c"} {
		testkit.Git(t, origin, "checkout", "-q", "-b", b, prev)
		testkit.WriteFile(t, filepath.Join(origin, filepath.Base(b)+".txt"), b+"\n")
		testkit.Git(t, origin, "add", ".")
		testkit.Git(t, origin, "commit", "-q", "-m", b)
		prev = b
	}
	testkit.Git(t, origin, "checkout", "-q", "develop")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	testkit.Git(t, repo, "worktree", "add", "-q", "--track", "-b", "rf/fld-2-b", repo+"-fix-2", "origin/rf/fld-2-b")
	// git names the worktree by its real path, as the sync then does: macOS's temp dir is a link.
	worktree, err := filepath.EvalSymlinks(repo + "-fix-2")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, repo, "branch", "-q", "--track", "rf/fld-3-c", "origin/rf/fld-3-c")
	prs := []github.Pr{
		{Key: "app#1", Number: 1, Repo: "o/app", Summary: "feat: [FLD-1] A", Branch: "rf/fld-1-a", Base: "develop", Mine: true, Checkout: repo},
		{Key: "app#2", Number: 2, Repo: "o/app", Summary: "feat: [FLD-2] B", Branch: "rf/fld-2-b", Base: "rf/fld-1-a", Mine: true, Checkout: repo},
		{Key: "app#3", Number: 3, Repo: "o/app", Summary: "feat: [FLD-3] C", Branch: "rf/fld-3-c", Base: "rf/fld-2-b", Mine: true, Checkout: repo},
	}
	if steps, err = findStack(prs, "", 1); err != nil {
		t.Fatal(err)
	}
	return origin, repo, worktree, steps
}

// commitOn commits a change to file on branch in origin, as a push from elsewhere would.
func commitOn(t *testing.T, origin, branch, file, text string) {
	t.Helper()
	testkit.Git(t, origin, "checkout", "-q", branch)
	testkit.WriteFile(t, filepath.Join(origin, file), text)
	testkit.Git(t, origin, "add", ".")
	testkit.Git(t, origin, "commit", "-q", "-m", "change "+file+" on "+branch)
	testkit.Git(t, origin, "checkout", "-q", "develop")
}

func syncTexts(results []synced) []string {
	var out []string
	for _, r := range results {
		out = append(out, r.Pr.Key+" "+r.Text)
	}
	return out
}

// originRefs is every branch on origin with its commit.
func originRefs(t *testing.T, origin string) string {
	return testkit.Git(t, origin, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
}

// develop moved and a got a review fix: a merges develop, b merges a, c merges b, each pushed
// with a merge commit; b in its worktree, a and c in temporary ones that go after.
func TestSyncStackMergesUpAndPushes(t *testing.T) {
	origin, repo, worktree, steps := stackRepo(t)
	commitOn(t, origin, "develop", "develop.txt", "new on develop\n")
	commitOn(t, origin, "rf/fld-1-a", "fld-1-a.txt", "review fix\n")
	before := testkit.Git(t, origin, "rev-parse", "rf/fld-1-a", "rf/fld-2-b", "rf/fld-3-c")

	results, err := syncStack(steps, false, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	was := strings.Fields(before)
	now := strings.Fields(testkit.Git(t, origin, "rev-parse", "rf/fld-1-a", "rf/fld-2-b", "rf/fld-3-c"))
	want := []string{
		"app#1 merged develop, pushed " + git.Short(was[0]) + ".." + git.Short(now[0]),
		"app#2 merged rf/fld-1-a, pushed " + git.Short(was[1]) + ".." + git.Short(now[1]),
		"app#3 merged rf/fld-2-b, pushed " + git.Short(was[2]) + ".." + git.Short(now[2]),
	}
	if got := syncTexts(results); !slices.Equal(got, want) {
		t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for n, b := range []string{"rf/fld-1-a", "rf/fld-2-b", "rf/fld-3-c"} {
		// A merge commit on top of what was there: nothing of origin's history is rewritten.
		if parents := strings.Fields(testkit.Git(t, origin, "rev-list", "--parents", "-1", b)); len(parents) != 3 || parents[1] != was[n] {
			t.Errorf("%s: parents %q; want a merge onto %s", b, parents[1:], git.Short(was[n]))
		}
	}
	if got := testkit.Git(t, origin, "show", "rf/fld-3-c:develop.txt"); got != "new on develop" {
		t.Errorf("c doesn't have develop's change: %q", got)
	}
	if got := testkit.Git(t, origin, "show", "rf/fld-3-c:fld-1-a.txt"); got != "review fix" {
		t.Errorf("c doesn't have a's fix: %q", got)
	}
	if got := testkit.Git(t, worktree, "rev-parse", "HEAD"); got != now[1] {
		t.Errorf("b's worktree is at %s, not the commit pushed", git.Short(got))
	}
	if got := testkit.Git(t, repo, "rev-parse", "rf/fld-3-c"); got != now[2] {
		t.Errorf("the local c is at %s, not the commit pushed", git.Short(got))
	}
	if list := testkit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 2 {
		t.Errorf("a temporary worktree is left:\n%s", list)
	}
	if testkit.Git(t, repo, "for-each-ref", "refs/heads/rf/fld-1-a") != "" {
		t.Error("a got a local branch")
	}

	again, err := syncStack(steps, false, func(string) {})
	if want := []string{"app#1 up to date", "app#2 up to date", "app#3 up to date"}; err != nil || !slices.Equal(syncTexts(again), want) {
		t.Errorf("again: %v %q", err, syncTexts(again))
	}
}

// A dry run says what each PR would take, the PRs over a moved one included, and changes
// nothing.
func TestSyncStackDryRun(t *testing.T) {
	origin, repo, worktree, steps := stackRepo(t)
	commitOn(t, origin, "rf/fld-1-a", "fld-1-a.txt", "review fix\n")
	before := originRefs(t, origin)
	results, err := syncStack(steps, true, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"app#1 up to date",
		"app#2 would merge origin/rf/fld-1-a (1 commit), push, in " + paths.Tilde(worktree),
		"app#3 would merge rf/fld-2-b once #2 is pushed, push, in a temporary worktree",
	}
	if got := syncTexts(results); !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if after := originRefs(t, origin); after != before {
		t.Errorf("origin changed:\n%s\nwas:\n%s", after, before)
	}
	if got := testkit.Git(t, worktree, "rev-parse", "HEAD"); got != testkit.Git(t, repo, "rev-parse", "rf/fld-2-b") || got != testkit.Git(t, origin, "rev-parse", "rf/fld-2-b") {
		t.Errorf("b's worktree moved to %s", git.Short(got))
	}
	if list := testkit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 2 {
		t.Errorf("a worktree was made:\n%s", list)
	}
}

// A conflict stops the walk with the merge aborted and nothing pushed, and says how to hand it to
// an agent; the PRs over it aren't reached.
func TestSyncStackStopsAtAConflict(t *testing.T) {
	origin, repo, worktree, steps := stackRepo(t)
	commitOn(t, origin, "rf/fld-1-a", "app.txt", "a's\n")
	commitOn(t, origin, "rf/fld-2-b", "app.txt", "b's\n")
	before := originRefs(t, origin)

	dry, err := syncStack(steps, true, func(string) {})
	if want := []string{"app#1 up to date", "app#2 would stop: merging origin/rf/fld-1-a conflicts in app.txt", "app#3 not reached"}; err != nil || !slices.Equal(syncTexts(dry), want) {
		t.Errorf("dry run: %v\n%s", err, strings.Join(syncTexts(dry), "\n"))
	}
	results, err := syncStack(steps, false, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"app#1 up to date", "app#2 stopped: merging origin/rf/fld-1-a conflicts in app.txt; the merge is aborted, nothing pushed", "app#3 not reached"}
	if got := syncTexts(results); !slices.Equal(got, want) {
		t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if after := originRefs(t, origin); after != before {
		t.Errorf("origin changed:\n%s\nwas:\n%s", after, before)
	}
	if status := testkit.Git(t, worktree, "status", "--porcelain"); status != "" {
		t.Errorf("b's worktree isn't clean after the abort:\n%s", status)
	}
	if testkit.Git(t, worktree, "rev-parse", "HEAD") != testkit.Git(t, repo, "rev-parse", "origin/rf/fld-2-b") {
		t.Error("b's worktree moved")
	}

	var out strings.Builder
	if err := writeSynced(&out, results); err != nil {
		t.Fatal(err)
	}
	ask := dispatch.ConflictAsk(steps[1].Pr)
	for _, line := range []string{
		"app#2  rf/fld-2-b  stopped: merging origin/rf/fld-1-a conflicts in app.txt; the merge is aborted, nothing pushed",
		"app#2 conflicts with rf/fld-1-a. Hand it to an agent with m on its row in the queue, once GitHub marks it conflicting, or:",
		"  foreman dispatch --pr app#2 --fix " + platform.ShellQuote(ask),
	} {
		if !strings.Contains(out.String(), line+"\n") {
			t.Errorf("the summary lacks %q:\n%s", line, out.String())
		}
	}
	// The command hands the ask over whole, quotes and all.
	cmd := "printf %s " + platform.ShellQuote(ask)
	if got, err := shell.Run("", "sh", "-c", cmd); err != nil || got != ask {
		t.Errorf("sh reads the quoted ask as %q (%v)", got, err)
	}
}

// A worktree with uncommitted changes is left as it is, and the walk stops there.
func TestSyncStackLeavesADirtyWorktree(t *testing.T) {
	origin, _, worktree, steps := stackRepo(t)
	commitOn(t, origin, "develop", "develop.txt", "new on develop\n")
	testkit.WriteFile(t, filepath.Join(worktree, "fld-2-b.txt"), "half done\n")
	b := testkit.Git(t, origin, "rev-parse", "rf/fld-2-b")

	results, err := syncStack(steps, false, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	got := syncTexts(results)
	if len(got) != 3 || !strings.HasPrefix(got[0], "app#1 merged develop, pushed ") ||
		got[1] != "app#2 stopped: "+paths.Tilde(worktree)+" has uncommitted changes; commit or stash them there, then sync again" || got[2] != "app#3 not reached" {
		t.Errorf("got:\n%s", strings.Join(got, "\n"))
	}
	if testkit.Git(t, origin, "rev-parse", "rf/fld-2-b") != b {
		t.Error("b was pushed")
	}
	if text, _ := os.ReadFile(filepath.Join(worktree, "fld-2-b.txt")); string(text) != "half done\n" {
		t.Errorf("the uncommitted change is now %q", text)
	}
}

// Commits on the local branch that origin hasn't are pushed with the merge; a local branch and
// origin's that have parted stop the walk.
func TestSyncStackLocalCommits(t *testing.T) {
	origin, _, worktree, steps := stackRepo(t)
	testkit.WriteFile(t, filepath.Join(worktree, "fld-2-b.txt"), "fixed here\n")
	testkit.Git(t, worktree, "commit", "-q", "-am", "fix on b")
	results, err := syncStack(steps, true, func(string) {})
	if want := "app#2 would push 1 commit not on origin yet, in " + paths.Tilde(worktree); err != nil || syncTexts(results)[1] != want {
		t.Errorf("dry run: %v\n%s", err, strings.Join(syncTexts(results), "\n"))
	}

	commitOn(t, origin, "rf/fld-2-b", "other.txt", "pushed from elsewhere\n")
	results, err = syncStack(steps, false, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	want := "app#2 stopped: the local rf/fld-2-b and origin's have parted (1 commit here, 1 there): bring them together first"
	if got := syncTexts(results); got[1] != want || got[2] != "app#3 not reached" {
		t.Errorf("got:\n%s", strings.Join(got, "\n"))
	}
}
