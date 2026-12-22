package dispatch

// What a dispatched agent is told: the prompt of a ticket, a task and a fix, and the sections they
// share.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"foreman/internal/agents"
	"foreman/internal/config"
	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/state"
)

// TicketPrompt is what the agent starts with. skill is the poteto-mode skill's path, or empty to
// leave the skill out.
func TicketPrompt(d Dispatch, cwd, branch, ticket, skill string) string {
	return ticketPromptIn(cwd, d, cwd, branch, ticket, skill)
}

// ticketPromptIn is TicketPrompt with the repo's skills read from skillsIn, as taskPromptIn.
func ticketPromptIn(skillsIn string, d Dispatch, cwd, branch, ticket, skill string) string {
	issue := d.Issue
	note := ""
	if d.Worktree {
		note = " (a git worktree created for this ticket)"
	}
	lines := []string{
		fmt.Sprintf("# %s: %q", issue.Key, issue.Summary),
		"",
		fmt.Sprintf("You are implementing Jira ticket %s.", issue.Key),
		"Working directory: " + cwd,
		"Branch: " + branch + note,
		"",
		"## Ticket",
		"",
		ticket,
	}
	if d.Context != "" {
		lines = append(lines, "", "## Extra context from me", "", d.Context)
	}
	ships := config.OpensDraftPrs(filepath.Base(d.Repo))
	skills := agents.SkillsSection(skillsIn)
	if ships && len(skills) > 0 {
		skills[len(skills)-1] = "The workflow's limits win over a skill's: leave out any part of a skill that posts to Jira or Slack. Pushing this branch and opening a draft PR go as the workflow says."
	}
	lines = append(lines, skills...)
	lines = append(lines, methodSection(skill, "ticket")...)
	lines = append(lines, "", "## Workflow", "")
	if d.Scope {
		lines = append(lines, scopeStep...)
	} else {
		lines = append(lines, "1. **Understand.** Read the relevant code and the repo's AGENTS.md / CLAUDE.md before changing anything. If the ticket is ambiguous, ask instead of guessing, as below.")
	}
	lines = append(lines,
		"2. **Name the oracle.** For each acceptance criterion, name the check that shows it met: a test, a command's output, or a comparison against a reference that is already right. "+oracleRule,
		"3. **Implement** to the ticket's acceptance criteria. Keep scope to the ticket; respect its constraints and out-of-scope notes.",
		"4. **Verify.** Build, run the tests and linters that cover what you touched, and run every oracle until it is green.",
		"5. **Show it working.** Capture evidence that the change does what the ticket asks, as described below.",
	)
	const report = "write the report below, with each oracle's result before and after the change, then finish with the same summary in your final message."
	if ships {
		lines = append(lines,
			"6. **Commit** on this branch. Do not change the Jira ticket or post to Slack.",
			"7. **Open a draft PR**, once every oracle is green on what you committed: "+shipAsk(skillsIn),
			"8. **Report**: "+report+" Give the PR's link. When its CI fails, I send that back to you as a message.",
		)
	} else {
		lines = append(lines,
			"6. **Commit** on this branch. Do not push, open a PR, or change the Jira ticket.",
			"7. **Report**: "+report,
		)
	}
	lines = append(lines, evidence.OracleSection()...)
	lines = append(lines, askSection...)
	lines = append(lines, reportSection(issue.Key, true)...)
	return strings.Join(lines, "\n")
}

// shipAsk is how an agent takes a finished change to a draft PR, by the skills of the repo in cwd for
// it. One line, as a pane takes it.
func shipAsk(cwd string) string {
	review, open, docs := "review the branch's diff as someone who didn't write it", "open its PR, by the repo's template where it has one", ""
	if agents.HasSkill(cwd, "fld-review") {
		review = "review the branch with `fld-review`"
	}
	if agents.HasSkill(cwd, "fld-pr") {
		open = "open its PR with `fld-pr`"
	}
	if agents.HasSkill(cwd, "fld-docs") {
		docs = "; then bring the docs in line with `fld-docs`, and switch back to this branch"
	}
	return review + " and settle what that finds, running every oracle again on what you change; push the branch with a plain `git push`, never with force, and " + open + docs +
		". With a PR of the branch open already, push to that one, leave it a draft or not as it is, and open no other. Where a skill waits for the author's go to push or to open a PR, this is it. Open every PR as a draft: I mark it ready. " +
		"With an oracle red, or a finding you can't settle, don't push: ask me in your report."
}

