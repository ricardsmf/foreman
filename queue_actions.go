package main

// What the queue's keys do with the item under the cursor: go to its agent, put an agent on its
// PR, tell its agent something, resume it, hide it, show its diff.

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// open goes to the item's agent: its session, resumed when it is closed. A PR goes to the agent on
// it, else to the board's dispatch form.
func (q *queueModel) open(it queueItem) tea.Cmd {
	if it.Kind == prItem {
		agent, ok := q.prAgent(*it.Pr)
		if !ok {
			return q.requestForm(*it.Pr)
		}
		it = agent
	}
	if it.Agent == "" {
		return q.resume(it)
	}
	session := it.Session
	return func() tea.Msg {
		if err := rex.show(session); err != nil {
			return queueStatusMsg{text: "Switching to " + it.Key + "'s session: " + err.Error(), color: cRed}
		}
		return nil
	}
}

// prAgent is the agent fixing the PR, else the one dispatched on its ticket, found by the Jira key in
// its title or branch.
// One I dropped from the queue isn't listed, but it is closed, so it is built from the state.
func (q *queueModel) prAgent(p Pr) (queueItem, bool) {
	key := fixKey(p.Key)
	if _, fixing := q.state.Dispatched[key]; !fixing {
		key = jiraKey(p, nil)
	}
	d, ok := q.state.Dispatched[key]
	if key == "" || !ok {
		return queueItem{}, false
	}
	if n := slices.IndexFunc(q.all, func(it queueItem) bool { return it.Kind == agentItem && it.Key == key }); n >= 0 {
		return q.all[n], true
	}
	return queueItem{Kind: agentItem, Key: key, Title: d.Title, Session: d.Session, Dir: d.Dir}, true
}

// conflictAsk is what the agent on a conflicting PR's branch is told: merge the PR's base in. A
// merge and not a rebase, which would need a push with force. On a PR that publishesFix, the agent
// pushes the merge once it is green; else it leaves that to me. One line, as a pane takes it.
func conflictAsk(p Pr) string {
	merge := fmt.Sprintf("PR #%[1]d, on this branch, conflicts with its base, `%[2]s`. Fetch origin and merge `origin/%[2]s` into the branch: a merge, not a rebase, since the branch is pushed without force. "+
		"Resolve each conflict so that what both sides changed still holds; where it is with commits of this branch that `%[2]s` already has under another commit (a PR this one was stacked on, squash-merged), take `%[2]s`'s side. "+
		"Then build, run the tests and linters that cover the files that conflicted, and commit the merge. ", p.Number, p.Base)
	if !publishesFix(p.Mine, p.Branch) {
		return merge + "Don't push. Say in your report what conflicted and how you resolved each."
	}
	return merge + "Once they are green, push the branch with a plain `git push`, never with force; with one still red, don't push, and say in your report which one and why. " +
		askFirst + " Say in your report what conflicted, how you resolved each, and what you pushed."
}

// publishesFix is whether an agent fixing a PR finishes the job once the build, tests and linters
// are green: pushes without force, answers and resolves the review threads it fixed, and corrects
// the PR description. Only on a PR of mine, on a branch of its own: on someone else's, or on a
// shared branch, it commits and leaves the rest to me.
func publishesFix(mine bool, branch string) bool { return mine && !sharedBranch(branch) }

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

// askFirst is what an agent that publishes a fix still asks me before doing.
const askFirst = "Ask me first, in your report, before you post to Jira or Slack or touch production data."

