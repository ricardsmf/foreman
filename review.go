package main

// Reviewing an agent's work before any of it is in a PR: the queue's r opens the diff since its
// dispatch in codiff beside the agent, which takes the comments I send from there, and foreman
// dispatch --review puts another agent on it.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// openReview opens the agent's work since its dispatch, committed or not, in codiff's terminal
// review, in a pane split right of the agent's. codiff's m types my comments into the agent's pane,
// so the agent has to be running: a closed one is resumed first.
func (q *queueModel) openReview(it queueItem) tea.Cmd {
	switch {
	case it.Kind != agentItem || it.review():
		q.say("r reviews the work of a ticket's, a task's or a fix's agent", cOverlay)
		return nil
	case noRepoTask(it.Key):
		q.say("A task with no repo has no diff", cOverlay)
		return nil
	case it.Host != "":
		q.say("r runs codiff on this machine, and "+it.Key+"'s worktree is on "+it.Host+": d shows its commits", cOverlay)
		return nil
	case !exists(it.Dir):
		q.say(tilde(it.Dir)+" is gone", cOverlay)
		return nil
	case it.Agent == "" || it.Block == "":
		q.say(it.Key+"'s agent isn't running: enter resumes it, then r reviews its work", cOverlay)
		return nil
	}
	q.say("Opening "+it.Key+"'s diff in codiff beside its agent; m there sends the agent your comments", cSubtext)
	session, block, dir, started := it.Session, it.Block, it.Dir, q.state.Dispatched[it.Key].StartedFrom
	return func() tea.Msg {
		if err := rex.split(block, reviewCmd(dir, block, diffFrom(dir, false, started))); err != nil {
			return queueStatusMsg{text: "codiff: " + firstLine(err.Error()), color: cRed}
		}
		if err := rex.show(session); err != nil {
			return queueStatusMsg{text: firstLine(err.Error()), color: cRed}
		}
		return nil
	}
}

// reviewCmd is codiff's terminal review of dir's work: from the merge base with from to the working
// tree, untracked files too, which is what d shows; with no from, the uncommitted changes alone.
// --from-block names the agent's pane, which codiff sends the comments to. A bare commit would be
// read as that one commit, hence --branch.
func reviewCmd(dir, block, from string) []string {
	cmd := []string{which("codiff"), "--tui", "--here", "--from-block", block}
	if from != "" {
		cmd = append(cmd, "--branch", from)
	}
	return append(cmd, dir)
}

// A WorkReview asks for a review of what a dispatch's agent did, before any of it is pushed.
type WorkReview struct {
	Key     string // the dispatch whose work is reviewed
	Agent   string
	Context string
}

// dispatchWorkReview starts a read-only review of the commits the agent on Key made since its
// dispatch. The review is a task of the same repo, in a worktree of its own detached at the
// head of that work: it stays apart from the agent's conversation, which resuming it picks by
// directory, and lasts until its session is closed, as a task does.
func dispatchWorkReview(ctx context.Context, jira *Jira, r WorkReview, progress func(string)) (string, error) {
	d := loadState().Dispatched[r.Key]
	repo := workRepo(d.Dir)
	switch {
	case reviewKey(r.Key):
		return "", fmt.Errorf("%s is a review already; --review takes the work of a ticket's, a task's or a fix's agent", r.Key)
	case noRepoTask(r.Key):
		return "", fmt.Errorf("%s has no repo, so no commits to review", r.Key)
	case d.Dir == "" || repo == "":
		return "", fmt.Errorf("%s's worktree %s is gone", r.Key, tilde(d.Dir))
	}
	head, from := headCommit(d.Dir), diffFrom(d.Dir, false, d.StartedFrom)
	if head == "" || from == "" {
		return "", fmt.Errorf("can't tell where %s's work starts in %s", r.Key, tilde(d.Dir))
	}
	count, err := sh(d.Dir, "git", "rev-list", "--count", from+"..HEAD")
	if err != nil {
		return "", err
	}
	commits, _ := strconv.Atoi(strings.TrimSpace(count))
	if commits == 0 {
		return "", fmt.Errorf("%s has no commit since it was dispatched: a review reads what is committed", r.Key)
	}
	key, n, err := newTaskKey(repo)
	if err != nil {
		return "", err
	}
	cwd := fmt.Sprintf("%s-task-%d", repo, n)
	if err := forgetGone(repo); err != nil {
		return "", err
	}
	if _, err := sh("", "git", "-C", repo, "worktree", "add", "--detach", cwd, head); err != nil {
		return "", err
	}
	progress(fmt.Sprintf("Created worktree %s at %s", tilde(cwd), short(head)))
	ticket := ""
	if isTicket(r.Key) {
		progress(fmt.Sprintf("Reading %s…", r.Key))
		ticket, _ = jira.detail(ctx, r.Key)
	}
	title := taskTitle("Review " + r.Key + ": " + d.Title)
	if err := resetEvidence(key); err != nil {
		return "", err
	}
	prompt := workReviewPrompt(key, title, r, cwd, head, from, commits, ticket)
	session, name, err := start(r.Agent, key, prompt, cwd, sessionLabel(key, title), progress)
	if err != nil {
		return "", err
	}
	// A review changes no code, so it has no work to diff from a start.
	markDispatched(key, title, cwd, session, r.Agent, "")
	return fmt.Sprintf("✓ %s is reviewing %s's work as %s in session %s · %s", r.Agent, r.Key, key, name, tilde(cwd)), nil
}