// scopeStep is the first step of a ticket whose agent scopes it before building.
var scopeStep = []string{
	"1. **Scope it first, and change nothing.** Read the relevant code and the repo's AGENTS.md / CLAUDE.md, write your report as the scope, a screen at most, and stop. I approve it by message, and only then do you go on to step 2. Until then edit no file of the repo, commit nothing, and write nothing to Jira, Airtable or any other service. The report's first line is `# Scope: ` and what the ticket comes to, in one sentence. Then it says:",
	"   - whether it is code at all, or someone's change elsewhere: a setting, an edit in Airtable, a question to a person;",
	"   - what is wrong with the ticket: what it has wrong about the code as it is, what it leaves out, what is done already;",
	"   - the oracle you will use for each acceptance criterion, and whether it is red today;",
	"   - what you will change, by file, and what you leave out.",
	"",
	"   Ask me only what I have to decide, as below, never whether to go on.",
}

// TaskPrompt is what the agent on a task starts with. skill is the poteto-mode skill's path, or
// empty to leave the skill out.
func TaskPrompt(key, title, task, cwd, branch string, worktree bool, skill string) string {
	return taskPromptIn(cwd, key, title, task, cwd, branch, worktree, skill)
}

// taskPromptIn is TaskPrompt with the repo's skills read from skillsIn: cwd may be on another
// machine, and the repo's checkout here has the same skills.
func taskPromptIn(skillsIn, key, title, task, cwd, branch string, worktree bool, skill string) string {
	note := ""
	if worktree {
		note = " (a git worktree created for this task)"
	}
	lines := []string{
		fmt.Sprintf("# %s: %q", key, title),
		"",
		"You are working on a task I'm giving you directly; there is no Jira ticket behind it.",
		"Working directory: " + cwd,
		"Branch: " + branch + note,
		"",
		"## Task",
		"",
		task,
	}
	lines = append(lines, agents.SkillsSection(skillsIn)...)
	lines = append(lines, methodSection(skill, "task")...)
	lines = append(lines,
		"",
		"## Workflow",
		"",
		"1. **Understand.** Read the relevant code and the repo's AGENTS.md / CLAUDE.md before changing anything. If the task is ambiguous, ask instead of guessing, as below.",
		"2. **Set the target and its oracle**, for a change. State the result that means done as something you can observe (a behaviour, an output, a number), and name the oracle that checks it: a test, a command, or a comparison against a reference that is already right. "+oracleRule,
		"3. **Do the task**, and only it. If it asks a question or an investigation rather than a change, answer it in the report and leave the code as it is.",
		"4. **Verify** a change: build, run the tests and linters that cover what you touched, and run the oracle until it is green.",
		"5. **Show it working.** Capture evidence that the change does what the task asks, as described below.",
		"6. **Commit** a change on this branch. Do not push, open a PR, or post to GitHub or Jira.",
		"7. **Report**: write the report below (for a change, with the oracle's result before and after), then finish with the same summary in your final message.",
	)
	lines = append(lines, evidence.OracleSection()...)
	lines = append(lines, askSection...)
	lines = append(lines, reportSection(key, true)...)
	return strings.Join(lines, "\n")
}

