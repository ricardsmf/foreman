package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"foreman/internal/agents"
	"foreman/internal/cleanup"
	"foreman/internal/config"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/platform"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		argv       []string
		jql, title string
	}{
		{nil, "project = FLD AND statusCategory != Done ORDER BY updated DESC", "FLD open tickets"},
		{[]string{"oo"}, "project = OO AND statusCategory != Done ORDER BY updated DESC", "OO open tickets"},
		{[]string{"assignee", "=", "currentUser()"}, "assignee = currentUser()", "custom JQL"},
	} {
		jql, title := ParseArgs(tc.argv)
		if jql != tc.jql || title != tc.title {
			t.Errorf("parseArgs(%q) = %q, %q; want %q, %q", tc.argv, jql, title, tc.jql, tc.title)
		}
	}
}

// ownPr is one of my PRs as the search returns it: fields, a JSON object's members ending in a
// comma, and the checks on its head commit.
func ownPr(t *testing.T, fields string, checks ...github.PrCheck) github.PrNode {
	t.Helper()
	b, err := json.Marshal(checks)
	if err != nil {
		t.Fatal(err)
	}
	var p github.PrNode
	doc := "{" + fields + `"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":` + string(b) + "}}}}]}}"
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatalf("%s: %v", doc, err)
	}
	return p
}

