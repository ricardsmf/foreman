package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/github/githubtest"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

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
	MarkDispatched("FLD-5", "Thing", cwd, "s", agents.Claude, "", start)
	testkit.WriteFile(t, filepath.Join(cwd, "mine.txt"), "this agent's\n")
	testkit.Git(t, cwd, "add", ".")
	testkit.Git(t, cwd, "commit", "-q", "-m", "my work")

	recorded := state.Load().Dispatched["FLD-5"].StartedFrom
	if recorded != start || start == "" {
		t.Fatalf("recorded %q, want the dispatch's HEAD %q", recorded, start)
	}
	from := place.DiffFrom(cwd, false, recorded)
	if from != start {
		t.Errorf("diffFrom = %s, want the recorded %s", from, start)
	}
	if files := testkit.Git(t, cwd, "diff", "--name-only", from); files != "mine.txt" {
		t.Errorf("diff shows %q, want only this agent's mine.txt", files)
	}
	// What the merge-base alone would show, for a dispatch recorded before starts were.
	if files := testkit.Git(t, cwd, "diff", "--name-only", place.DiffFrom(cwd, false, "")); files != "earlier.txt\nmine.txt" {
		t.Errorf("fallback diff shows %q, want the earlier commit too", files)
	}

	// Dispatching again, as a review would, records no start and drops the old one.
	MarkDispatched("FLD-5", "Thing", cwd, "s", agents.Claude, "", "")
	if got := state.Load().Dispatched["FLD-5"].StartedFrom; got != "" {
		t.Errorf("a dispatch without a start kept %q", got)
	}
}

// The prompt names the skill only when the dispatch asks for it, ahead of the workflow that overrides it.
func TestTicketPromptNamesPotetoSkill(t *testing.T) {
	testkit.TempState(t)
	d := Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}}
	if p := TicketPrompt("/r/one", d, "/r/one", "rf/fld-1-thing", "the ticket", ""); strings.Contains(p, "poteto") {
		t.Errorf("a plain dispatch mentions poteto-mode:\n%s", p)
	}
	p := TicketPrompt("/r/one", d, "/r/one", "rf/fld-1-thing", "the ticket", "/plugins/pstack/1.0/skills/poteto-mode/SKILL.md")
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

// The agent is told the repo's skills it can invoke.
func TestTicketPromptNamesRepoSkills(t *testing.T) {
	testkit.TempState(t)
	cwd := testkit.SkillRepo(t, "fld-verify", "fld-tdd", "fld-watch!")
	d := Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}, Agent: agents.Claude}
	p := TicketPrompt(cwd, d, cwd, "rf/fld-1-thing", "the ticket", "")
	skills, workflow := strings.Index(p, "its own skills: `fld-tdd`, `fld-verify`."), strings.Index(p, "## Workflow")
	if skills < 0 || workflow < skills || strings.Contains(p, "fld-watch") {
		t.Errorf("skills at %d, workflow at %d:\n%s", skills, workflow, p)
	}
}

func TestTaskPrompt(t *testing.T) {
	testkit.TempState(t)
	p := TaskPrompt("/w/foreman-task-1", "task:foreman-1", "Add a flag", "Add a flag\n\nto the CLI", "/w/foreman-task-1", "rf/add-a-flag", true, "")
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
	task := TaskPrompt("/w/foreman-task-1", "task:foreman-1", "Add a flag", "Add a flag", "/w/foreman-task-1", "rf/add-a-flag", true, "")
	ticket := TicketPrompt("/r/one", Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}}, "/r/one", "rf/fld-1-thing", "the ticket", "")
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