// noRepoTaskPrompt is what the agent on a task with no repo starts with: most are questions, so
// the report is where the work lands, and there is no branch to commit on.
func noRepoTaskPrompt(key, title, task, cwd, skill string) string {
	lines := []string{
		fmt.Sprintf("# %s: %q", key, title),
		"",
		"You are working on a task I'm giving you directly; there is no Jira ticket behind it, and no repo.",
		"Working directory: " + cwd + " (an empty scratch directory for this task; cleaning the task up removes it)",
		"",
		"## Task",
		"",
		task,
	}
	lines = append(lines, methodSection(skill, "task")...)
	lines = append(lines,
		"",
		"## Workflow",
		"",
		"1. **Understand** what I'm asking. If it is ambiguous, ask instead of guessing, as below.",
		"2. **Do the task**, and only it: find the answer from the sources that hold it (files on this machine, the tools you have, the web), and say where a fact came from. Change nothing outside the working directory unless the task asks for it.",
		"3. **Report**: write the report below, then finish with the same summary in your final message.",
	)
	lines = append(lines, askSection...)
	dir := state.EvidenceDir(key)
	return strings.Join(append(lines,
		"",
		"## Report",
		"",
		"My review queue reads your report from `"+dir+"/report.md`. Write it when you finish, and also before you stop to ask me something, so the question is in it. Start it with a `# ` line that gives the answer, or the outcome, in one sentence.",
		"The report gives the answer and what it rests on: the files, pages and commands you read, with the output that matters. Save anything worth keeping beside it (screenshots, captures, files): the working directory goes when the task is cleaned up.",
		"That directory is for me only. Never attach, upload or link these files anywhere.",
	), "\n")
}

// fixPrompt is what the agent fixing a PR starts with. discussion is the PR's reviews and comments
// as markdown; ticket is the ticket named by ticketKey, empty when it couldn't be read. me is my
// GitHub login: on a PR of mine, on a branch of its own, the agent publishes the fix once it is
// green (see PublishesFix).
func fixPrompt(d PrDispatch, v github.PrView, discussion, ticketKey, ticket, cwd, me string, reused bool) string {
	pr := d.Pr
	head, base := v.HeadRefName, v.BaseRefName
	publish := PublishesFix(me != "" && strings.EqualFold(v.Author.Login, me), head)
	where := "a git worktree created for this fix"
	if reused {
		where = "a worktree that already had it checked out, so it may hold work of its own: check `git status`, and `git log` against `origin/" + head + "`, before you start"
	}
	lines := []string{
		fmt.Sprintf("# Fix %s#%d: %q", pr.Repo, pr.Number, v.Title),
		"",
		fmt.Sprintf("You are fixing a pull request by %s on its own branch.", v.Author.Login),
		"Working directory: " + cwd,
		fmt.Sprintf("Branch: %s, tracking origin/%s (%s).", head, head, where),
		fmt.Sprintf("The PR's changes: `git diff origin/%s...HEAD` (`%s` → `%s`).", base, head, base),
	}
	if d.Context != "" {
		lines = append(lines, "", "## What to fix", "", d.Context)
	}
	lines = append(lines, "", "## Pull request", "", github.PrMarkdown(pr, v), "", discussion)
	if ticket != "" {
		lines = append(lines, "", "## Jira ticket", "", ticket)
	} else if ticketKey != "" {
		lines = append(lines, "", fmt.Sprintf("The PR mentions %s, but the ticket could not be read.", ticketKey))
	}
	skills := agents.SkillsSection(cwd)
	if publish && len(skills) > 0 {
		// The workflow's publish step is what the usual limit leaves out.
		skills[len(skills)-1] = "The workflow's limits win over a skill's: leave out any part of a skill that opens a PR or posts to Jira or Slack. Pushing this branch and answering this PR's threads go as the workflow says."
	}
	lines = append(lines, skills...)
	scope := "Address each unresolved review thread and each review comment that asks for a change."
	if d.Context != "" {
		scope = "Do what the What to fix section asks; the review comments are its context."
	}
	acceptance := ""
	if ticket != "" {
		acceptance = ", the ticket's acceptance criteria"
	}
	understand := "1. **Understand.** Read the repo's AGENTS.md / CLAUDE.md, the PR description" + acceptance + ", the review comments and the code they point at. If a comment is ambiguous, ask instead of guessing, as below."
	verify := []string{
		"3. **Verify.** Build, and run the tests and linters that cover what you touched.",
		"4. **Show it working.** Capture evidence that the fix does what the comments ask, as described below.",
		"5. **Commit** on this branch, on top of the PR's commits, leaving them as they are.",
	}
	lines = append(lines, "", "## Workflow", "", understand)
	if publish {
		lines = append(lines, "2. **Fix.** "+scope+" Keep to the PR's scope. A comment you think is wrong or already handled: leave the code as it is and say why, on its thread and in the report.")
		lines = append(lines, verify...)
		lines = append(lines,
			"6. **Publish**, once the build, tests and linters that cover the change are green: push the branch with a plain `git push`, never with force; reply on each review thread you addressed with what changed, or why you left the code as it is; resolve the threads you fixed; and update the PR description where your change makes it wrong. `gh api graphql` has `addPullRequestReviewThreadReply` and `resolveReviewThread`, and `gh pr edit --body-file` sets the description. With a check still red, don't push, reply or resolve: say in the report which one and why.",
			"7. **Report**: for each comment, what you changed or why you didn't, then how you verified it and what you pushed and posted. Write it as described below and end your final message with it.",
			"",
			"Ask me first, in your report, before you change the Jira ticket, post to Slack, or touch production data.",
		)
	} else {
		lines = append(lines, "2. **Fix.** "+scope+" Keep to the PR's scope. A comment you think is wrong or already handled: leave the code as it is and say why in the report, so I can answer the reviewer.")
		lines = append(lines, verify...)
		lines = append(lines,
			"6. **Report**: for each comment, what you changed or why you didn't, then how you verified it. Write it as described below and end your final message with it.",
			"",
			"Leave pushing and answering the reviewers to me: do not push, reply to or resolve comments, or change the PR or the Jira ticket.",
		)
	}
	lines = append(lines, askSection...)
	lines = append(lines, reportSection(state.FixKey(pr.Key), true)...)
	return strings.Join(lines, "\n")
}

