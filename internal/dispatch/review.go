package dispatch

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

	"foreman/internal/agents"
	"foreman/internal/evidence"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/tui"
)

// A WorkReview asks for a review of what a dispatch's agent did, before any of it is pushed.
type WorkReview struct {
	Key     string // the dispatch whose work is reviewed
	Agent   string
	Effort  string // as Dispatch's
	Context string
}

// DispatchWorkReview starts a read-only review of the commits the agent on Key made since its
// dispatch. The review is a task of the same repo, in a worktree of its own detached at the
// head of that work: it stays apart from the agent's conversation, which resuming it picks by
// directory, and lasts until its session is closed, as a task does.
func Review(ctx context.Context, jira *jira.Jira, r WorkReview, progress func(string)) (string, error) {
	d := state.Load().Dispatched[r.Key]
	repo := WorkRepo(d.Dir)
	switch {
	case state.IsReview(r.Key):
		return "", fmt.Errorf("%s is a review already; --review takes the work of a ticket's, a task's or a fix's agent", r.Key)
	case state.NoRepoTask(r.Key):
		return "", fmt.Errorf("%s has no repo, so no commits to review", r.Key)
	case d.Dir == "" || repo == "":
		return "", fmt.Errorf("%s's worktree %s is gone", r.Key, paths.Tilde(d.Dir))
	}
	head, from := git.HeadCommit(d.Dir), place.DiffFrom(d.Dir, false, d.StartedFrom)
	if head == "" || from == "" {
		return "", fmt.Errorf("can't tell where %s's work starts in %s", r.Key, paths.Tilde(d.Dir))
	}
	count, err := shell.Run(d.Dir, "git", "rev-list", "--count", from+"..HEAD")
	if err != nil {
		return "", err
	}
	commits, _ := strconv.Atoi(strings.TrimSpace(count))
	if commits == 0 {
		return "", fmt.Errorf("%s has no commit since it was dispatched: a review reads what is committed", r.Key)
	}
	key, n, err := state.NewTaskKey(repo)
	if err != nil {
		return "", err
	}
	cwd := fmt.Sprintf("%s-task-%d", repo, n)
	if err := git.ForgetGone(repo); err != nil {
		return "", err
	}
	if _, err := shell.Run("", "git", "-C", repo, "worktree", "add", "--detach", cwd, head); err != nil {
		return "", err
	}
	progress(fmt.Sprintf("Created worktree %s at %s", paths.Tilde(cwd), git.Short(head)))
	ticket := ""
	if state.IsTicket(r.Key) {
		progress(fmt.Sprintf("Reading %s…", r.Key))
		ticket, _ = jira.Detail(ctx, r.Key)
	}
	title := state.TaskTitle("Review " + r.Key + ": " + d.Title)
	if err := evidence.Reset(key); err != nil {
		return "", err
	}
	prompt := workReviewPrompt(key, title, r, cwd, head, from, commits, ticket)
	session, name, err := agents.Start(r.Agent, r.Effort, key, prompt, cwd, state.SessionLabel(key, title), progress)
	if err != nil {
		return "", err
	}
	// A review changes no code, so it has no work to diff from a start.
	MarkDispatched(key, title, cwd, session, r.Agent, r.Effort, "")
	return fmt.Sprintf("✓ %s is reviewing %s's work as %s in session %s · %s", r.Agent, r.Key, key, name, paths.Tilde(cwd)), nil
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
		fmt.Sprintf("Diff to review: `git diff %s..HEAD`, the %s it made since it was dispatched.", git.Short(from), tui.Plural(commits, "commit")),
	}
	asked, report := agents.PromptFile(r.Key), filepath.Join(state.EvidenceDir(r.Key), "report.md")
	if paths.Exists(asked) {
		lines = append(lines, "What it was asked: `"+asked+"`.")
	}
	if paths.Exists(report) {
		lines = append(lines, "What it says it did: `"+report+"`.")
	}
	if ticket != "" {
		lines = append(lines, "", "## Jira ticket", "", ticket)
	}
	if r.Context != "" {
		lines = append(lines, "", "## Extra context from me", "", r.Context)
	}
	lines = append(lines, agents.SkillsSection(cwd)...)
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

// WorkRepo is the repo a dispatch's directory belongs to, as a dispatch names it: git's own path
// for the main checkout may have gone through a symlink. "" when dir is no checkout.
func WorkRepo(dir string) string {
	repo := git.MainCheckout(dir)
	for _, known := range git.ListRepos() {
		if repo != "" && paths.SamePath(known, repo) {
			return known
		}
	}
	return repo
}

// ReviewedDispatch is the dispatch --review names, in any case.
func ReviewedDispatch(s state.State, arg string) (string, error) {
	for key := range s.Dispatched {
		if strings.EqualFold(key, arg) {
			return key, nil
		}
	}
	return "", errors.New("no dispatch " + arg + "; foreman agents lists them")
}
