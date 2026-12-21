package core

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/github/githubtest"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// Cleanup notes the branch a ticket's worktree was on, for the ticket's next dispatch, which
// drops the note. A task has one branch and gets none.
func TestCleanupRemembersTheTicketsBranch(t *testing.T) {
	testkit.TempState(t)
	root := t.TempDir()
	repo, ticket, task := filepath.Join(root, "repo"), filepath.Join(root, "repo-fld-1"), filepath.Join(root, "repo-task-1")
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", "-b", "rf/fld-1-page", ticket)
	testkit.Git(t, repo, "worktree", "add", "-q", "-b", "rf/a-task", task)
	testkit.MarkDispatched(t, "FLD-1", ticket)
	testkit.MarkDispatched(t, "task:repo-1", task)

	msg := RemoveCandidates([]CleanupCandidate{{Key: "FLD-1", Dir: ticket, Repo: repo}, {Key: "task:repo-1", Dir: task, Repo: repo}})
	if msg.Removed != 2 || len(msg.Errs) != 0 {
		t.Fatalf("cleaned = %+v", msg)
	}
	if got := state.Load().Branches; !maps.Equal(got, map[string]string{"FLD-1": "rf/fld-1-page"}) {
		t.Errorf("branches = %v, want FLD-1 on rf/fld-1-page", got)
	}
	MarkDispatched("FLD-1", "Page", ticket, "", AgentClaude, "")
	if got := state.Load().Branches; len(got) != 0 {
		t.Errorf("after the next dispatch: branches = %v", got)
	}
}

// A dispatch that reuses a ticket branch diffs from where it started, leaving out the branch's
// earlier commits; a review records no start.
func TestDiffFromReusedBranch(t *testing.T) {
	testkit.TempState(t)
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "branch", "rf/fld-5-thing")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	// A previous dispatch's unpushed commit on the local ticket branch.
	testkit.Git(t, repo, "checkout", "-q", "-b", "rf/fld-5-thing", "origin/rf/fld-5-thing")
	testkit.WriteFile(t, filepath.Join(repo, "earlier.txt"), "a previous agent's\n")
	testkit.Git(t, repo, "add", ".")
	testkit.Git(t, repo, "commit", "-q", "-m", "earlier work")
	testkit.Git(t, repo, "checkout", "-q", "develop")

	cwd, _, err := git.PrepareWorktree(repo, repo+"-fld-5", jira.Issue{Key: "FLD-5", Summary: "Thing"}, "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	start := git.HeadCommit(cwd)
	MarkDispatched("FLD-5", "Thing", cwd, "s", AgentClaude, start)
	testkit.WriteFile(t, filepath.Join(cwd, "mine.txt"), "this agent's\n")
	testkit.Git(t, cwd, "add", ".")
	testkit.Git(t, cwd, "commit", "-q", "-m", "my work")

	recorded := state.Load().Dispatched["FLD-5"].StartedFrom
	if recorded != start || start == "" {
		t.Fatalf("recorded %q, want the dispatch's HEAD %q", recorded, start)
	}
	from := DiffFrom(cwd, false, recorded)
	if from != start {
		t.Errorf("diffFrom = %s, want the recorded %s", from, start)
	}
	if files := testkit.Git(t, cwd, "diff", "--name-only", from); files != "mine.txt" {
		t.Errorf("diff shows %q, want only this agent's mine.txt", files)
	}
	// What the merge-base alone would show, for a dispatch recorded before starts were.
	if files := testkit.Git(t, cwd, "diff", "--name-only", DiffFrom(cwd, false, "")); files != "earlier.txt\nmine.txt" {
		t.Errorf("fallback diff shows %q, want the earlier commit too", files)
	}

	// Dispatching again, as a review would, records no start and drops the old one.
	MarkDispatched("FLD-5", "Thing", cwd, "s", AgentClaude, "")
	if got := state.Load().Dispatched["FLD-5"].StartedFrom; got != "" {
		t.Errorf("a dispatch without a start kept %q", got)
	}
}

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