// methodSkill is the poteto-mode skill's path for a dispatch that follows it, else "".
func methodSkill(poteto bool) (string, error) {
	if !poteto {
		return "", nil
	}
	return potetoSkill()
}

// methodSection points the agent at the poteto-mode skill, under the workflow that follows it.
func methodSection(skill, what string) []string {
	if skill == "" {
		return nil
	}
	return []string{
		"",
		"## Method",
		"",
		"Work in poteto-mode: read `" + skill + "` first and follow it, with the playbook that fits this " + what + ".",
		"Where it differs from the workflow below, the workflow wins: ask me when the " + what + " is ambiguous, and end as it does in place of the Opening a PR playbook.",
	}
}

// potetoSkill is the installed pstack's poteto-mode skill. Its path holds the plugin's version,
// so each dispatch looks it up.
func potetoSkill() (string, error) {
	b, err := os.ReadFile(paths.InstalledPlugins)
	if err != nil {
		return "", fmt.Errorf("poteto-mode: %w", err)
	}
	var v struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return "", fmt.Errorf("poteto-mode: %s: %w", paths.Tilde(paths.InstalledPlugins), err)
	}
	for _, p := range v.Plugins["pstack@cursor-plugins"] {
		if skill := filepath.Join(p.InstallPath, "skills", "poteto-mode", "SKILL.md"); paths.Exists(skill) {
			return skill, nil
		}
	}
	return "", fmt.Errorf("poteto-mode: %s lists no pstack plugin with the skill", paths.Tilde(paths.InstalledPlugins))
}

// oracleRule is what a task's and a ticket's oracle step share: the check runs before the change,
// so it can't be written to fit it.
const oracleRule = "Run it before you change code and see it red: an oracle that is already green checks nothing. Where nothing can be red first (a refactor, a copy change), the oracle is the check that must stay green."

// askSection tells an implementing agent how to ask me: in its report, which it stops on.
var askSection = []string{
	"",
	"## Asking",
	"",
	"When you need an answer from me to go on, put the question in your report, under a `## Question` heading, with the choices you see and the one you would take, and stop to ask me. My answer comes as a message; once you have it, take that section out.",
}

// reportSection tells the agent where its report and evidence go and that they are for me alone.
func reportSection(key string, implementing bool) []string {
	dir := state.EvidenceDir(key)
	out := []string{
		"",
		"## Report and evidence",
		"",
		"My review queue reads your report from `" + dir + "/report.md`. Write it when you finish, and also before you stop to ask me something, so the question is in it. Start it with a `# ` line that states the outcome in one sentence. A report I have read comes back to me when that line or your question changes, so when you rewrite it for anything else keep the line as it is.",
	}
	if implementing {
		out = append(out,
			"The report says what changed, how you verified it, and anything left open.",
			"",
			"Save evidence in the same directory, so I can check the change without running it:",
			"",
			"- **Web UI**: a screenshot per acceptance criterion, `agent-browser screenshot "+dir+"/01-<what>.png`. For a flow or an interaction, also a short video: `agent-browser record start "+dir+"/demo.webm <url>`, go through it, then `agent-browser record stop`.",
			"- **Terminal UI**: the rendered screen, `rex capture -b <block> --trim > "+dir+"/<what>.txt`.",
			"- **No UI** (API, jobs, libraries): no media; put the commands you ran and their output in the report.",
		)
	} else {
		out = append(out, "If you ran the change to check it, save screenshots or terminal captures in the same directory as well.")
	}
	return append(out,
		"",
		"That directory is outside the repo and is for me only. Never commit, attach, upload or link these files in a PR, the Jira ticket or a comment.",
	)
}

