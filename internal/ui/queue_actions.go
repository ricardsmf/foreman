package ui

// What the queue's keys do with the item under the cursor: go to its agent, put an agent on its
// PR, tell its agent something, resume it, hide it, show its diff.

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/agents"
	"foreman/internal/browser"
	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/place"
	"foreman/internal/platform"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/tui"
)

// open goes to the item's agent: its session, resumed when it is closed. A PR goes to the agent on
// it, else to the board's dispatch form.
func (q *Queue) open(it queue.Item) tea.Cmd {
	if it.Kind == queue.PrItem {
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
		if err := rex.Client.Show(session); err != nil {
			return queueStatusMsg{text: "Switching to " + it.Key + "'s session: " + err.Error(), color: tui.Red}
		}
		return nil
	}
}

// prAgent is the agent fixing the PR, else the one dispatched on its ticket, found by the Jira key in
// its title or branch.
// One I dropped from the queue isn't listed, but it is closed, so it is built from the state.
func (q *Queue) prAgent(p github.Pr) (queue.Item, bool) {
	key := state.FixKey(p.Key)
	if _, fixing := q.State.Dispatched[key]; !fixing {
		key = github.JiraKey(p, nil)
	}
	d, ok := q.State.Dispatched[key]
	if key == "" || !ok {
		return queue.Item{}, false
	}
	if n := slices.IndexFunc(q.all, func(it queue.Item) bool { return it.Kind == queue.AgentItem && it.Key == key }); n >= 0 {
		return q.all[n], true
	}
	return queue.Item{Kind: queue.AgentItem, Key: key, Title: d.Title, Session: d.Session, Dir: d.Dir}, true
}

// mergeBase has the agent on a conflicting PR's branch merge the PR's base in: the one fixing the
// PR, else its ticket's, while its worktree is on that branch. With none there, the board's
// dispatch form opens on the PR as a fix that asks the same.
func (q *Queue) mergeBase(it queue.Item) tea.Cmd {
	if it.Kind != queue.PrItem || !it.Pr.Conflict {
		q.say("m has the agent on a PR that conflicts with its base merge the base in; "+cmp.Or(it.Key, "this row")+" isn't one", tui.Overlay)
		return nil
	}
	p := *it.Pr
	agent, ok := q.branchAgent(p)
	if !ok {
		return func() tea.Msg { return openFormMsg{pr: &p, context: dispatch.ConflictAsk(p)} }
	}
	// What is typed into a prompt answers it, or picks one of its choices.
	if agent.Agent == "blocked" {
		q.say(agent.Key+" "+waitsFor(agent.Waits)+"; answer it first, then m again", tui.Yellow)
		return nil
	}
	state := q.State
	q.say(fmt.Sprintf("Telling %s to merge %s into #%d…", agent.Key, p.Base, p.Number), tui.Subtext)
	return tea.Sequence(func() tea.Msg {
		said, err := deliverConflict(state, agent, p)
		if err != nil {
			return queueStatusMsg{text: fmt.Sprintf("Merging %s into #%d: %s", p.Base, p.Number, shell.FirstLine(err.Error())), color: tui.Red}
		}
		return queueStatusMsg{text: said, color: tui.Green}
	}, pollQueue)
}

// fixThreads has the agent on my PR's branch address the PR's open review threads, which it
// reads from a file beside its report. With none there, the board's dispatch form opens on the PR
// as a fix, whose prompt carries the threads.
func (q *Queue) fixThreads(it queue.Item) tea.Cmd {
	if it.Kind != queue.PrItem || it.Pr.Threads == 0 {
		q.say("t is for a PR of yours with review threads to answer; "+cmp.Or(it.Key, "this row")+" isn't one", tui.Overlay)
		return nil
	}
	p := *it.Pr
	agent, ok := q.branchAgent(p)
	if !ok {
		return func() tea.Msg { return openFormMsg{pr: &p} }
	}
	if agent.Agent == "blocked" {
		q.say(agent.Key+" "+waitsFor(agent.Waits)+"; answer it first, then t again", tui.Yellow)
		return nil
	}
	state := q.State
	q.say(fmt.Sprintf("Telling %s to address #%d's review threads…", agent.Key, p.Number), tui.Subtext)
	return tea.Sequence(func() tea.Msg {
		said, err := deliverThreads(state, agent, p)
		if err != nil {
			return queueStatusMsg{text: fmt.Sprintf("Review threads of #%d: %s", p.Number, shell.FirstLine(err.Error())), color: tui.Red}
		}
		return queueStatusMsg{text: said, color: tui.Green}
	}, pollQueue)
}

// branchAgent is the agent on the PR's branch: the one fixing the PR, else its ticket's, while its
// worktree is on that branch.
func (q *Queue) branchAgent(p github.Pr) (queue.Item, bool) {
	agent, ok := q.prAgent(p)
	if !ok {
		return queue.Item{}, false
	}
	d := q.dispatchOf(agent)
	if _, branch, _ := place.Of(d).Work(agent.Key, d); branch != p.Branch {
		return queue.Item{}, false
	}
	return agent, true
}

