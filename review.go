package main

// Reviewing an agent's work before any of it is in a PR: the queue's r opens the diff since its
// dispatch in plannotator review and sends the agent what I submit there, and foreman dispatch
// --review puts another agent on it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// reviewWait is how long r waits on a review in Plannotator, which ends when I submit it or close
// its page: hours, it may be.
const reviewWait = 8 * time.Hour

// plannotatorApproved is what plannotator review prints for an approval with no notes.
const plannotatorApproved = "# Code Review\nCode review completed — no changes requested."

type queueReviewedMsg struct {
	key string
	out []byte
	err error
}

// openReview opens the agent's work since its dispatch, committed or not, in plannotator review,
// which waits until I submit it or close its page.
func (q *queueModel) openReview(it queueItem) tea.Cmd {
	switch {
	case it.Kind != agentItem || it.Watcher || it.Orchestrator || it.review():
		q.say("r reviews the work of a ticket's, a task's or a fix's agent", cOverlay)
		return nil
	case noRepoTask(it.Key):
		q.say("A task with no repo has no diff", cOverlay)
		return nil
	case !exists(it.Dir):
		q.say(tilde(it.Dir)+" is gone", cOverlay)
		return nil
	case q.reviewing[it.Key]:
		q.say(it.Key+"'s review is open in Plannotator already", cOverlay)
		return nil
	}
	if q.reviewing == nil {
		q.reviewing = map[string]bool{}
	}
	q.reviewing[it.Key] = true
	q.say("Opening "+it.Key+"'s diff in Plannotator; what you submit there goes to the agent", cSubtext)
	key, title, dir, started := it.Key, it.Title, it.Dir, q.state.Dispatched[it.Key].StartedFrom
	return func() tea.Msg {
		// since-base shows the work from the merge base with HEAD to the working tree, untracked
		// files too: what d shows.
		args := []string{"review", "--diff-type", "since-base", "--title", key + ": " + title, "--json"}
		if from := diffFrom(dir, false, started); from != "" {
			args = append(args, "--base", from)
		}
		ctx, cancel := context.WithTimeout(context.Background(), reviewWait)
		defer cancel()
		out, err := plannotator(ctx, append(args, dir)...)
		return queueReviewedMsg{key, out, err}
	}
}

// takeReview sends the agent what I submitted in Plannotator: my annotations, or the notes of an
// approval. A bare approval or a closed page sends nothing.
func (q *queueModel) takeReview(msg queueReviewedMsg) tea.Cmd {
	delete(q.reviewing, msg.key)
	if msg.err != nil {
		q.say(firstLine(msg.err.Error()), cRed)
		return nil
	}
	var r struct{ Decision, Message string }
	if err := json.Unmarshal(msg.out, &r); err != nil {
		q.say("plannotator review: "+firstLine(err.Error()), cRed)
		return nil
	}
	text := strings.TrimSpace(r.Message)
	switch {
	case r.Decision == "approved" && (text == "" || text == plannotatorApproved):
		q.say("✓ "+msg.key+": approved in Plannotator", cGreen)
		return nil
	case r.Decision == "dismissed" || text == "":
		q.say(msg.key+"'s review closed with nothing to send; nothing went to the agent", cOverlay)
		return nil
	}
	n := slices.IndexFunc(q.all, func(it queueItem) bool { return it.Kind == agentItem && it.Key == msg.key })
	if n < 0 {
		q.say(msg.key+" is gone from the queue; its review wasn't sent", cYellow)
		return nil
	}
	it, state := q.all[n], q.state
	q.say("Sending "+it.Key+" the review…", cSubtext)
	return tea.Sequence(func() tea.Msg {
		said, err := deliverReview(state, it, text+"\n")
		if err != nil {
			return queueStatusMsg{text: "Review of " + it.Key + ": " + firstLine(err.Error()), color: cRed}
		}
		return queueStatusMsg{text: said, color: cGreen}
	}, pollQueue)
}

// reviewFile is where my review of a dispatch's diff is kept for its agent to read.
func reviewFile(key string) string { return filepath.Join(evidenceDir(key), "review.md") }

// deliverReview writes the review beside the agent's report and tells the agent to read it: typed
// into its pane, or for a closed session, as the turn the resumed agent starts with.
func deliverReview(s State, it queueItem, text string) (string, error) {
	file := reviewFile(it.Key)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		return "", err
	}
	message := fmt.Sprintf("I reviewed your changes and left my review in %s. Read it and address each point.", file)
	said := "✓ Sent " + it.Key + " the review in its pane"
	if it.Agent == "" {
		if _, err := resumeAgent(s, it.Key, it.Title, it.Dir, message); err != nil {
			return "", err
		}
		said = "✓ Resumed " + it.Key + " with the review"
	} else if err := sendToAgent(it.Session, it.Block, message); err != nil {
		return "", err
	}
	_ = appendLog(it.Key, logEntry{By: byMe, Kind: "review", Text: "my review of its diff"})
	return said, nil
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
	markDispatched(key, title, cwd, session, r.Agent, "", cardFrom{}, progress)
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
	lines = append(lines, skillsSection(r.Agent, cwd)...)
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
