package dispatch

// Dispatching a ticket or a task: a worktree, a prompt and an agent in a Rex session, at the place
// the dispatch goes to (package place), and its record in the state.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"foreman/internal/agents"
	"foreman/internal/config"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/state"
)

type Dispatch struct {
	Issue    jira.Issue
	Agent    string
	Effort   string // "" for the level saved for the agent's model
	Worktree bool
	Poteto   bool // the agent follows pstack's poteto-mode skill on top of the workflow
	Scope    bool // the agent scopes the ticket first, and builds it once I approve that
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
func Ticket(ctx context.Context, jira *jira.Jira, d Dispatch, progress func(string)) (string, error) {
	issue := d.Issue
	skill, err := methodSkill(d.Poteto)
	if err != nil {
		return "", err
	}
	s := state.Load()
	at, byRule, err := place.Choose(d.Host, s, issue.Key, d.Repo, skill)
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
	tmp, err := os.MkdirTemp("", "foreman-images-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	section, images := ticketImages(ctx, jira, issue.Key, tmp, progress)
	ticket += section
	spec := place.WorktreeSpec{Kind: "ticket", Repo: d.Repo, Key: issue.Key, Summary: issue.Summary,
		Last: s.Branches[issue.Key], Worktree: d.Worktree}
	at, w, note, err := place.PrepareAt(at, byRule, spec, progress)
	if err != nil {
		return "", err
	}
	return startLaunch(place.Launch{
		Agent: d.Agent, Effort: d.Effort, Key: issue.Key, Title: issue.Summary, Label: state.SessionLabel(issue.Key, issue.Summary), Repo: d.Repo, At: w,
		Prompt: ticketPromptIn(w.Skills, d, w.Dir, w.Branch, ticket, skill), Images: images,
	}, at, func(on *state.Dispatched) {
		on.Scoping, on.OpensPr = d.Scope, config.OpensDraftPrs(filepath.Base(d.Repo))
	}, note, progress)
}

// startLaunch runs l's agent in the place that prepared its work, records the dispatch and returns
// the result line. told adds what the prompt has it do to the record, and note is what there is to add
// about where it runs.
func startLaunch(l place.Launch, at place.Place, told func(*state.Dispatched), note string, progress func(string)) (string, error) {
	d, session, err := at.Start(l, progress)
	if err != nil {
		return "", err
	}
	if told != nil {
		told(&d)
	}
	recordDispatch(l.Key, d)
	on := ""
	if host := at.Label(); host != "" {
		on = " on " + host
	}
	return fmt.Sprintf("✓ %s is working on %s%s in session %s · %s (%s)%s", l.Agent, l.Key, on, session, paths.Tilde(l.At.Dir), l.At.Branch, note), nil
}

type TaskDispatch struct {
	// Repo is "" for a task with no repo, which runs in a scratch directory of its own.
	Repo     string
	Agent    string
	Effort   string // as Dispatch's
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
func Task(d TaskDispatch, progress func(string)) (string, error) {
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
		if d.Host != "" && d.Host != place.ThisMachine {
			return "", errors.New("a task with no repo runs on this machine")
		}
		return dispatchNoRepoTask(d, task, title, skill, progress)
	}
	// A task is new: it ran nowhere before.
	at, byRule, err := place.Choose(d.Host, state.State{}, "", d.Repo, skill)
	if err != nil {
		return "", err
	}
	key, n, err := state.NewTaskKey(d.Repo)
	if err != nil {
		return "", err
	}
	spec := place.WorktreeSpec{Kind: "task", Repo: d.Repo, Key: key, Title: title, N: n, Base: d.Base, Worktree: d.Worktree}
	at, w, note, err := place.PrepareAt(at, byRule, spec, progress)
	if err != nil {
		return "", err
	}
	return startLaunch(place.Launch{
		Agent: d.Agent, Effort: d.Effort, Key: key, Title: title, Label: state.SessionLabel(key, title), Repo: d.Repo, At: w,
		Prompt: taskPromptIn(w.Skills, key, title, task, w.Dir, w.Branch, d.Worktree, skill),
	}, at, nil, note, progress)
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
	if err := evidence.Reset(key); err != nil {
		return "", err
	}
	prompt := noRepoTaskPrompt(key, title, task, cwd, skill)
	session, name, err := agents.Start(d.Agent, d.Effort, key, prompt, cwd, state.SessionLabel(key, title), progress)
	if err != nil {
		return "", err
	}
	MarkDispatched(key, title, cwd, session, d.Agent, d.Effort, "")
	return fmt.Sprintf("✓ %s is working on %s in session %s · %s (no repo)", d.Agent, key, name, paths.Tilde(cwd)), nil
}

// MarkDispatched records a dispatch on this machine. effort is the level asked for, "" for none;
// from is the commit the agent starts from, "" for none.
func MarkDispatched(key, title, cwd, session, agent, effort, from string) {
	recordDispatch(key, state.Dispatched{Dir: cwd, Session: session, Agent: agent, Effort: effort, Title: title, StartedFrom: from})
}

// recordDispatch puts d in the state as key's dispatch, under a new ID, and logs it.
func recordDispatch(key string, d state.Dispatched) {
	d.ID = eventlog.NewDispatchID()
	_, err := state.Update(func(s *state.State) {
		s.Dispatched[key] = d
		delete(s.Dismissed, key)
		delete(s.Branches, key)
	})
	if err != nil {
		return
	}
	_ = eventlog.Write(eventlog.Entry{Key: key, Dispatch: d.ID, By: eventlog.ByMe, Kind: eventlog.KindDispatched,
		Title: d.Title, Agent: d.Agent, Dir: d.Dir, Repo: cmp.Or(d.Repo, git.MainCheckout(d.Dir)), StartedFrom: d.StartedFrom})
}

// A dispatch fetches, creates a worktree and starts an agent; the browser sign-in alone may take minutes.
const Timeout = 10 * time.Minute
