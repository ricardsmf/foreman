package main

// Dispatches on a PR: a review of it, and a fix of mine on its branch.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
)

type PrDispatch struct {
	Pr      Pr
	Agent   string
	Context string
	// Fix has the agent fix the PR on its branch rather than review it.
	Fix bool
	// Title names a fix in its session and the queue; empty takes the PR's title.
	Title string
}

// dispatchPr starts a fix or a review of the PR.
func dispatchPr(ctx context.Context, jira *Jira, d PrDispatch, progress func(string)) (string, error) {
	if d.Fix {
		return dispatchFix(ctx, jira, d, progress)
	}
	return dispatchReview(ctx, jira, d, progress)
}

// dispatchReview checks the PR's head out detached in `<repo>-pr-<n>` (refreshed if it exists) and starts a read-only review.
func dispatchReview(ctx context.Context, jira *Jira, d PrDispatch, progress func(string)) (string, error) {
	pr := d.Pr
	repo := pr.Checkout
	cwd := fmt.Sprintf("%s-pr-%d", repo, pr.Number)
	progress(fmt.Sprintf("Reading %s…", pr.Key))
	v, err := viewPr(pr)
	if err != nil {
		return "", err
	}

	progress("Fetching the PR head…")
	// Naming the base updates origin/<base> too, so the diff's left side is current.
	if _, err := shFor(fetchTimeout, "", "git", "-C", repo, "fetch", "--quiet", "origin", v.BaseRefName, fmt.Sprintf("pull/%d/head", pr.Number)); err != nil {
		return "", err
	}
	head := v.HeadRefOid
	if head == "" {
		return "", errors.New("GitHub returned no head commit for the PR")
	}
	if exists(cwd) {
		dirty, err := sh("", "git", "-C", cwd, "status", "--porcelain")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(dirty) != "" {
			return "", fmt.Errorf("%s has uncommitted changes; clean it up or remove the worktree", tilde(cwd))
		}
		if _, err := sh("", "git", "-C", cwd, "checkout", "--quiet", "--detach", head); err != nil {
			return "", err
		}
		progress(fmt.Sprintf("Updated worktree %s to %s", tilde(cwd), short(head)))
	} else {
		if err := forgetGone(repo); err != nil {
			return "", err
		}
		if _, err := sh("", "git", "-C", repo, "worktree", "add", "--detach", cwd, head); err != nil {
			return "", err
		}
		progress(fmt.Sprintf("Created worktree %s at %s", tilde(cwd), short(head)))
	}

	key := jiraKey(pr, &v)
	ticket := ""
	if key != "" {
		progress(fmt.Sprintf("Reading %s…", key))
		ticket, _ = jira.detail(ctx, key)
	}
	base := "origin/" + v.BaseRefName
	lines := []string{
		fmt.Sprintf("# Review %s#%d: %q", pr.Repo, pr.Number, v.Title),
		"",
		fmt.Sprintf("You are reviewing a pull request by %s. Do not change it.", v.Author.Login),
		"Working directory: " + cwd,
		fmt.Sprintf("Checked out: the PR head %s (detached), a git worktree created for this review.", v.HeadRefOid),
		fmt.Sprintf("Diff to review: `git diff %s...HEAD` (`%s` → `%s`).", base, v.HeadRefName, v.BaseRefName),
		"",
		"## Pull request",
		"",
		prMarkdown(pr, v),
	}
	if ticket != "" {
		lines = append(lines, "", "## Jira ticket", "", ticket)
	} else if key != "" {
		lines = append(lines, "", fmt.Sprintf("The PR mentions %s, but the ticket could not be read.", key))
	}
	if d.Context != "" {
		lines = append(lines, "", "## Extra context from me", "", d.Context)
	}
	lines = append(lines, skillsSection(cwd)...)
	acceptance, against := "", ""
	if ticket != "" {
		acceptance, against = ", the ticket's acceptance criteria", "; check it against the ticket"
	}
	lines = append(lines,
		"",
		"## Workflow",
		"",
		"1. **Understand.** Read the repo's AGENTS.md / CLAUDE.md, the PR description"+acceptance+", and the code around each change.",
		"2. **Review** the diff for correctness, missed cases, regressions, security, tests, and fit with the codebase's conventions"+against+".",
		"3. **Verify** where it helps: run the tests and linters that cover the changed code. Don't edit tracked files.",
		"4. **Report**: a verdict, then findings ordered by severity, each with `file:line`, what is wrong and a suggested fix. Separate blocking issues from nits. Write it as described below and end your final message with it.",
		"",
		"Do not commit, push, comment on, approve or request changes on the PR, or touch the Jira ticket. I'll post the review myself.",
	)
	lines = append(lines, reportSection(pr.Key, false)...)

	if err := resetEvidence(pr.Key); err != nil {
		return "", err
	}
	session, name, err := start(d.Agent, pr.Key, strings.Join(lines, "\n"), cwd, sessionLabel(pr.Key, ""), progress)
	if err != nil {
		return "", err
	}
	// A review changes no code, so it has no work to diff from a start.
	markDispatched(pr.Key, v.Title, cwd, session, d.Agent, "")
	return fmt.Sprintf("✓ %s is reviewing %s in session %s · %s", d.Agent, pr.Key, name, tilde(cwd)), nil
}

// dispatchFix starts an agent that fixes the PR on its own branch: in the worktree that has the
// branch checked out, else in a new `<repo>-fix-<n>` tracking origin's.
func dispatchFix(ctx context.Context, jira *Jira, d PrDispatch, progress func(string)) (string, error) {
	pr := d.Pr
	key := fixKey(pr.Key)
	progress(fmt.Sprintf("Reading %s…", pr.Key))
	v, err := viewPr(pr)
	if err != nil {
		return "", err
	}
	if v.IsCrossRepository {
		return "", fmt.Errorf("%s is from a fork (%s:%s); a fix works only on a PR whose branch is on origin", pr.Key, v.Author.Login, v.HeadRefName)
	}
	if v.HeadRefName == "" {
		return "", errors.New("GitHub returned no head branch for the PR")
	}
	cwd, reused, err := prepareFixWorktree(pr.Checkout, fmt.Sprintf("%s-fix-%d", pr.Checkout, pr.Number), v.HeadRefName, v.BaseRefName, progress)
	if err != nil {
		return "", err
	}
	progress("Reading the review comments…")
	discussion, err := prDiscussion(pr)
	if err != nil {
		return "", fmt.Errorf("review comments: %w", err)
	}
	ticketKey, ticket := jiraKey(pr, &v), ""
	if ticketKey != "" {
		progress(fmt.Sprintf("Reading %s…", ticketKey))
		ticket, _ = jira.detail(ctx, ticketKey)
	}
	title := cmp.Or(strings.TrimSpace(d.Title), v.Title)
	if err := resetEvidence(key); err != nil {
		return "", err
	}
	from := headCommit(cwd)
	// Unknown, the PR reads as someone else's, and the agent leaves publishing to me.
	me, _ := ghLogin()
	prompt := fixPrompt(d, v, discussionMarkdown(discussion), ticketKey, ticket, cwd, me, reused)
	session, name, err := start(d.Agent, key, prompt, cwd, sessionLabel(key, title), progress)
	if err != nil {
		return "", err
	}
	markDispatched(key, title, cwd, session, d.Agent, from)
	return fmt.Sprintf("✓ %s is fixing %s in session %s · %s (%s)", d.Agent, pr.Key, name, tilde(cwd), v.HeadRefName), nil
}