// What my PR waits on decides its status on the board and where it sits in the queue. A review
// check that fails means its reviews aren't in, not that CI failed.
func TestMyPrWaitsOn(t *testing.T) {
	oldCheck, oldIgnore := config.ReviewCheck, config.IgnoreChecks
	config.ReviewCheck, config.IgnoreChecks = "review-tier", []string{"post review-tier status"}
	t.Cleanup(func() { config.ReviewCheck, config.IgnoreChecks = oldCheck, oldIgnore })
	pass := github.PrCheck{Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS"}
	fail := github.PrCheck{Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE"}
	run := github.PrCheck{Name: "e2e", Status: "IN_PROGRESS"}
	short := github.PrCheck{Context: "review-tier", State: "FAILURE", Description: "High (db/migrations): needs 2 approvals on 0fab440, has 0"}
	met := github.PrCheck{Context: "review-tier", State: "SUCCESS", Description: "Low (docs only): 0 of 0 approvals"}
	poster := github.PrCheck{Name: "post review-tier status", Status: "COMPLETED", Conclusion: "CANCELLED"}
	const asked = `"reviewRequests":{"nodes":[{"requestedReviewer":{"login":"ana"}},{"requestedReviewer":{"name":"FLD"}},{"requestedReviewer":null}]},`
	const threads = `"reviewThreads":{"nodes":[
		{"isResolved":false,"comments":{"nodes":[{"author":{"login":"ana"}}]}},
		{"isResolved":false,"comments":{"nodes":[{"author":{"login":"Me"}}]}},
		{"isResolved":true,"comments":{"nodes":[{"author":{"login":"ana"}}]}}]},`
	for _, tc := range []struct {
		name          string
		draft         bool
		node          github.PrNode
		status, categ string
		group         queue.Group
		wait          string
	}{
		{"approved, CI passed", false, ownPr(t, `"reviewDecision":"APPROVED",`, pass), "approved ✓", "Done", queue.ToReview, "ready to merge"},
		{"approved, CI running", false, ownPr(t, `"reviewDecision":"APPROVED",`, pass, run), "approved ●", "In Progress", queue.Waiting, "approved, CI running"},
		{"CI failed", false, ownPr(t, asked, pass, fail, fail, github.PrCheck{Context: "deploy", State: "ERROR"}), "in review ✗", "Blocked", queue.NeedsYou, "✗ lint +1"},
		{"conflict", false, ownPr(t, `"mergeable":"CONFLICTING","baseRefName":"develop",`, pass), "conflict ✓", "Blocked", queue.NeedsYou, "conflicts with develop"},
		{"changes, no CI", false, ownPr(t, `"reviewDecision":"CHANGES_REQUESTED",`), "changes", "Blocked", queue.NeedsYou, "changes requested"},
		{"draft", true, ownPr(t, ""), "draft", "To Do", queue.Waiting, "draft"},
		{"a draft whose CI failed", true, ownPr(t, "", fail), "draft ✗", "Blocked", queue.NeedsYou, "✗ lint"},
		{"its reviews aren't in", false, ownPr(t, asked, pass, short, poster), "in review ✓", "To Do", queue.Waiting, "needs 2 approvals, has 0"},
		{"its reviews are in", false, ownPr(t, asked, pass, met, poster), "approved ✓", "Done", queue.ToReview, "ready to merge"},
		{"approved, the review check still short", false, ownPr(t, `"reviewDecision":"APPROVED",`, pass, short), "in review ✓", "To Do", queue.Waiting, "needs 2 approvals, has 0"},
		{"a thread to answer", false, ownPr(t, threads+asked, pass), "threads ✓", "Blocked", queue.NeedsYou, "1 thread to answer"},
		{"reviewers asked", false, ownPr(t, asked, pass), "in review ✓", "To Do", queue.Waiting, "with ana +1"},
		{"nobody asked", false, ownPr(t, "", pass), "in review ✓", "To Do", queue.Waiting, "no reviewer asked"},
	} {
		var p github.Pr
		p.WaitsOn(tc.draft, tc.node, "me")
		st, cat := github.MyStatus(p)
		g, wait := queue.PrWait(p, nil)
		if st != tc.status || cat != tc.categ || g != tc.group || wait != tc.wait {
			t.Errorf("%s: %q, %q, %s, %q; want %q, %q, %s, %q", tc.name, st, cat, GroupNames[g], wait, tc.status, tc.categ, GroupNames[tc.group], tc.wait)
		}
	}
	// The detail's checks say the same: the review check waits, the job that posts it isn't listed.
	var v github.PrView
	if err := json.Unmarshal([]byte(`{"statusCheckRollup":[{"name":"test","conclusion":"SUCCESS"},
		{"context":"review-tier","state":"FAILURE"},{"name":"post review-tier status","conclusion":"CANCELLED"}]}`), &v); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(github.Checks(v), "\n"); got != "## Checks\n\n- ○ review-tier waits for its reviews\n\n1/2 passed\n" {
		t.Errorf("checks:\n%s", got)
	}
	// What others did on it, bots and me aside, and since when it has been open for review.
	const said = `"headRefOid":"abc","createdAt":"2026-11-16T14:00:00Z","timelineItems":{"nodes":[{"createdAt":"2026-11-17T09:00:00Z"}]},
		"comments":{"nodes":[{"author":{"__typename":"User","login":"ana"},"createdAt":"2026-11-19T10:00:00Z"},
			{"author":{"__typename":"Bot","login":"github-actions"},"createdAt":"2026-11-19T12:00:00Z"},
			{"author":{"__typename":"User","login":"ME"},"createdAt":"2026-11-19T10:30:00Z"}]},
		"reviews":{"nodes":[{"author":{"__typename":"User","login":"rui"},"state":"APPROVED","submittedAt":"2026-11-19T11:00:00Z"},
			{"author":{"__typename":"User","login":"eva"},"state":"PENDING"}]},`
	var p github.Pr
	p.WaitsOn(false, ownPr(t, said, pass), "me")
	if p.News != "rui approved" || !p.NewsAt.Equal(time.Date(2026, 11, 19, 11, 0, 0, 0, time.UTC)) ||
		!p.Since.Equal(time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)) || p.Head != "abc" {
		t.Errorf("news %q at %v, open for review since %v, head %q", p.News, p.NewsAt, p.Since, p.Head)
	}
	// What I answered since isn't news: by a comment, or by a commit.
	answered := ownPr(t, strings.Replace(said, "2026-11-19T10:30:00Z", "2026-11-19T11:30:00Z", 1), pass)
	if what, _ := answered.News("me"); what != "" {
		t.Errorf("news I commented after: %q", what)
	}
	pushed := ownPr(t, said, pass)
	pushed.Commits.Nodes[0].Commit.CommittedDate = "2026-11-19T12:00:00Z"
	if what, _ := pushed.News("me"); what != "" {
		t.Errorf("news I pushed after: %q", what)
	}
	// Approved on top of another open PR of mine, it isn't mine to merge yet.
	if g, wait := queue.PrWait(github.Pr{Review: "approved", CI: "passed"}, &github.Pr{Number: 11}); g != queue.Waiting || wait != "approved, after #11" {
		t.Errorf("stacked and approved: %s, %q", GroupNames[g], wait)
	}
}

// An agent whose worktree is on the head commit of an open PR of mine has its work there to
// review: its report no longer waits on me, and its row names the PR.
func TestReportInAPr(t *testing.T) {
	testkit.TempState(t)
	put := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	main, wt := t.TempDir(), filepath.Join(t.TempDir(), "app-fld-1")
	gitDir := filepath.Join(main, ".git", "worktrees", "app-fld-1")
	put(filepath.Join(main, ".git", "HEAD"), "ref: refs/heads/main\n")
	put(filepath.Join(main, ".git", "packed-refs"), "# pack-refs with: peeled fully-peeled sorted\nc0ffee refs/heads/rf/fld-1-x\n")
	put(filepath.Join(gitDir, "HEAD"), "ref: refs/heads/rf/fld-1-x\n")
	put(filepath.Join(gitDir, "commondir"), "../..\n")
	put(filepath.Join(wt, ".git"), "gitdir: "+gitDir+"\n")
	if branch, commit := git.WorktreeHead(wt); branch != "rf/fld-1-x" || commit != "c0ffee" {
		t.Fatalf("worktreeHead = %q, %q", branch, commit)
	}
	testkit.MarkDispatched(t, "FLD-1", wt)
	agent := func(prs ...github.Pr) queue.Item {
		items := queue.Items(state.Load(), nil, prs)
		return items[slices.IndexFunc(items, func(it queue.Item) bool { return it.Kind == queue.AgentItem && it.Key == "FLD-1" })]
	}
	pr := github.Pr{Key: "app#5", Number: 5, Mine: true, Checkout: main, Branch: "rf/fld-1-x", Head: "c0ffee"}
	if it := agent(); it.Group != queue.ToReview || it.InPr != "" {
		t.Errorf("no PR: under %s, in %q", GroupNames[it.Group], it.InPr)
	}
	it := agent(pr)
	if _, what := queue.ItemLabel(it); it.Group != queue.Closed || it.InPr != "app#5" || !strings.Contains(what, "in #5") {
		t.Errorf("in a PR: under %s, in %q, %q", GroupNames[it.Group], it.InPr, what)
	}
	// Someone else's PR on that branch, or mine in another checkout, doesn't hold it.
	other, elsewhere := pr, pr
	other.Mine, elsewhere.Checkout = false, t.TempDir()
	if it := agent(other, elsewhere); it.Group != queue.ToReview {
		t.Errorf("not my PR here: under %s", GroupNames[it.Group])
	}
	// A commit the PR doesn't have yet: the report is to read again.
	put(filepath.Join(main, ".git", "refs", "heads", "rf", "fld-1-x"), "beef\n")
	if it := agent(pr); it.Group != queue.ToReview || it.InPr != "" {
		t.Errorf("a commit not pushed: under %s, in %q", GroupNames[it.Group], it.InPr)
	}
}

// Auto mode has a classifier review what the agent runs; only yolo skips every check.
func TestAgentArgsPermissionMode(t *testing.T) {
	mode := func(agent string) string {
		cmd := agents.Args(agent, "")
		if n := slices.Index(cmd, "--permission-mode"); n >= 0 {
			return cmd[n+1]
		}
		if slices.Contains(cmd, "--dangerously-skip-permissions") {
			return "skip"
		}
		return ""
	}
	for agent, want := range map[string]string{agents.Claude: "", agents.Auto: "auto", "Claude (yolo)": "skip"} {
		if got := mode(agent); got != want {
			t.Errorf("%s: permission mode %q, want %q", agent, got, want)
		}
	}
	for name, want := range map[string]string{"auto": agents.Auto, "Claude (auto)": agents.Auto, "yolo": "Claude (yolo)", "claude": agents.Claude} {
		if got, err := resolveAgent(name); got != want || err != nil {
			t.Errorf("resolveAgent(%q) = %q, %v", name, got, err)
		}
	}
}

func TestParseDispatchArgs(t *testing.T) {
	a, err := parseDispatchArgs([]string{"--repo", "foreman", "--agent", "claude", "add", "a", "flag"}, nil)
	if err != nil || a.repo != "foreman" || a.agent != "claude" || a.text != "add a flag" {
		t.Errorf("task: %+v, %v", a, err)
	}
	a, err = parseDispatchArgs([]string{"--repo", "foreman", "--notify", "--", "-v", "is", "a", "flag"}, nil)
	if err != nil || !a.notify || a.text != "-v is a flag" {
		t.Errorf("a task after --: %+v, %v", a, err)
	}
	a, err = parseDispatchArgs([]string{"--ticket", "FLD-1", "-"}, strings.NewReader("look at x\n"))
	if err != nil || a.ticket != "FLD-1" || a.text != "look at x" {
		t.Errorf("ticket with stdin: %+v, %v", a, err)
	}
	for _, argv := range [][]string{
		{"--no-worktree", "do", "it"},          // a task without a repo has no checkout
		{"--repo", "foreman"},                  // a task without text
		{"--ticket", "FLD-1", "--pr", "app#1"}, // both
		{"--pr", "app#1", "--repo", "foreman"}, // a review has its checkout
		{"--pr", "app#1", "--title", "t"},      // a review has its PR's title
		{"--fix", "app#1"},                     // a fix is of a PR
		{"--pr", "app#1", "--fix", "--no-worktree"},
		{"--pr", "app#1", "--fix", "--repo", "foreman"},
		{"--ticket", "FLD-1", "--title", "t"}, // a ticket has its summary
		{"--no-scope", "do", "it"},            // only a ticket is scoped first
		{"--nope"},
	} {
		if _, err := parseDispatchArgs(argv, nil); err == nil {
			t.Errorf("parseDispatchArgs(%q) took it", argv)
		}
	}
}

func TestResolveRepo(t *testing.T) {
	repos := []string{"/w/code/foreman", "/w/code/app", "/p/app"}
	for arg, want := range map[string]string{"foreman": "/w/code/foreman", "Foreman": "/w/code/foreman", "/p/app": "/p/app"} {
		if got, err := resolveRepo(arg, repos); got != want || err != nil {
			t.Errorf("resolveRepo(%q) = %q, %v; want %q", arg, got, err, want)
		}
	}
	if _, err := resolveRepo("app", repos); err == nil || !strings.Contains(err.Error(), "give its path") {
		t.Errorf("two repos named app: %v", err)
	}
	if _, err := resolveRepo("nope", repos); err == nil {
		t.Error("found a repo that isn't there")
	}
}

func TestGithubName(t *testing.T) {
	if got := githubName("https://github.com/Owner/Reports-App/pull/12", "x"); got != "Reports-App" {
		t.Errorf("githubName = %q", got)
	}
	if got := githubName("", "x"); got != "x" {
		t.Errorf("githubName without a URL = %q", got)
	}
}

// foreman repos lists the repos a dispatch takes with the agent each starts on, and marks the one
// a directory is in, from inside a worktree too.
func TestRepos(t *testing.T) {
	testkit.TempState(t)
	root := t.TempDir()
	old := paths.RepoRoots
	paths.RepoRoots = []string{root}
	t.Cleanup(func() { paths.RepoRoots = old })
	app, tool, worktree := filepath.Join(root, "app"), filepath.Join(root, "tool"), filepath.Join(root, "tool-task-1")
	for _, r := range []string{app, tool} {
		testkit.Git(t, root, "init", "-q", "-b", "main", r)
		testkit.Git(t, r, "commit", "-q", "--allow-empty", "-m", "base")
	}
	testkit.Git(t, tool, "worktree", "add", "-q", worktree)
	if _, err := state.Update(func(s *state.State) { s.AgentByRepo[tool] = agents.Auto }); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(worktree, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := RunRepos([]string{"--json", "--in", sub}, &out); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Repos  []repoInfo
		Agents []agents.Agent
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []repoInfo{{Name: "app", Path: app, Agent: agents.Claude}, {Name: "tool", Path: tool, Agent: agents.Auto, Here: true}}
	if !slices.Equal(got.Repos, want) || !slices.Equal(got.Agents, agents.All) {
		t.Errorf("repos --json = %+v, agents %+v; want %+v", got.Repos, got.Agents, want)
	}

	out.Reset()
	if err := RunRepos([]string{"--in", root}, &out); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 2 || !strings.HasSuffix(lines[1], agents.Auto) || strings.Contains(out.String(), "here") {
		t.Errorf("repos outside every repo:\n%s", out.String())
	}

	// --origin marks the repo whose origin is the same repo, by whatever URL each reaches it: a
	// pane on another host is in a clone of its own.
	testkit.Git(t, app, "remote", "add", "origin", "https://github.com/o/app.git")
	testkit.Git(t, tool, "remote", "add", "origin", "ssh://git@git.example.com:2222/O/Tool.git")
	for origin, want := range map[string]string{
		"git@github.com:o/tool.git\r\n":  "tool",
		"https://git.example.com/O/tool": "tool",
		"git@github.com:o/app":           "app",
		"https://github.com/o/other.git": "",
		"":                               "",
	} {
		out.Reset()
		if err := RunRepos([]string{"--json", "--in", root, "--origin", origin}, &out); err != nil {
			t.Fatal(err)
		}
		var got struct{ Repos []repoInfo }
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		here := ""
		for _, r := range got.Repos {
			if r.Here {
				here += r.Name
			}
		}
		if here != want {
			t.Errorf("--origin %q: here is %q; want %q", origin, here, want)
		}
	}
}

// --notify shows how a dispatch ended where nobody reads its output: the result line, or why it
// didn't start.
func TestDispatchNotifies(t *testing.T) {
	rextest.Use(t)
	oldEvidence := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	root := t.TempDir()
	oldRoots, oldNotify := paths.RepoRoots, platform.Notify
	paths.RepoRoots = []string{root}
	var told [][3]string
	platform.Notify = func(title, text, session string) error {
		told = append(told, [3]string{title, text, session})
		return nil
	}
	t.Cleanup(func() { paths.RepoRoots, platform.Notify, paths.EvidenceRoot = oldRoots, oldNotify, oldEvidence })
	origin, repo := filepath.Join(root, "origin.git"), filepath.Join(root, "tool")
	testkit.Git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "remote", "add", "origin", origin)
	testkit.Git(t, repo, "push", "-q", "origin", "main")

	if err := RunDispatch([]string{"--notify", "--repo", "nope", "--agent", "claude", "do it"}); err == nil {
		t.Error("dispatched to a repo that isn't there")
	}
	if len(told) != 1 || told[0][0] != "foreman didn't dispatch" || !strings.Contains(told[0][1], `no repo "nope"`) || told[0][2] != "" {
		t.Errorf("a failed dispatch told %q", told)
	}
	if err := RunDispatch([]string{"--notify", "--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 2 || told[1][0] != "foreman" || !strings.Contains(told[1][1], "Claude is working on task:tool-1") {
		t.Errorf("a dispatch told %q", told)
	}
	// A click on it shows the agent's session.
	if session := state.Load().Dispatched["task:tool-1"].Session; session == "" || told[1][2] != session {
		t.Errorf("a dispatch's notification shows session %q, want %q", told[1][2], session)
	}
	if err := RunDispatch([]string{"--repo", "nope", "do it"}); err == nil || len(told) != 2 {
		t.Errorf("without --notify: %v, told %q", err, told)
	}
}

// wait returns once a working agent stops; one that isn't working gets the settle time to start,
// so a reply sent just before isn't missed.
func TestWaitIdle(t *testing.T) {
	run := func(states ...string) (queue.Item, time.Duration, error) {
		n := 0
		look := func() (queue.Item, error) {
			it := queue.Item{Key: "FLD-1", Agent: states[min(n, len(states)-1)]}
			n++
			return it, nil
		}
		var slept time.Duration
		it, err := waitIdle(look, time.Minute, 10*time.Second, 2*time.Second, func(d time.Duration) { slept += d })
		return it, slept, err
	}
	if it, slept, err := run("done", "working", "working", "blocked"); err != nil || it.Agent != "blocked" || slept != 6*time.Second {
		t.Errorf("a reply that starts work: %q after %s, %v", it.Agent, slept, err)
	}
	if it, slept, err := run("idle"); err != nil || it.Agent != "idle" || slept != 10*time.Second {
		t.Errorf("an agent that never starts: %q after %s, %v", it.Agent, slept, err)
	}
	if it, _, err := run("working", ""); err != nil || it.Agent != "" {
		t.Errorf("a session that closes: %q, %v", it.Agent, err)
	}
	var timedOut ExitError
	if _, slept, err := run("working"); !errors.As(err, &timedOut) || timedOut.Code != waitTimeout ||
		!strings.Contains(err.Error(), "still working after 1m0s") || slept != time.Minute {
		t.Errorf("an agent that keeps working: after %s, %v", slept, err)
	}
}

// wait says why the agent stopped, after the line it always printed, with an exit code for each.
func TestWaitSaysWhy(t *testing.T) {
	noPane := func(queue.Item) (string, error) { t.Error("read the pane"); return "", nil }
	stopped := func(it queue.Item, capture func(queue.Item) (string, error)) (string, int) {
		var out strings.Builder
		code := writeStopped(&out, it, capture)
		return out.String(), code
	}

	t.Run("done", func(t *testing.T) {
		report := filepath.Join(t.TempDir(), "report.md")
		if err := os.WriteFile(report, []byte("\n# Wait says why the agent stopped.\n\nDetails.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, code := stopped(queue.Item{Key: "task:foreman-14", Agent: "done", Report: report}, noPane)
		if code != waitDone || out != "task:foreman-14 done\ndone: Wait says why the agent stopped.\n" {
			t.Errorf("exit %d:\n%s", code, out)
		}
		out, code = stopped(queue.Item{Key: "FLD-1"}, noPane)
		if code != waitDone || out != "FLD-1 closed\ndone: no report\n" {
			t.Errorf("closed without a report, exit %d:\n%s", code, out)
		}
	})

	t.Run("blocked", func(t *testing.T) {
		it := queue.Item{Key: "FLD-2", Agent: "blocked", Session: "s1"}
		screen := "⏺ Reading files\n" + strings.Repeat("output\n", 20) +
			"╭─────────────────╮\n│ Bash command    │\n│                 │\n│   rm -rf dist   │\n│ Do you want to proceed? │\n│ ❯ 1. Yes        │\n│   2. No         │\n╰─────────────────╯\n  Esc to cancel\n"
		out, code := stopped(it, func(got queue.Item) (string, error) {
			if got.Session != "s1" {
				t.Errorf("captured %q", got.Session)
			}
			return screen, nil
		})
		token := queue.SeenToken("blocked", screen)
		want := "FLD-2 blocked\nblocked: its pane asks\n  output\n  output\n  output\n" +
			"   Bash command\n     rm -rf dist\n   Do you want to proceed?\n   ❯ 1. Yes\n     2. No\n    Esc to cancel\n" +
			"seen " + token + ": foreman reply --seen " + token + " FLD-2 TEXT answers what this shows\n"
		if code != waitBlocked || out != want {
			t.Errorf("exit %d:\n%s\nwant:\n%s", code, out, want)
		}

		out, code = stopped(queue.Item{Key: "FLD-2", Agent: "error"}, func(queue.Item) (string, error) { return "", errors.New("no block") })
		if code != waitBlocked || out != "FLD-2 error\nblocked: its pane can't be read: no block\n" {
			t.Errorf("unreadable pane, exit %d:\n%s", code, out)
		}
	})
}

func TestReplyAllowed(t *testing.T) {
	for _, tc := range []struct {
		agent string
		now   bool
		ok    bool
	}{
		{"blocked", false, true},
		{"done", false, true},
		{"working", false, false},
		{"working", true, true},
		{"", true, false},
	} {
		if err := ReplyAllowed(queue.Item{Key: "FLD-1", Agent: tc.agent}, tc.now); (err == nil) != tc.ok {
			t.Errorf("reply to %q, now %t: %v", tc.agent, tc.now, err)
		}
	}
}

// reply --seen types only while the pane shows what the token was made from: a permission prompt
// answered in the meantime refuses the reply, rather than typing "1" as a message.
func TestReplyRefusesAfterTheScreenChanged(t *testing.T) {
	it := queue.Item{Kind: queue.AgentItem, Key: "reports-app#1260", Agent: "blocked", Session: "s1"}
	prompt := "Do you want to proceed?\n❯ 1. Yes\n  2. No\n"
	screen := prompt
	capture := func(got queue.Item) (string, error) {
		if got.Session != "s1" {
			t.Errorf("captured session %q", got.Session)
		}
		return screen, nil
	}
	infos := []agentInfo{{Key: it.Key}, {Key: "closed"}}
	addSeen(infos, []queue.Item{it, {Kind: queue.AgentItem, Key: "closed"}}, capture)
	seen := infos[0].Seen
	if seen != queue.SeenToken("blocked", prompt) || infos[1].Seen != "" {
		t.Fatalf("agents --json tokens: %+v", infos)
	}
	if err := queue.StillSeen(it, seen, capture); err != nil {
		t.Errorf("unchanged pane: %v", err)
	}

	screen = "⏺ Bash(npm test)\n✻ Working…\n❯ \n"
	err := queue.StillSeen(it, seen, capture)
	if err == nil || !strings.Contains(err.Error(), "foreman screen reports-app#1260 again") || !strings.Contains(err.Error(), "its pane changed") {
		t.Errorf("answered prompt: %v", err)
	}

	screen, it.Agent = prompt, "idle"
	if err := queue.StillSeen(it, seen, capture); err == nil || !strings.Contains(err.Error(), "it was blocked and is idle now") {
		t.Errorf("state changed: %v", err)
	}

	failing := func(queue.Item) (string, error) { return "", errors.New("no session s1") }
	if err := queue.StillSeen(it, seen, failing); err == nil {
		t.Error("sent without reading the pane")
	}
}

// The agents command reports what the queue shows, by key in any case.
func TestAgentsCommand(t *testing.T) {
	testkit.TempState(t)
	testkit.MarkDispatched(t, "task:foreman-1", "/w/foreman-task-1")
	testkit.MarkDispatched(t, "FLD-2", "/w/app-fld-2")
	_, _ = state.Update(func(s *state.State) {
		s.Change("task:foreman-1", func(d *state.Dispatched) { d.Session, d.Agent, d.Title = "s1", agents.Claude, "Add a flag" })
	})
	s := state.Load()
	items := queue.Items(s, []rex.Session{{ID: "s1", Label: "task-foreman-1-add-a-flag", State: "blocked"}}, nil)

	it, err := findItem(items, "TASK:Foreman-1")
	if err != nil || it.Agent != "blocked" {
		t.Fatalf("findItem = %+v, %v", it, err)
	}
	if _, err := findItem(items, "FLD-9"); err == nil {
		t.Error("found an agent that was never dispatched")
	}

	a := AgentInfoOf(it, s)
	if a.Kind != "task" || a.Group != "needs you" || a.State != "blocked" || a.Agent != agents.Claude || a.ReportAt == nil || a.Title != "Add a flag" {
		t.Errorf("agentInfo = %+v", a)
	}
	var infos []agentInfo
	for _, it := range items {
		infos = append(infos, AgentInfoOf(it, s))
	}
	var out strings.Builder
	if err := writeAgents(&out, infos); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"needs you  task:foreman-1  blocked   Add a flag  report", "review     FLD-2           closed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("agents output lacks %q:\n%s", want, out.String())
		}
	}
}

// cleanup with no keys takes what ^x ticks; with keys, only those, and only when they're ready.
func TestPickCandidates(t *testing.T) {
	all := []cleanup.Candidate{
		{Key: "FLD-1"},
		{Key: "FLD-2", Dirty: true},
		{Key: "task:app-1", Agent: "working"},
	}
	if got, _ := pickCandidates(all, nil); len(got) != 1 || got[0].Key != "FLD-1" {
		t.Errorf("default = %+v", got)
	}
	if got, err := pickCandidates(all, []string{"fld-2"}); err != nil || len(got) != 1 || got[0].Key != "FLD-2" {
		t.Errorf("by key = %+v, %v", got, err)
	}
	if _, err := pickCandidates(all, []string{"FLD-9"}); err == nil {
		t.Error("picked a dispatch that isn't a candidate")
	}
}

func TestCommandArgs(t *testing.T) {
	if _, err := parseFlags(newFlags("report"), nil, 1); err == nil || !strings.Contains(err.Error(), "takes 1 argument") {
		t.Errorf("report without a key: %v", err)
	}
	// Options go before or after the key.
	for _, argv := range [][]string{{"--lines", "0", "FLD-1"}, {"FLD-1", "--lines", "0"}} {
		fs := newFlags("screen")
		lines := fs.Int("lines", 40, "")
		if keys, err := parseFlags(fs, argv, 1); err != nil || *lines != 0 || !slices.Equal(keys, []string{"FLD-1"}) {
			t.Errorf("screen %q: %q, %v, lines %d", argv, keys, err, *lines)
		}
	}
	fs := newFlags("cleanup")
	dry := fs.Bool("dry-run", false, "")
	if keys, err := parseFlags(fs, []string{"FLD-1", "--dry-run", "FLD-2"}, -1); err != nil || !*dry || len(keys) != 2 {
		t.Errorf("cleanup: %q, %v, dry %t", keys, err, *dry)
	}
}

func TestAskerKey(t *testing.T) {
	s := state.State{
		Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/app-fld-1", Session: "session:a"}, "fix:app#7": {Dir: "/w/app-fld-1", Session: "session:b"},
			"task:app-2": {Dir: "/w/app-task-2"}},
		Panes: map[string]string{"session:a": "block:a", "session:b": "block:b"},
	}
	for _, tc := range []struct{ block, cwd, want string }{
		{"block:a", "/elsewhere", "FLD-1"},
		// Two dispatches in one worktree: the pane says which.
		{"block:b", "/w/app-fld-1", "fix:app#7"},
		{"", "/w/app-task-2/src/lib", "task:app-2"},
		{"block:z", "/w/app-task-2", "task:app-2"},
	} {
		if got, err := askerKey(s, tc.block, tc.cwd); got != tc.want || err != nil {
			t.Errorf("askerKey(%q, %q) = %q, %v; want %q", tc.block, tc.cwd, got, err, tc.want)
		}
	}
	// A sibling directory sharing the worktree's prefix isn't in it.
	if _, err := askerKey(s, "", "/w/app-task-22"); err == nil {
		t.Error("took /w/app-task-22 for /w/app-task-2")
	}
}

func TestParseDispatchArgsFix(t *testing.T) {
	a, err := parseDispatchArgs([]string{"--pr", "app#1", "--fix", "--title", "Comments", "--agent", "auto", "the", "nits"}, nil)
	if err != nil || !a.fix || a.pr != "app#1" || a.title != "Comments" || a.text != "the nits" {
		t.Errorf("fix: %+v, %v", a, err)
	}
	if a, err := parseDispatchArgs([]string{"--pr", "app#1"}, nil); err != nil || a.fix {
		t.Errorf("review: %+v, %v", a, err)
	}
}

// --dry-run and --json only look: a dispatch whose worktree is gone keeps its record and report until
// a cleanup removes it.
func TestCleanupLooksWithoutRemoving(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	testkit.MarkDispatched(t, "task:app-1", filepath.Join(t.TempDir(), "gone"))
	report := filepath.Join(state.EvidenceDir("task:app-1"), "report.md")
	testkit.WriteFile(t, report, "# done\n")
	there := func() bool {
		_, ok := state.Load().Dispatched["task:app-1"]
		return ok && paths.Exists(report)
	}
	for _, flag := range []string{"--dry-run", "--json"} {
		var out strings.Builder
		if err := RunCleanup([]string{flag}, &out); err != nil {
			t.Fatal(err)
		}
		if !there() || !strings.Contains(out.String(), "worktree gone") {
			t.Fatalf("%s: still there %t, printed %q", flag, there(), out.String())
		}
	}
	var out strings.Builder
	if err := RunCleanup(nil, &out); err != nil || there() {
		t.Errorf("cleanup: %v, still there %t", err, there())
	}
}