// mergeBase has the agent on a conflicting PR's branch merge the PR's base in: the one fixing the
// PR, else its ticket's, while its worktree is on that branch. With none there, the board's
// dispatch form opens on the PR as a fix that asks the same.
func (q *queueModel) mergeBase(it queueItem) tea.Cmd {
	if it.Kind != prItem || !it.Pr.Conflict {
		q.say("m has the agent on a PR that conflicts with its base merge the base in; "+cmp.Or(it.Key, "this row")+" isn't one", cOverlay)
		return nil
	}
	p := *it.Pr
	agent, ok := q.branchAgent(p)
	if !ok {
		return func() tea.Msg { return openFormMsg{pr: &p, context: conflictAsk(p)} }
	}
	// What is typed into a prompt answers it, or picks one of its choices.
	if agent.Agent == "blocked" {
		q.say(agent.Key+" "+waitsFor(agent.Waits)+"; answer it first, then m again", cYellow)
		return nil
	}
	state := q.state
	q.say(fmt.Sprintf("Telling %s to merge %s into #%d…", agent.Key, p.Base, p.Number), cSubtext)
	return tea.Sequence(func() tea.Msg {
		said, err := deliverConflict(state, agent, p)
		if err != nil {
			return queueStatusMsg{text: fmt.Sprintf("Merging %s into #%d: %s", p.Base, p.Number, firstLine(err.Error())), color: cRed}
		}
		return queueStatusMsg{text: said, color: cGreen}
	}, pollQueue)
}

// fixThreads has the agent on my PR's branch address the PR's open review threads, which it
// reads from a file beside its report. With none there, the board's dispatch form opens on the PR
// as a fix, whose prompt carries the threads.
func (q *queueModel) fixThreads(it queueItem) tea.Cmd {
	if it.Kind != prItem || it.Pr.Threads == 0 {
		q.say("t is for a PR of yours with review threads to answer; "+cmp.Or(it.Key, "this row")+" isn't one", cOverlay)
		return nil
	}
	p := *it.Pr
	agent, ok := q.branchAgent(p)
	if !ok {
		return func() tea.Msg { return openFormMsg{pr: &p} }
	}
	if agent.Agent == "blocked" {
		q.say(agent.Key+" "+waitsFor(agent.Waits)+"; answer it first, then t again", cYellow)
		return nil
	}
	state := q.state
	q.say(fmt.Sprintf("Telling %s to address #%d's review threads…", agent.Key, p.Number), cSubtext)
	return tea.Sequence(func() tea.Msg {
		said, err := deliverThreads(state, agent, p)
		if err != nil {
			return queueStatusMsg{text: fmt.Sprintf("Review threads of #%d: %s", p.Number, firstLine(err.Error())), color: cRed}
		}
		return queueStatusMsg{text: said, color: cGreen}
	}, pollQueue)
}

// branchAgent is the agent on the PR's branch: the one fixing the PR, else its ticket's, while its
// worktree is on that branch.
func (q *queueModel) branchAgent(p Pr) (queueItem, bool) {
	agent, ok := q.prAgent(p)
	if !ok {
		return queueItem{}, false
	}
	d := q.dispatchOf(agent)
	if _, branch, _ := placeOf(d).work(agent.Key, d); branch != p.Branch {
		return queueItem{}, false
	}
	return agent, true
}

// dispatchOf is the item's dispatch as the state has it, in the directory its row names.
func (q *queueModel) dispatchOf(it queueItem) Dispatched {
	d := q.state.Dispatched[it.Key]
	d.Dir = it.Dir
	return d
}

func deliverConflict(s State, agent queueItem, p Pr) (string, error) {
	return tellAgent(s, agent, conflictAsk(p), fmt.Sprintf("merge %s into #%d", p.Base, p.Number))
}

// threadsFile is where a PR's review threads are written for the agent on its branch to read.
func threadsFile(key string) string { return filepath.Join(evidenceDir(key), "threads.md") }

// threadsAsk is what the agent on a PR's branch is told when the PR has review threads to answer,
// which file holds. One line, as a pane takes it.
func threadsAsk(p Pr, file string) string {
	address := fmt.Sprintf("PR #%d, on this branch, has review threads to answer: they are in %s, with the PR's reviews and conversation. "+
		"Address each unresolved thread, and each review comment that asks for a change, keeping to the PR's scope; one you think is wrong or already handled, leave the code as it is and say why. "+
		"Then build, run the tests and linters that cover what you touched, and commit. ", p.Number, file)
	if !publishesFix(p.Mine, p.Branch) {
		return address + "Don't push, reply to or resolve comments. Say in your report what you did about each thread."
	}
	return address + "Once they are green, push the branch with a plain `git push`, never with force; reply on each thread you addressed with what changed, or why you left the code as it is; resolve the threads you fixed; and update the PR description where your change makes it wrong (`gh api graphql` has `addPullRequestReviewThreadReply` and `resolveReviewThread`). " +
		"With one still red, don't push, reply or resolve, and say in your report which one and why. " + askFirst + " Say in your report what you did about each thread, and what you pushed and posted."
}