func TestQueueItems(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	report := func(key string, files ...string) {
		dir := state.EvidenceDir(key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range append(files, "report.md") {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("# done\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	report("FLD-1", "01-list.png", "demo.webm", "tui.txt")
	report("repo#7")
	report("FLD-4")
	s := state.State{
		Dispatched: map[string]state.Dispatched{
			"FLD-1": {Dir: "/w/1", Session: "s1"}, "FLD-2": {Dir: "/w/2", Session: "s2"}, "FLD-3": {Dir: "/w/3", Session: "s3"},
			"FLD-4": {Dir: "/w/4", Session: "s4"}, "repo#7": {Dir: "/w/7", Session: "s7"}, "FLD-5": {Dir: "/w/5", Session: "s5"},
		},
		Dismissed: map[string]string{},
	}
	// FLD-2 asks, FLD-3 works, FLD-5 finished without a report, FLD-4's session is closed.
	sessions := []rex.Session{{ID: "s1", Label: "fld-1-a", State: "done"}, {ID: "s2", Label: "fld-2-b", State: "blocked"}, {ID: "s3", Label: "fld-3-c", State: "working"}, {ID: "s7", Label: "review-repo-7", State: "idle"}, {ID: "s5", Label: "fld-5-e", State: "done"}}
	prs := []github.Pr{
		{Key: "repo#9", Mine: true, CI: "failed", Failing: []string{"test"}},
		{Key: "repo#10", Mine: true, Review: "approved", CI: "passed"},
		{Key: "repo#11", Category: "Blocked"},
	}
	groups := func(items []QueueItem) map[string]Group {
		out := map[string]Group{}
		for _, it := range items {
			out[it.Key] = it.Group
		}
		return out
	}
	items := QueueItems(s, sessions, prs)
	want := map[string]Group{"FLD-2": NeedsYou, "repo#9": NeedsYou, "FLD-1": ToReview, "FLD-4": ToReview, "repo#7": ToReview, "repo#10": ToReview, "FLD-3": Working, "FLD-5": Idle}
	if got := groups(items); !maps.Equal(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
	// Agents that ask come before my PRs.
	if items[0].Key != "FLD-2" || items[1].Key != "repo#9" || items[len(items)-1].Key != "FLD-5" {
		t.Errorf("order = %v", items)
	}
	first := items[slices.IndexFunc(items, func(it QueueItem) bool { return it.Key == "FLD-1" })]
	if first.Shots != 2 || first.Videos != 1 {
		t.Errorf("FLD-1 evidence = %d shots, %d videos", first.Shots, first.Videos)
	}

	// Marking reviewed moves a report down to idle, or closed once its session goes; it stays listed.
	s.Dismissed["FLD-1"] = first.Sig
	if got := groups(QueueItems(s, sessions, prs))["FLD-1"]; got != Idle {
		t.Errorf("reviewed FLD-1 = %v, want idle", got)
	}
	sessions = slices.DeleteFunc(sessions, func(r rex.Session) bool { return r.ID == "s1" })
	if got, ok := groups(QueueItems(s, sessions, prs))["FLD-1"]; !ok || got != Closed {
		t.Errorf("FLD-1 with its session closed = %v (listed %t), want closed", got, ok)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(state.EvidenceDir("FLD-1"), "report.md"), later, later); err != nil {
		t.Fatal(err)
	}
	if got := groups(QueueItems(s, sessions, prs))["FLD-1"]; got != ToReview {
		t.Errorf("FLD-1 with a new report = %v, want review", got)
	}
	// A reviewed PR waits with the rest until what it waits on changes.
	pr := items[slices.IndexFunc(items, func(it QueueItem) bool { return it.Kind == PrItem && it.Key == "repo#9" })]
	s.Dismissed[pr.DismissKey()] = pr.Sig
	if got := groups(QueueItems(s, sessions, prs))["repo#9"]; got != Waiting {
		t.Errorf("reviewed repo#9 = %v, want waiting", got)
	}

	// A review agent and its PR share a key; marking the PR reviewed leaves the agent's report.
	s.Dispatched["repo#9"] = state.Dispatched{Dir: "/w/9"}
	report("repo#9")
	agent := slices.IndexFunc(QueueItems(s, sessions, prs), func(it QueueItem) bool { return it.Kind == AgentItem && it.Key == "repo#9" })
	if got := QueueItems(s, sessions, prs)[agent].Group; got != ToReview {
		t.Errorf("repo#9's agent = %v after its PR was marked reviewed, want review", got)
	}

	// A closed agent can be dropped; it shows again when its session reopens.
	s.Change("FLD-4", func(d *state.Dispatched) { d.Hidden = true })
	if _, ok := groups(QueueItems(s, sessions, prs))["FLD-4"]; ok {
		t.Error("hidden FLD-4 still listed")
	}
	sessions = append(sessions, rex.Session{ID: "s4", Label: "fld-4-d", State: "idle"})
	if _, ok := groups(QueueItems(s, sessions, prs))["FLD-4"]; !ok {
		t.Error("FLD-4 not listed with its session open again")
	}
}

// Within a group a repo's items sit together, the repo with the newest report first.
func TestQueueGroupsByRepo(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	at := time.Now()
	report := func(key string, ago time.Duration) {
		dir := state.EvidenceDir(key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "report.md")
		if err := os.WriteFile(p, []byte("# done\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at.Add(-ago), at.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	report("FLD-1", 3*time.Minute)       // app, oldest
	report("task:tool-1", 2*time.Minute) // tool
	report("FLD-2", time.Minute)         // app, newest
	s := state.State{
		Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/gone/app-fld-1"}, "FLD-2": {Dir: "/gone/app-fld-2"}, "task:tool-1": {Dir: "/gone/tool-task-1"}},
		Dismissed:  map[string]string{},
	}
	var got []string
	for _, it := range QueueItems(s, nil, nil) {
		got = append(got, it.Repo+" "+it.Key)
	}
	if want := []string{"app FLD-2", "app FLD-1", "tool task:tool-1"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestFindSession(t *testing.T) {
	sessions := []rex.Session{
		{ID: "session:a", Label: "fld-1704", State: "done"},
		{ID: "session:b", Label: "review-reports-app-1185-x", State: "idle"},
		{ID: "session:d", Label: "fix-reports-app-1185-address-review", State: "idle"},
		{ID: "session:c", Label: "fld-17040-other", State: "working"},
	}
	for _, tc := range []struct{ key, recorded, want string }{
		{"FLD-1704", "session:c", "session:c"},                 // the recorded ID wins
		{"FLD-1704", "fld-1704-test-work-orders", "session:a"}, // renamed: matched by the key
		{"reports-app#1185", "gone", "session:b"},
		{"fix:reports-app#1185", "gone", "session:d"}, // a fix's session isn't its review's
		{"FLD-170", "", ""},                           // a prefix of another key doesn't match
		{"FLD-1679", "", ""},
	} {
		got, _ := rex.FindSession(sessions, tc.key, tc.recorded)
		if got.ID != tc.want {
			t.Errorf("findSession(%s, %s) = %q, want %q", tc.key, tc.recorded, got.ID, tc.want)
		}
	}
	s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1704": {Dir: "/w", Session: "fld-1704-test-work-orders"}, "FLD-1679": {Dir: "/w"}}}
	if got := SessionFixes(s, sessions); !maps.Equal(got, map[string]string{"FLD-1704": "session:a"}) {
		t.Errorf("sessionFixes = %v", got)
	}
}

func TestStaleDismissals(t *testing.T) {
	s := state.State{
		Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1"}},
		Dismissed:  map[string]string{"FLD-1": "a", "FLD-9": "b", "pr:repo#2": "c", "pr:repo#3": "d", "repo#2": "e"},
	}
	prs := []github.Pr{{Key: "repo#2", Mine: true, Category: "Blocked"}, {Key: "repo#3", Mine: true, Category: "In Progress"}}
	got := StaleDismissals(s, prs)
	slices.Sort(got)
	if !slices.Equal(got, []string{"FLD-9", "pr:repo#3", "repo#2"}) {
		t.Errorf("staleDismissals = %v", got)
	}
}

// The prompt reaches the agent as one argument, whatever it holds, from a file larger than the
// 64 KB an older Rex server takes in a request. One larger than an argument can be on this system,
// which is 128 KB on Linux, stays in its file, and the agent is told to read it.
func TestAgentCommandPassesThePrompt(t *testing.T) {
	head := "# FLD-1: \"x\" $HOME `y`\n\n"
	for _, size := range []int{100_000, 200_000, 1_000_000} {
		file := filepath.Join(t.TempDir(), "prompt.md")
		prompt := head + strings.Repeat("a", size)
		if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := agentCommand(AgentClaude, file)
		// Stand in for the agent: print the last argument. The shell, its script and the file come first.
		cmd = append(cmd[:4:4], "/usr/bin/printf", "%s")
		out, err := exec.Command(cmd[0], cmd[1:]...).Output()
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		whole := size < 120_000 || (runtime.GOOS != "linux" && size < 900_000)
		switch got := string(out); {
		case whole && got != prompt:
			t.Errorf("got %d bytes, want the %d-byte prompt", len(got), len(prompt))
		case !whole && (len(got) > 1000 || !strings.Contains(got, file)):
			t.Errorf("a %d-byte prompt: got %d bytes, want the agent told to read %s", size, len(got), file)
		}
	}
}

// Claude's --add-dir and --mcp-config take lists: the prompt after them would be read as one more.
func TestAgentCommandEndsClaudeOptions(t *testing.T) {
	for _, agent := range []string{AgentClaude, AgentAuto, "Claude (yolo)"} {
		cmd := agentCommand(agent, "prompt.md")
		if cmd[len(cmd)-1] != "--" {
			t.Errorf("%s: %q should end with --", agent, cmd)
		}
	}
}

// The prompt names the skill only when the dispatch asks for it, ahead of the workflow that overrides it.
func TestTicketPromptNamesPotetoSkill(t *testing.T) {
	testkit.TempState(t)
	d := Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}}
	if p := TicketPrompt(d, "/r/one", "rf/fld-1-thing", "the ticket", ""); strings.Contains(p, "poteto") {
		t.Errorf("a plain dispatch mentions poteto-mode:\n%s", p)
	}
	p := TicketPrompt(d, "/r/one", "rf/fld-1-thing", "the ticket", "/plugins/pstack/1.0/skills/poteto-mode/SKILL.md")
	skill, workflow := strings.Index(p, "read `/plugins/pstack/1.0/skills/poteto-mode/SKILL.md`"), strings.Index(p, "## Workflow")
	if skill < 0 || workflow < skill {
		t.Errorf("skill at %d, workflow at %d:\n%s", skill, workflow, p)
	}
}

// The skill's path follows whichever pstack version Claude Code has installed.
func TestPotetoSkillFromInstalledPlugins(t *testing.T) {
	old := paths.InstalledPlugins
	t.Cleanup(func() { paths.InstalledPlugins = old })
	dir := t.TempDir()
	paths.InstalledPlugins = filepath.Join(dir, "installed_plugins.json")
	if _, err := potetoSkill(); err == nil {
		t.Error("no error without installed_plugins.json")
	}
	install := filepath.Join(dir, "pstack", "2.0")
	record := fmt.Sprintf(`{"version":2,"plugins":{"pstack@cursor-plugins":[{"installPath":%q}]}}`, install)
	if err := os.WriteFile(paths.InstalledPlugins, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := potetoSkill(); err == nil {
		t.Error("no error when the listed install has no skill")
	}
	want := filepath.Join(install, "skills", "poteto-mode", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := potetoSkill(); got != want || err != nil {
		t.Errorf("potetoSkill() = %q, %v; want %q", got, err, want)
	}
}

// A repo starts on the agent last dispatched there, else on Claude.
func TestDefaultAgentFollowsTheRepo(t *testing.T) {
	used, fresh := t.TempDir(), t.TempDir()
	s := state.State{AgentByRepo: map[string]string{used: AgentAuto, "/gone": "gone"}}
	if a := DefaultAgent(s, fresh); a != AgentClaude {
		t.Errorf("a repo never dispatched in starts on %s", a)
	}
	if a := DefaultAgent(s, used); a != AgentAuto {
		t.Errorf("the last agent used there lost to %s", a)
	}
	if a := DefaultAgent(s, "/gone"); a != AgentClaude {
		t.Errorf("an agent that no longer exists gave %s", a)
	}
}

// The agent is told the repo's skills it can invoke.
func TestTicketPromptNamesRepoSkills(t *testing.T) {
	testkit.TempState(t)
	cwd := testkit.SkillRepo(t, "fld-verify", "fld-tdd", "fld-watch!")
	d := Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}, Agent: AgentClaude}
	p := TicketPrompt(d, cwd, "rf/fld-1-thing", "the ticket", "")
	skills, workflow := strings.Index(p, "its own skills: `fld-tdd`, `fld-verify`."), strings.Index(p, "## Workflow")
	if skills < 0 || workflow < skills || strings.Contains(p, "fld-watch") {
		t.Errorf("skills at %d, workflow at %d:\n%s", skills, workflow, p)
	}
}

// --add-dir takes a list, so --continue must come before it.
func TestResumeCommandContinuesBeforeAddDir(t *testing.T) {
	for _, agent := range []string{AgentClaude, AgentAuto, "Claude (yolo)"} {
		cmd := resumeCommand(agent, "")
		if cmd[1] != "--continue" {
			t.Errorf("%s: %q should continue right after the binary", agent, cmd)
		}
		if cmd[len(cmd)-1] != paths.EvidenceRoot {
			t.Errorf("%s: %q should end with the evidence directory", agent, cmd)
		}
	}
}

func TestDispatchedAgent(t *testing.T) {
	s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/x", Agent: "Claude (yolo)"}, "FLD-2": {Dir: "/w/y"}}}
	if got := DispatchedAgent(s, "FLD-1"); got != "Claude (yolo)" {
		t.Errorf("recorded agent: got %q", got)
	}
	if got := DispatchedAgent(s, "FLD-2"); got != AgentClaude {
		t.Errorf("none recorded: got %q", got)
	}
}

// Task numbers count per repo name and aren't reused, so a new task never lands on an old one's
// worktree or report.
func TestNewTaskKey(t *testing.T) {
	testkit.TempState(t)
	for _, tc := range []struct{ repo, want string }{
		{"/w/foreman", "task:foreman-1"},
		{"/w/foreman", "task:foreman-2"},
		{"/w/app", "task:app-1"},
	} {
		if key, _, err := state.NewTaskKey(tc.repo); key != tc.want || err != nil {
			t.Errorf("newTaskKey(%s) = %q, %v; want %q", tc.repo, key, err, tc.want)
		}
	}
	discard(map[string]string{"task:foreman-2": "session closed"}, ByMe)
	if key, n, _ := state.NewTaskKey("/w/foreman"); key != "task:foreman-3" || n != 3 {
		t.Errorf("after cleanup: %q, %d", key, n)
	}
}

func TestTaskPrompt(t *testing.T) {
	testkit.TempState(t)
	p := TaskPrompt("task:foreman-1", "Add a flag", "Add a flag\n\nto the CLI", "/w/foreman-task-1", "rf/add-a-flag", true, "")
	for _, want := range []string{
		`# task:foreman-1: "Add a flag"`,
		"there is no Jira ticket",
		"## Task\n\nAdd a flag\n\nto the CLI",
		"answer it in the report and leave the code as it is",
		"Do not push",
		state.EvidenceDir("task:foreman-1") + "/report.md",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "## Method") {
		t.Error("names poteto-mode without being asked")
	}
}

// A task and a ticket name their oracle before the change, and verify by it after.
func TestPromptsNameTheOracleFirst(t *testing.T) {
	testkit.TempState(t)
	task := TaskPrompt("task:foreman-1", "Add a flag", "Add a flag", "/w/foreman-task-1", "rf/add-a-flag", true, "")
	ticket := TicketPrompt(Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}}, "/r/one", "rf/fld-1-thing", "the ticket", "")
	for name, c := range map[string]struct{ p, change, green string }{
		"task":   {task, "**Do the task**", "run the oracle until it is green"},
		"ticket": {ticket, "**Implement**", "run every oracle until it is green"},
	} {
		oracle, change, verify := strings.Index(c.p, "see it red"), strings.Index(c.p, c.change), strings.Index(c.p, c.green)
		if oracle < 0 || change < oracle || verify < change {
			t.Errorf("%s: the oracle at %d, the change at %d, the verify at %d:\n%s", name, oracle, change, verify, c.p)
		}
	}
}

// A task has nothing outside to say it's done: it is a cleanup candidate once its session closes.
func TestCleanupListsClosedTasks(t *testing.T) {
	root := t.TempDir()
	repo, worktree := filepath.Join(root, "repo"), filepath.Join(root, "repo-task-1")
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", worktree)

	if _, ok, err := CheckCleanup(context.Background(), nil, "task:repo-1", worktree, "", true); ok || err != nil {
		t.Errorf("open session: candidate %t, %v", ok, err)
	}
	c, ok, err := CheckCleanup(context.Background(), nil, "task:repo-1", worktree, "", false)
	if !ok || err != nil || c.Reason != "session closed" || c.Main || c.Dirty {
		t.Errorf("closed session: %+v, %t, %v", c, ok, err)
	}
}

// A prompt taller than the seen lines reaches up to the rule above it; a short one is the seen lines.
func TestPaneAsks(t *testing.T) {
	var cmd []string
	for n := range 15 {
		cmd = append(cmd, fmt.Sprintf("   echo %d", n))
	}
	tall := "earlier output\n" + strings.Repeat("─", 30) + "\n Bash command\n" + strings.Join(cmd, "\n") +
		"\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"
	got := PaneAsks(tall)
	if len(got) != 19 || got[0] != " Bash command" || got[len(got)-1] != "   2. No" {
		t.Errorf("tall prompt: %q", got)
	}
	// Claude Code 2.1's prompt, as captured: dashed rules split it within the seen lines, and its
	// header sits above them, under the solid rule.
	solid, dashed := strings.Repeat("─", 80), strings.Repeat("╌", 80)
	claude := "  ⎿  $ touch /tmp/fw-demo/hello.txt\n\n" + solid + "\n Bash command\n Tip: auto mode handles these prompts for you\n below\n" +
		" Create empty hello.txt file\n" + dashed + "\n touch /tmp/fw-demo/hello.txt\n" + dashed + "\n Do you want to proceed?\n" +
		" ❯ 1. Yes\n   2. Yes, and always allow access to /tmp/fw-demo from this project\n   3. Yes, and switch to auto mode\n   4. No\n\n" +
		" Esc to cancel · Tab to amend\n"
	got = PaneAsks(claude)
	if len(got) != 11 || got[0] != " Bash command" || got[4] != " touch /tmp/fw-demo/hello.txt" || got[10] != " Esc to cancel · Tab to amend" {
		t.Errorf("Claude Code's prompt: %q", got)
	}
	short := strings.Repeat("line\n", 30) + "Pick one\n1. a\n2. b\n"
	if got := PaneAsks(short); len(got) != seenLines || got[seenLines-1] != "2. b" {
		t.Errorf("short prompt: %q", got)
	}
}

// A seen token covers the agent's state and its pane's last lines, not output further up.
func TestSeenToken(t *testing.T) {
	var older []string
	for n := range 30 {
		older = append(older, fmt.Sprintf("output %d", n))
	}
	prompt := "Bash command\n  rm -rf dist\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	screen := strings.Join(older, "\n") + "\n" + prompt
	token := SeenToken("blocked", screen)
	if !strings.HasPrefix(token, "blocked-") || len(token) != len("blocked-")+8 {
		t.Errorf("token = %q", token)
	}
	for name, same := range map[string]string{
		"a clock further up":  strings.Replace(screen, "output 2\n", "output 2 12:31\n", 1),
		"padding":             strings.ReplaceAll(screen, "\n", "  \n") + "\n\n",
		"blank lines between": strings.Replace(screen, "Esc to cancel", "\n\nEsc to cancel", 1),
	} {
		if got := SeenToken("blocked", same); got != token {
			t.Errorf("%s changed the token: %s, was %s", name, got, token)
		}
	}
	answered := strings.Join(older, "\n") + "\n⏺ Bash(rm -rf dist)\n✻ Working… (2s)\n❯ \n"
	for name, other := range map[string]string{
		"the prompt answered": SeenToken("blocked", answered),
		"the state":           SeenToken("idle", screen),
	} {
		if other == token {
			t.Errorf("%s left the token as it was", name)
		}
	}
	if got := SeenToken("", ""); got != SeenToken("", "\n \n") || !strings.HasPrefix(got, "closed-") {
		t.Errorf("an empty pane: %q", got)
	}
}

// Every agent asks in its report and stops, and runs foreman oracle without a permission prompt.
func TestAgentsAsk(t *testing.T) {
	testkit.TempState(t)
	p := TaskPrompt("task:app-1", "t", "do it", "/w", "b", true, "")
	if !strings.Contains(p, "## Asking") || !strings.Contains(p, "put the question in your report") {
		t.Errorf("the prompt doesn't ask in its report:\n%s", p)
	}
	cmd := AgentArgs(AgentClaude)
	at, add := slices.Index(cmd, "--allowedTools"), slices.Index(cmd, "--add-dir")
	if at < 0 || cmd[at+1] != "Bash(foreman oracle:*)" || add != at+2 {
		t.Errorf("claude's args = %q", cmd)
	}
}

func TestFixPrompt(t *testing.T) {
	testkit.TempState(t)
	pr := github.Pr{Key: "reports-app#1260", Repo: "bloqit/reports-app", Number: 1260}
	v := github.PrView{Title: "Van filter", HeadRefName: "li/FLD-1786-van-filter", BaseRefName: "develop"}
	v.Author.Login = "li"
	d := PrDispatch{Pr: pr, Agent: AgentClaude, Fix: true}
	md := github.DiscussionMarkdown(githubtest.Discussion(t))
	p := fixPrompt(d, v, md, "FLD-1786", "the ticket", "/w/reports-app-fld-1786", "rf", true)
	for _, want := range []string{
		`# Fix bloqit/reports-app#1260: "Van filter"`,
		"Working directory: /w/reports-app-fld-1786",
		"Branch: li/FLD-1786-van-filter, tracking origin/li/FLD-1786-van-filter (a worktree that already had it checked out",
		"`git diff origin/develop...HEAD`",
		"## Unresolved review threads",
		"Off by one",
		"## Jira ticket\n\nthe ticket",
		"Address each unresolved review thread",
		"do not push, reply to or resolve comments",
		"## Asking",
		state.EvidenceDir("fix:reports-app#1260") + "/report.md",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "Do not change it") || strings.Contains(p, "## What to fix") {
		t.Errorf("a fix without context reads as a review or names a task:\n%s", p)
	}

	d.Context = "Only the naming nits"
	p = fixPrompt(d, v, md, "", "", "/w/reports-app-fix-1260", "rf", false)
	for _, want := range []string{"## What to fix\n\nOnly the naming nits", "a git worktree created for this fix", "Do what the What to fix section asks"} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, p)
		}
	}
}

// A fix on a PR of mine, on its own branch, publishes once it is green: it pushes without force,
// answers and resolves the threads and corrects the description. On a shared branch, or with my
// login unknown, it commits and leaves that to me; Jira, Slack and production data always wait.
func TestFixPromptPublishesOnMyBranch(t *testing.T) {
	testkit.TempState(t)
	d := PrDispatch{Pr: github.Pr{Key: "reports-app#1260", Repo: "bloqit/reports-app", Number: 1260}, Agent: AgentClaude, Fix: true}
	v := github.PrView{Title: "Van filter", HeadRefName: "rf/FLD-1786-van-filter", BaseRefName: "develop"}
	v.Author.Login = "RF"
	md := github.DiscussionMarkdown(githubtest.Discussion(t))
	p := fixPrompt(d, v, md, "", "", "/w/reports-app-fix-1260", "rf", false)
	for _, want := range []string{
		"6. **Publish**, once the build, tests and linters that cover the change are green: push the branch with a plain `git push`, never with force",
		"reply on each review thread you addressed with what changed, or why you left the code as it is",
		"resolve the threads you fixed",
		"update the PR description where your change makes it wrong",
		"With a check still red, don't push, reply or resolve: say in the report which one and why.",
		"7. **Report**",
		"Ask me first, in your report, before you change the Jira ticket, post to Slack, or touch production data.",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "do not push") || strings.Contains(p, "--force") {
		t.Errorf("my fix is told not to publish, or to force:\n%s", p)
	}
	// A repo skill's push isn't left out, so a skill that publishes may do the publish step.
	repo := testkit.SkillRepo(t, "ship")
	p = fixPrompt(d, v, md, "", "", repo, "rf", false)
	if !strings.Contains(p, "Pushing this branch and answering this PR's threads go as the workflow says.") || strings.Contains(p, "any part of a skill that pushes") {
		t.Errorf("the skills section forbids the publish step:\n%s", p)
	}
	for _, tc := range []struct{ name, head, me string }{
		{"on develop", "develop", "rf"},
		{"on a release branch", "release/2.4", "rf"},
		{"on a hotfix branch", "hotfix-login", "rf"},
		{"with my login unknown", "rf/FLD-1786-van-filter", ""},
		{"on someone else's PR", "rf/FLD-1786-van-filter", "li"},
	} {
		v.HeadRefName = tc.head
		p := fixPrompt(d, v, md, "", "", "/w/x", tc.me, false)
		if !strings.Contains(p, "do not push, reply to or resolve comments") || strings.Contains(p, "**Publish**") {
			t.Errorf("%s: the fix publishes:\n%s", tc.name, p)
		}
	}
}

func TestPublishesFix(t *testing.T) {
	for branch, want := range map[string]bool{
		"rf/FLD-1-thing": true, "li/fix-dev-docs": true, "releases-notes": true,
		"main": false, "master": false, "develop": false, "Develop": false, "": false,
		"release/1.2": false, "release-1.2": false, "hotfix/oops": false, "hotfix": false,
	} {
		if got := PublishesFix(true, branch); got != want {
			t.Errorf("my PR on %q publishes: %t, want %t", branch, got, want)
		}
	}
	if PublishesFix(false, "rf/FLD-1-thing") {
		t.Error("someone else's PR publishes")
	}
}
