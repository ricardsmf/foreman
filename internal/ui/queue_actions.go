package ui

// What the queue's keys do with the item under the cursor: go to its agent, put an agent on its
// PR, tell its agent something, resume it, hide it, show its diff.

import (
	"cmp"
	"fmt"
	"os/exec"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/agents"
	"foreman/internal/browser"
	"foreman/internal/dispatch"
	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/place"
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
	return dispatch.PrAgent(q.State, q.all, p)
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
		said, err := dispatch.DeliverConflict(state, agent, p)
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
		said, err := dispatch.DeliverThreads(state, agent, p)
		if err != nil {
			return queueStatusMsg{text: fmt.Sprintf("Review threads of #%d: %s", p.Number, shell.FirstLine(err.Error())), color: tui.Red}
		}
		return queueStatusMsg{text: said, color: tui.Green}
	}, pollQueue)
}

// branchAgent is the agent on the PR's branch: the one fixing the PR, else its ticket's, while its
// worktree is on that branch.
func (q *Queue) branchAgent(p github.Pr) (queue.Item, bool) {
	return dispatch.BranchAgent(q.State, q.all, p)
}

// dispatchOf is the item's dispatch as the state has it, in the directory its row names.
func (q *Queue) dispatchOf(it queue.Item) state.Dispatched {
	d := q.State.Dispatched[it.Key]
	d.Dir = it.Dir
	return d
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
		id, err := dispatch.Resume(state, key, title, dir, "")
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

// showEvidence opens the key's evidence beside the board.
func showEvidence(key, title string, media []string) tea.Msg {
	said, err := evidence.Show(key, title, media)
	if err != nil {
		return queueStatusMsg{text: err.Error(), color: tui.Red}
	}
	if said == "" {
		return nil
	}
	return queueStatusMsg{text: said, color: tui.Green}
}