// deliverThreads writes the PR's discussion, as a fix's prompt has it, beside the agent's report,
// and tells the agent to address its threads.
func deliverThreads(s State, agent queueItem, p Pr) (string, error) {
	d, err := prDiscussion(p)
	if err != nil {
		return "", err
	}
	file := threadsFile(agent.Key)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	text := fmt.Sprintf("# Review threads on %s#%d\n\n%s", p.Repo, p.Number, discussionMarkdown(d))
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		return "", err
	}
	on := s.Dispatched[agent.Key]
	if file, err = placeOf(on).hand(on, file); err != nil {
		return "", err
	}
	return tellAgent(s, agent, threadsAsk(p, file), fmt.Sprintf("address #%d's review threads", p.Number))
}

// tellAgent types the ask into the agent's pane, or resumes a closed agent on it, and logs what it
// was told.
func tellAgent(s State, agent queueItem, ask, what string) (string, error) {
	said := "✓ Told " + agent.Key + " to " + what
	if agent.Agent == "" {
		if _, err := resumeAgent(s, agent.Key, agent.Title, agent.Dir, ask); err != nil {
			return "", err
		}
		said = "✓ Resumed " + agent.Key + " to " + what
	} else if err := sendToAgent(agent.Session, agent.Block, ask); err != nil {
		return "", err
	}
	_ = appendLog(agent.Key, logEntry{By: byMe, Kind: kindReply, Text: what})
	return said, nil
}

// requestForm asks the board to open its dispatch form on the PR's ticket. A PR that names no
// ticket opens in the browser.
func (q *queueModel) requestForm(p Pr) tea.Cmd {
	key := jiraKey(p, nil)
	if key == "" {
		return q.browse(p.URL)
	}
	return func() tea.Msg { return openFormMsg{key: key} }
}

// browse opens the URL beside the board, and says so when it can't.
func (q *queueModel) browse(url string) tea.Cmd {
	return func() tea.Msg {
		if err := browse(url); err != nil {
			return queueStatusMsg{text: "Opening " + url + ": " + firstLine(err.Error()), color: cRed}
		}
		return nil
	}
}

// markReviewed takes the item out of what waits on me until it has something new: a report, a
// question, or for a PR, something else to wait on or something someone wrote on it.
func (q *queueModel) markReviewed(it queueItem) tea.Cmd {
	key, dkey, sig := it.Key, it.dismissKey(), it.Sig
	q.state, _ = updateState(func(s *State) { s.Dismissed[dkey] = sig })
	if it.Kind == prItem {
		q.say("Marked "+key+" reviewed; it comes back when what it waits on changes or someone writes on it", cOverlay)
	} else {
		q.say("Marked "+key+" reviewed; it moves up again with a new report", cOverlay)
	}
	return q.rebuild()
}

// resumeAgent reopens a closed agent: a new Rex session in its worktree that continues its latest
// conversation, recorded as the agent's session. With a message, the agent starts on it.
func resumeAgent(s State, key, title, dir, message string) (id string, err error) {
	agent, d := dispatchedAgent(s, key), s.Dispatched[key]
	d.Dir = dir
	cmd, err := placeOf(d).resume(key, d, agent, message)
	if err != nil {
		return "", err
	}
	id, _, err = newSession(d.Host, sessionLabel(key, title), dir, agent, cmd)
	if err != nil {
		return "", err
	}
	_, _ = updateState(func(s *State) {
		s.change(key, func(d *Dispatched) { d.Session, d.Agent = id, agent })
	})
	return id, nil
}