// dispatchOf is the item's dispatch as the state has it, in the directory its row names.
func (q *Queue) dispatchOf(it queue.Item) state.Dispatched {
	d := q.State.Dispatched[it.Key]
	d.Dir = it.Dir
	return d
}

func deliverConflict(s state.State, agent queue.Item, p github.Pr) (string, error) {
	return tellAgent(s, agent, dispatch.ConflictAsk(p), fmt.Sprintf("merge %s into #%d", p.Base, p.Number))
}

// threadsFile is where a PR's review threads are written for the agent on its branch to read.
func threadsFile(key string) string { return filepath.Join(state.EvidenceDir(key), "threads.md") }

// threadsAsk is what the agent on a PR's branch is told when the PR has review threads to answer,
// which file holds. One line, as a pane takes it.
func threadsAsk(p github.Pr, file string) string {
	address := fmt.Sprintf("PR #%d, on this branch, has review threads to answer: they are in %s, with the PR's reviews and conversation. "+
		"Address each unresolved thread, and each review comment that asks for a change, keeping to the PR's scope; one you think is wrong or already handled, leave the code as it is and say why. "+
		"Then build, run the tests and linters that cover what you touched, and commit. ", p.Number, file)
	if !dispatch.PublishesFix(p.Mine, p.Branch) {
		return address + "Don't push, reply to or resolve comments. Say in your report what you did about each thread."
	}
	return address + "Once they are green, push the branch with a plain `git push`, never with force; reply on each thread you addressed with what changed, or why you left the code as it is; resolve the threads you fixed; and update the PR description where your change makes it wrong (`gh api graphql` has `addPullRequestReviewThreadReply` and `resolveReviewThread`). " +
		"With one still red, don't push, reply or resolve, and say in your report which one and why. " + dispatch.AskFirst + " Say in your report what you did about each thread, and what you pushed and posted."
}

// deliverThreads writes the PR's discussion, as a fix's prompt has it, beside the agent's report,
// and tells the agent to address its threads.
func deliverThreads(s state.State, agent queue.Item, p github.Pr) (string, error) {
	d, err := github.Discussion(p)
	if err != nil {
		return "", err
	}
	file := threadsFile(agent.Key)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	text := fmt.Sprintf("# Review threads on %s#%d\n\n%s", p.Repo, p.Number, github.DiscussionMarkdown(d))
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		return "", err
	}
	on := s.Dispatched[agent.Key]
	if file, err = place.Of(on).Hand(on, file); err != nil {
		return "", err
	}
	return tellAgent(s, agent, threadsAsk(p, file), fmt.Sprintf("address #%d's review threads", p.Number))
}

// tellAgent types the ask into the agent's pane, or resumes a closed agent on it, and logs what it
// was told.
func tellAgent(s state.State, agent queue.Item, ask, what string) (string, error) {
	said := "✓ Told " + agent.Key + " to " + what
	if agent.Agent == "" {
		if _, err := resumeAgent(s, agent.Key, agent.Title, agent.Dir, ask); err != nil {
			return "", err
		}
		said = "✓ Resumed " + agent.Key + " to " + what
	} else if err := rex.SendToAgent(agent.Session, agent.Block, ask); err != nil {
		return "", err
	}
	_ = eventlog.Append(agent.Key, eventlog.Entry{By: eventlog.ByMe, Kind: eventlog.KindReply, Text: what})
	return said, nil
}

// requestForm asks the board to open its dispatch form on the PR's ticket. A PR that names no
// ticket opens in the browser.
func (q *Queue) requestForm(p github.Pr) tea.Cmd {
	key := github.JiraKey(p, nil)
	if key == "" {
		return q.browse(p.URL)
	}
	return func() tea.Msg { return openFormMsg{key: key} }
}

// browse opens the URL beside the board, and says so when it can't.
func (q *Queue) browse(url string) tea.Cmd {
	return func() tea.Msg {
		if err := browser.Browse(url); err != nil {
			return queueStatusMsg{text: "Opening " + url + ": " + shell.FirstLine(err.Error()), color: tui.Red}
		}
		return nil
	}
}

// markReviewed takes the item out of what waits on me until it has something new: a report, a
// question, or for a PR, something else to wait on or something someone wrote on it.
func (q *Queue) markReviewed(it queue.Item) tea.Cmd {
	key, dkey, sig := it.Key, it.DismissKey(), it.Sig
	q.State, _ = state.Update(func(s *state.State) { s.Dismissed[dkey] = sig })
	if it.Kind == queue.PrItem {
		q.say("Marked "+key+" reviewed; it comes back when what it waits on changes or someone writes on it", tui.Overlay)
	} else {
		q.say("Marked "+key+" reviewed; it moves up again with a new report", tui.Overlay)
	}
	return q.rebuild()
}

