package core

// Dispatching a ticket or a task: a worktree, a prompt and an agent in a Rex session, at the place
// the dispatch goes to (place.go), and its record in the state.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/state"
)

type Dispatch struct {
	Issue    jira.Issue
	Agent    string
	Worktree bool
	Poteto   bool // the agent follows pstack's poteto-mode skill on top of the workflow
	Repo     string
	Context  string
	// Ticket is the ticket's markdown when the board already has it; empty means fetch it.
	Ticket string
	// Host is the place asked for: an agent host's label, thisMachine, or "" for where placeFor
	// puts it.
	Host string
}

// DispatchTicket creates or reuses the ticket's worktree and starts the agent on it in a new Rex session
// named after the ticket, in the place the dispatch goes to.
func DispatchTicket(ctx context.Context, jira *jira.Jira, d Dispatch, progress func(string)) (string, error) {
	issue := d.Issue
	skill, err := methodSkill(d.Poteto)
	if err != nil {
		return "", err
	}
	s := state.Load()
	at, byRule, err := choosePlace(d.Host, s, issue.Key, d.Repo, skill)
	if err != nil {
		return "", err
	}
	// Before the worktree: a ticket that can't be read leaves nothing behind.
	ticket := d.Ticket
	if ticket == "" {
		progress("Reading the ticket…")
		if ticket, err = jira.Detail(ctx, issue.Key); err != nil {
			return "", err
		}
	}
	spec := WorktreeSpec{Kind: "ticket", Repo: d.Repo, Key: issue.Key, Summary: issue.Summary,
		Last: s.Branches[issue.Key], Worktree: d.Worktree}
	at, w, note, err := prepareAt(at, byRule, spec, progress)
	if err != nil {
		return "", err
	}
	return launch{
		agent: d.Agent, key: issue.Key, title: issue.Summary, label: state.SessionLabel(issue.Key, issue.Summary), repo: d.Repo, at: w,
		prompt: ticketPromptIn(w.Skills, d, w.Dir, w.Branch, ticket, skill),
	}.start(at, note, progress)
}

// start runs the agent in the place that prepared its work, records the dispatch and returns the
// result line. note is what there is to add about where it runs.
func (l launch) start(at place, note string, progress func(string)) (string, error) {
	d, session, err := at.start(l, progress)
	if err != nil {
		return "", err
	}
	recordDispatch(l.key, d)
	on := ""
	if host := at.label(); host != "" {
		on = " on " + host
	}
	return fmt.Sprintf("✓ %s is working on %s%s in session %s · %s (%s)%s", l.agent, l.key, on, session, paths.Tilde(l.at.Dir), l.at.Branch, note), nil
}

type TaskDispatch struct {
	// Repo is "" for a task with no repo, which runs in a scratch directory of its own.
	Repo     string
	Agent    string
	Worktree bool
	Poteto   bool
	// Title names the task in its session, branch and the queue; empty takes the task's first line.
	Title string
	Task  string
	// Host is as Dispatch's.
	Host string
	// Base is the branch the worktree starts from, "" for origin's develop or default branch.
	Base string
}

// DispatchTask starts the agent on a task in a new worktree, `<repo>-task-<n>`, or in the checkout
// itself, in a new Rex session named after the task, in the place the dispatch goes to. A task
// with no repo runs in a new scratch directory on this machine.
func DispatchTask(d TaskDispatch, progress func(string)) (string, error) {
	task := strings.TrimSpace(d.Task)
	if task == "" {
		return "", errors.New("describe the task first")
	}
	title := cmp.Or(strings.TrimSpace(d.Title), state.TaskTitle(task))
	skill, err := methodSkill(d.Poteto)
	if err != nil {
		return "", err
	}
	if d.Repo == "" {
		if d.Host != "" && d.Host != thisMachine {
			return "", errors.New("a task with no repo runs on this machine")
		}
		return dispatchNoRepoTask(d, task, title, skill, progress)
	}
	// A task is new: it ran nowhere before.
	at, byRule, err := choosePlace(d.Host, state.State{}, "", d.Repo, skill)
	if err != nil {
		return "", err
	}
	key, n, err := state.NewTaskKey(d.Repo)
	if err != nil {
		return "", err
	}
	spec := WorktreeSpec{Kind: "task", Repo: d.Repo, Key: key, Title: title, N: n, Base: d.Base, Worktree: d.Worktree}
	at, w, note, err := prepareAt(at, byRule, spec, progress)
	if err != nil {
		return "", err
	}
	return launch{
		agent: d.Agent, key: key, title: title, label: state.SessionLabel(key, title), repo: d.Repo, at: w,
		prompt: taskPromptIn(w.Skills, key, title, task, w.Dir, w.Branch, d.Worktree, skill),
	}.start(at, note, progress)
}

func dispatchNoRepoTask(d TaskDispatch, task, title, skill string, progress func(string)) (string, error) {
	key, _, err := state.NewTaskKey("")
	if err != nil {
		return "", err
	}
	cwd := state.TaskDir(key)
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		return "", err
	}
	if err := ResetEvidence(key); err != nil {
		return "", err
	}
	prompt := noRepoTaskPrompt(key, title, task, cwd, skill)
	session, name, err := start(d.Agent, key, prompt, cwd, state.SessionLabel(key, title), progress)
	if err != nil {
		return "", err
	}
	MarkDispatched(key, title, cwd, session, d.Agent, "")
	return fmt.Sprintf("✓ %s is working on %s in session %s · %s (no repo)", d.Agent, key, name, paths.Tilde(cwd)), nil
}

// MarkDispatched records a dispatch on this machine. from is the commit the agent starts from, ""
// for none.
func MarkDispatched(key, title, cwd, session, agent, from string) {
	recordDispatch(key, state.Dispatched{Dir: cwd, Session: session, Agent: agent, Title: title, StartedFrom: from})
}

// recordDispatch puts d in the state as key's dispatch, under a new ID, and logs it.
func recordDispatch(key string, d state.Dispatched) {
	d.ID = newDispatchID()
	_, err := state.Update(func(s *state.State) {
		s.Dispatched[key] = d
		delete(s.Dismissed, key)
		delete(s.Branches, key)
	})
	if err != nil {
		return
	}
	_ = WriteEvents(LogEntry{Key: key, Dispatch: d.ID, By: ByMe, Kind: KindDispatched,
		Title: d.Title, Agent: d.Agent, Dir: d.Dir, Repo: cmp.Or(d.Repo, git.MainCheckout(d.Dir)), StartedFrom: d.StartedFrom})
}

// A dispatch fetches, creates a worktree and starts an agent; the browser sign-in alone may take minutes.
const DispatchTimeout = 10 * time.Minute