// workReviewPrompt is what the reviewer starts with: the diff to read, what the agent was asked
// and what it reports, where its evidence still has them.
func workReviewPrompt(key, title string, r WorkReview, cwd, head, from string, commits int, ticket string) string {
	lines := []string{
		fmt.Sprintf("# %s: %q", key, title),
		"",
		fmt.Sprintf("You are reviewing what an agent did on %s, before any of it is pushed. Do not change it.", r.Key),
		"Working directory: " + cwd,
		fmt.Sprintf("Checked out: the head of its work %s (detached), a git worktree created for this review.", head),
		fmt.Sprintf("Diff to review: `git diff %s..HEAD`, the %s it made since it was dispatched.", short(from), plural(commits, "commit")),
	}
	asked, report := promptFile(r.Key), filepath.Join(evidenceDir(r.Key), "report.md")
	if exists(asked) {
		lines = append(lines, "What it was asked: `"+asked+"`.")
	}
	if exists(report) {
		lines = append(lines, "What it says it did: `"+report+"`.")
	}
	if ticket != "" {
		lines = append(lines, "", "## Jira ticket", "", ticket)
	}
	if r.Context != "" {
		lines = append(lines, "", "## Extra context from me", "", r.Context)
	}
	lines = append(lines, skillsSection(cwd)...)
	lines = append(lines,
		"",
		"## Workflow",
		"",
		"1. **Understand.** Read the repo's AGENTS.md / CLAUDE.md, what the agent was asked and its report, and the code around each change.",
		"2. **Review** the diff for correctness, missed cases, regressions, security, tests, and fit with the codebase's conventions. Check it against what was asked, and each claim of the report against the code.",
		"3. **Verify** where it helps: run the tests and linters that cover the changed code. Don't edit tracked files.",
		"4. **Report**: a verdict, then findings ordered by severity, each with `file:line`, what is wrong and a suggested fix. Separate blocking issues from nits. Write it as described below and end your final message with it.",
		"",
		"Do not commit, push, or message the agent. I'll pass on what matters myself.",
	)
	lines = append(lines, reportSection(key, false)...)
	return strings.Join(lines, "\n")
}

// workRepo is the repo a dispatch's directory belongs to, as a dispatch names it: git's own path
// for the main checkout may have gone through a symlink. "" when dir is no checkout.
func workRepo(dir string) string {
	repo := mainCheckout(dir)
	for _, known := range listRepos() {
		if repo != "" && samePath(known, repo) {
			return known
		}
	}
	return repo
}

// reviewedDispatch is the dispatch --review names, in any case.
func reviewedDispatch(s State, arg string) (string, error) {
	for key := range s.Dispatched {
		if strings.EqualFold(key, arg) {
			return key, nil
		}
	}
	return "", errors.New("no dispatch " + arg + "; foreman agents lists them")
}