// resumeAgent reopens a closed agent: a new Rex session in its worktree that continues its latest
// conversation, recorded as the agent's session. With a message, the agent starts on it.
func resumeAgent(s state.State, key, title, dir, message string) (id string, err error) {
	agent, d := agents.DispatchedAgent(s, key), s.Dispatched[key]
	d.Dir = dir
	cmd, err := place.Of(d).Resume(key, d, agent, message)
	if err != nil {
		return "", err
	}
	id, _, err = rex.NewSession(d.Host, state.SessionLabel(key, title), dir, agent, cmd)
	if err != nil {
		return "", err
	}
	_, _ = state.Update(func(s *state.State) {
		s.Change(key, func(d *state.Dispatched) { d.Session, d.Agent = id, agent })
	})
	return id, nil
}

// resume reopens a closed agent from its row, and shows its session.
func (q *Queue) resume(it queue.Item) tea.Cmd {
	state, key, title, dir := q.State, it.Key, it.Title, it.Dir
	d := q.dispatchOf(it)
	if _, err := place.Of(d).Resume(key, d, agents.DispatchedAgent(state, key), ""); err != nil {
		q.say(err.Error(), tui.Overlay)
		return nil
	}
	q.say("Resuming "+key+"…", tui.Subtext)
	return func() tea.Msg {
		id, err := resumeAgent(state, key, title, dir, "")
		if err != nil {
			return queueStatusMsg{text: "Resuming " + key + ": " + err.Error(), color: tui.Red}
		}
		if err := rex.Client.Show(id); err != nil {
			return queueStatusMsg{text: "Switching to " + key + "'s session: " + err.Error(), color: tui.Red}
		}
		return pollQueue()
	}
}

// hide drops a closed agent from the queue after a second K. Its worktree stays dispatched, so the
// board's ^x can still remove it.
func (q *Queue) hide(it queue.Item) tea.Cmd {
	confirm := "hide " + it.Key
	if q.confirmKill != confirm {
		q.confirmKill = confirm
		q.say("K again drops "+it.Key+" from the queue; its worktree and report stay", tui.Yellow)
		return nil
	}
	q.confirmKill = ""
	key := it.Key
	q.State, _ = state.Update(func(s *state.State) { s.Change(key, func(d *state.Dispatched) { d.Hidden = true }) })
	q.say("Dropped "+key+"; ^x on the board cleans up its worktree", tui.Overlay)
	return q.rebuild()
}

// openDiff shows the agent's work in a pager, suspending the queue: its changes since its dispatch,
// or a review's against the PR's base, as its place has them.
func (q *Queue) openDiff(it queue.Item) tea.Cmd {
	if state.NoRepoTask(it.Key) {
		q.say("A task with no repo has no diff", tui.Overlay)
		return nil
	}
	d := q.dispatchOf(it)
	diff, err := place.Of(d).Diff(it.Key, d, it.Review())
	if err != nil {
		q.say(err.Error(), tui.Overlay)
		return nil
	}
	show := tea.ExecProcess(exec.Command("git", diff.Args...), func(err error) tea.Msg {
		switch {
		case err != nil:
			return queueStatusMsg{text: "git diff: " + err.Error(), color: tui.Red}
		case diff.Note != "":
			return queueStatusMsg{text: diff.Note, color: tui.Overlay}
		}
		return nil
	})
	if diff.Fetch == nil {
		return show
	}
	q.say(diff.Fetching, tui.Subtext)
	return tea.Sequence(func() tea.Msg {
		if err := diff.Fetch(); err != nil {
			return queueStatusMsg{text: "Fetching " + it.Key + "'s commits: " + shell.FirstLine(err.Error()), color: tui.Red}
		}
		return nil
	}, show)
}

// showEvidence writes the key's evidence page and opens it: in a new tab of the browser already in
// this Rex tab, or else in a browser split right of the board's pane. Outside Rex, or without
// terminal-browser, the media open in their default apps.
func showEvidence(key, title string, media []string) tea.Msg {
	dir := state.EvidenceDir(key)
	page := filepath.Join(dir, evidence.PageName)
	fallback := func() tea.Msg {
		if len(media) == 0 {
			return queueStatusMsg{text: "No screenshots or video for " + key + ", and no terminal-browser to show its captures", color: tui.Overlay}
		}
		if err := platform.OpenFiles(media...); err != nil {
			return queueStatusMsg{text: "Opening " + key + "'s evidence: " + err.Error(), color: tui.Red}
		}
		return nil
	}
	block, ls, ok := browser.BesideBoard()
	if !ok {
		return fallback()
	}
	html, err := evidence.Page(dir, key, title)
	if err == nil {
		err = os.WriteFile(page, []byte(html), 0o644)
	}
	if err != nil {
		return queueStatusMsg{text: "Writing " + key + "'s evidence page: " + err.Error(), color: tui.Red}
	}
	newTab, err := browser.ShowBeside(block, ls, page)
	if err != nil {
		return queueStatusMsg{text: "Opening " + key + "'s evidence: " + shell.FirstLine(err.Error()), color: tui.Red}
	}
	if newTab {
		return queueStatusMsg{text: "✓ Opened " + key + "'s evidence in a new tab of the browser beside", color: tui.Green}
	}
	return queueStatusMsg{text: "✓ Opened " + key + "'s evidence beside the board", color: tui.Green}
}