// A ticket is scoped before anything changes, unless the dispatch skips that, and the steps after it
// stay as they are.
func TestTicketPromptScopesFirst(t *testing.T) {
	testkit.TempState(t)
	d := Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}}
	plain := TicketPrompt("/r/one", d, "/r/one", "rf/fld-1-thing", "the ticket", "")
	d.Scope = true
	scoped := TicketPrompt("/r/one", d, "/r/one", "rf/fld-1-thing", "the ticket", "")
	if strings.Contains(plain, "Scope it first") || !strings.Contains(plain, "1. **Understand.**") {
		t.Errorf("without scoping:\n%s", plain)
	}
	scope, oracle := strings.Index(scoped, "1. **Scope it first, and change nothing.**"), strings.Index(scoped, "2. **Name the oracle.**")
	if scope < 0 || oracle < scope || strings.Contains(scoped, "**Understand.**") {
		t.Errorf("scope at %d, oracles at %d:\n%s", scope, oracle, scoped)
	}
	if _, rest, _ := strings.Cut(plain, "2. **Name"); !strings.HasSuffix(scoped, rest) {
		t.Errorf("the steps after it differ:\n%s", scoped)
	}
}

// In a repo whose agents may, a ticket ends in a draft PR, opened by the repo's own skills; elsewhere
// its commits stay local.
func TestTicketPromptOpensADraftPr(t *testing.T) {
	testkit.TempState(t)
	cwd := testkit.SkillRepo(t, "fld-docs", "fld-pr", "fld-review")
	d := Dispatch{Issue: jira.Issue{Key: "FLD-1", Summary: "Thing"}, Agent: agents.Claude, Repo: "/w/reports-app"}
	ships := TicketPrompt(cwd, d, cwd, "rf/fld-1-thing", "the ticket", "")
	for _, want := range []string{"7. **Open a draft PR**", "`fld-review`", "`fld-pr`", "`fld-docs`", "Open every PR as a draft: I mark it ready", "never with force", "8. **Report**", "posts to Jira or Slack"} {
		if !strings.Contains(ships, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, ships)
		}
	}
	for _, not := range []string{"Do not push", "leave out any part of a skill that pushes"} {
		if strings.Contains(ships, not) {
			t.Errorf("the prompt says %q:\n%s", not, ships)
		}
	}
	d.Repo = "/w/tool"
	if stays := TicketPrompt(cwd, d, cwd, "rf/fld-1-thing", "the ticket", ""); !strings.Contains(stays, "Do not push, open a PR, or change the Jira ticket") ||
		!strings.Contains(stays, "7. **Report**") || strings.Contains(stays, "draft PR") {
		t.Errorf("elsewhere:\n%s", stays)
	}
}

// Every agent asks in its report and stops, and runs foreman's own commands for it without a
// permission prompt.
func TestAgentsAsk(t *testing.T) {
	testkit.TempState(t)
	p := TaskPrompt("/w", "task:app-1", "t", "do it", "/w", "b", true, "")
	if !strings.Contains(p, "## Asking") || !strings.Contains(p, "put the question in your report") {
		t.Errorf("the prompt doesn't ask in its report:\n%s", p)
	}
	cmd := agents.Args(agents.Claude, "")
	at, add := slices.Index(cmd, "--allowedTools"), slices.Index(cmd, "--add-dir")
	if at < 0 || cmd[at+1] != "Bash(foreman oracle claim:*)" || cmd[at+2] != "Bash(foreman draft-review:*)" || add != at+3 {
		t.Errorf("claude's args = %q", cmd)
	}
}

func TestFixPrompt(t *testing.T) {
	testkit.TempState(t)
	pr := github.Pr{Key: "reports-app#1260", Repo: "bloqit/reports-app", Number: 1260}
	v := github.PrView{Title: "Van filter", HeadRefName: "li/FLD-1786-van-filter", BaseRefName: "develop"}
	v.Author.Login = "li"
	d := PrDispatch{Pr: pr, Agent: agents.Claude, Fix: true}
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
	d := PrDispatch{Pr: github.Pr{Key: "reports-app#1260", Repo: "bloqit/reports-app", Number: 1260}, Agent: agents.Claude, Fix: true}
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
