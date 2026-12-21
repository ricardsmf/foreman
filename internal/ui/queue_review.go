package ui

// Reviewing an agent's work before its PR: codiff beside its pane, opened from the queue.

import (
	tea "charm.land/bubbletea/v2"

	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/tui"
)

// openReview opens the agent's work since its dispatch, committed or not, in codiff's terminal
// review, in a pane split right of the agent's. codiff's m types my comments into the agent's pane,
// so the agent has to be running: a closed one is resumed first.
func (q *Queue) openReview(it queue.Item) tea.Cmd {
	switch {
	case it.Kind != queue.AgentItem || it.Review():
		q.say("r reviews the work of a ticket's, a task's or a fix's agent", tui.Overlay)
		return nil
	case state.NoRepoTask(it.Key):
		q.say("A task with no repo has no diff", tui.Overlay)
		return nil
	case it.Host != "":
		q.say("r runs codiff on this machine, and "+it.Key+"'s worktree is on "+it.Host+": d shows its commits", tui.Overlay)
		return nil
	case !paths.Exists(it.Dir):
		q.say(paths.Tilde(it.Dir)+" is gone", tui.Overlay)
		return nil
	case it.Agent == "" || it.Block == "":
		q.say(it.Key+"'s agent isn't running: enter resumes it, then r reviews its work", tui.Overlay)
		return nil
	}
	q.say("Opening "+it.Key+"'s diff in codiff beside its agent; m there sends the agent your comments", tui.Subtext)
	session, block, dir, started := it.Session, it.Block, it.Dir, q.State.Dispatched[it.Key].StartedFrom
	return func() tea.Msg {
		if err := rex.Client.Split(block, reviewCmd(dir, block, place.DiffFrom(dir, false, started))); err != nil {
			return queueStatusMsg{text: "codiff: " + shell.FirstLine(err.Error()), color: tui.Red}
		}
		if err := rex.Client.Show(session); err != nil {
			return queueStatusMsg{text: shell.FirstLine(err.Error()), color: tui.Red}
		}
		return nil
	}
}

// reviewCmd is codiff's terminal review of dir's work: from the merge base with from to the working
// tree, untracked files too, which is what d shows; with no from, the uncommitted changes alone.
// --from-block names the agent's pane, which codiff sends the comments to. A bare commit would be
// read as that one commit, hence --branch.
func reviewCmd(dir, block, from string) []string {
	cmd := []string{shell.Which("codiff"), "--tui", "--here", "--from-block", block}
	if from != "" {
		cmd = append(cmd, "--branch", from)
	}
	return append(cmd, dir)
}