// DraftFile is where a review's agent writes the review foreman draft-review leaves on the PR.
func DraftFile(key string) string { return filepath.Join(state.EvidenceDir(key), "review.json") }

// draftSection tells a review's agent how to leave its findings on the PR for me to submit.
func draftSection(key, author string) []string {
	return []string{
		"",
		"## Drafting the review",
		"",
		"Write the review to `" + DraftFile(key) + "`:",
		"",
		"```json",
		`{"body": "the PR as a whole, in a few sentences", "comments": [{"path": "src/a.ts", "line": 12, "body": "what is wrong here"}]}`,
		"```",
		"",
		"`line` is the line in the PR's version of the file. For a line the PR removed add `\"side\": \"LEFT\"` and give its number in the base, and for several lines add `startLine`. Comment on lines the diff shows; one elsewhere ends up in the body.",
		"Write each comment as I would say it to " + author + ": what is wrong, why it matters and the fix you suggest, in a sentence or two. Leave out what you couldn't confirm in the code and what a linter catches. With nothing to say on a line, leave `comments` empty.",
		"Then run `foreman draft-review`. It leaves the review on the PR as a pending one of mine, which only I see. If it fails, say why in the report and leave the PR as it is.",
	}
}

// PublishesFix is whether an agent fixing a PR finishes the job once the build, tests and linters
// are green: pushes without force, answers and resolves the review threads it fixed, and corrects
// the PR description. Only on a PR of mine, on a branch of its own: on someone else's, or on a
// shared branch, it commits and leaves the rest to me.
func PublishesFix(mine bool, branch string) bool { return mine && !sharedBranch(branch) }

// sharedBranch is whether branch is one a team works on rather than a PR's own: a mainline, or a
// release's or a hotfix's.
func sharedBranch(branch string) bool {
	b := strings.ToLower(branch)
	switch b {
	case "", "main", "master", "develop", "development", "dev", "trunk", "staging", "production":
		return true
	}
	for _, line := range []string{"release", "hotfix"} {
		if b == line || strings.HasPrefix(b, line+"/") || strings.HasPrefix(b, line+"-") {
			return true
		}
	}
	return false
}

// ConflictAsk is what the agent on a conflicting PR's branch is told: merge the PR's base in. A
// merge and not a rebase, which would need a push with force. On a PR that PublishesFix, the agent
// pushes the merge once it is green; else it leaves that to me. One line, as a pane takes it.
func ConflictAsk(p github.Pr) string {
	merge := fmt.Sprintf("PR #%[1]d, on this branch, conflicts with its base, `%[2]s`. Fetch origin and merge `origin/%[2]s` into the branch: a merge, not a rebase, since the branch is pushed without force. "+
		"Resolve each conflict so that what both sides changed still holds; where it is with commits of this branch that `%[2]s` already has under another commit (a PR this one was stacked on, squash-merged), take `%[2]s`'s side. "+
		"Then build, run the tests and linters that cover the files that conflicted, and commit the merge. ", p.Number, p.Base)
	if !PublishesFix(p.Mine, p.Branch) {
		return merge + "Don't push. Say in your report what conflicted and how you resolved each."
	}
	return merge + "Once they are green, push the branch with a plain `git push`, never with force; with one still red, don't push, and say in your report which one and why. " +
		AskFirst + " Say in your report what conflicted, how you resolved each, and what you pushed."
}

// AskFirst is what an agent that publishes a fix still asks me before doing.
const AskFirst = "Ask me first, in your report, before you post to Jira or Slack or touch production data."