// resume reopens a closed agent from its row, and shows its session.
func (q *queueModel) resume(it queueItem) tea.Cmd {
	state, key, title, dir := q.state, it.Key, it.Title, it.Dir
	d := q.dispatchOf(it)
	if _, err := placeOf(d).resume(key, d, dispatchedAgent(state, key), ""); err != nil {
		q.say(err.Error(), cOverlay)
		return nil
	}
	q.say("Resuming "+key+"…", cSubtext)
	return func() tea.Msg {
		id, err := resumeAgent(state, key, title, dir, "")
		if err != nil {
			return queueStatusMsg{text: "Resuming " + key + ": " + err.Error(), color: cRed}
		}
		if err := rex.show(id); err != nil {
			return queueStatusMsg{text: "Switching to " + key + "'s session: " + err.Error(), color: cRed}
		}
		return pollQueue()
	}
}

// hide drops a closed agent from the queue after a second K. Its worktree stays dispatched, so the
// board's ^x can still remove it.
func (q *queueModel) hide(it queueItem) tea.Cmd {
	confirm := "hide " + it.Key
	if q.confirmKill != confirm {
		q.confirmKill = confirm
		q.say("K again drops "+it.Key+" from the queue; its worktree and report stay", cYellow)
		return nil
	}
	q.confirmKill = ""
	key := it.Key
	q.state, _ = updateState(func(s *State) { s.change(key, func(d *Dispatched) { d.Hidden = true }) })
	q.say("Dropped "+key+"; ^x on the board cleans up its worktree", cOverlay)
	return q.rebuild()
}

// openDiff shows the agent's work in a pager, suspending the queue: its changes since its dispatch,
// or a review's against the PR's base, as its place has them.
func (q *queueModel) openDiff(it queueItem) tea.Cmd {
	if noRepoTask(it.Key) {
		q.say("A task with no repo has no diff", cOverlay)
		return nil
	}
	d := q.dispatchOf(it)
	diff, err := placeOf(d).diff(it.Key, d, it.review())
	if err != nil {
		q.say(err.Error(), cOverlay)
		return nil
	}
	show := tea.ExecProcess(exec.Command("git", diff.args...), func(err error) tea.Msg {
		switch {
		case err != nil:
			return queueStatusMsg{text: "git diff: " + err.Error(), color: cRed}
		case diff.note != "":
			return queueStatusMsg{text: diff.note, color: cOverlay}
		}
		return nil
	})
	if diff.fetch == nil {
		return show
	}
	q.say(diff.fetching, cSubtext)
	return tea.Sequence(func() tea.Msg {
		if err := diff.fetch(); err != nil {
			return queueStatusMsg{text: "Fetching " + it.Key + "'s commits: " + firstLine(err.Error()), color: cRed}
		}
		return nil
	}, show)
}

// diffFrom is the commit the board diffs dir's work from: started, the commit its dispatch
// recorded, while the repo still has it; else, for none recorded (a review, a repo with no commit
// yet) or a commit gone with a gc, where the branch forked from diffBase. "" diffs against the
// index alone.
func diffFrom(dir string, review bool, started string) string {
	if started != "" {
		if _, err := sh(dir, "git", "cat-file", "-e", started+"^{commit}"); err == nil {
			return started
		}
	}
	if base := diffBase(dir, review); base != "" {
		if mb, err := sh(dir, "git", "merge-base", base, "HEAD"); err == nil {
			return strings.TrimSpace(mb)
		}
	}
	return ""
}

// diffBase is the branch the work started from: a ticket branch's upstream when it tracks one,
// else develop or origin's default branch. A review worktree is detached, so it is the latter.
func diffBase(dir string, review bool) string {
	if !review {
		if up, err := sh(dir, "git", "rev-parse", "--abbrev-ref", "@{upstream}"); err == nil {
			return strings.TrimSpace(up)
		}
	}
	out, _ := sh(dir, "git", "for-each-ref", "--format=%(refname:short)", "refs/remotes/origin")
	head, _ := sh(dir, "git", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	return baseBranch(strings.Fields(out), strings.TrimSpace(head))
}
