package main

// Where a dispatch's agent runs. That is this machine, here, unless the config names agent hosts
// (hosts.go). The board, the queue and the commands ask a dispatch's place for whatever another
// machine does differently, so another kind of place is an implementation of place and nothing
// else: none of them knows a host.

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// A place is the machine a dispatch's agent runs on.
type place interface {
	// label names the place on a row and in a message: "" for this machine, else the host's.
	label() string
	// prepare makes the worktree the dispatch asks for and empties its agent's evidence directory
	// there. An error that is errNoAnswer says the place did nothing, as it didn't answer.
	prepare(spec worktreeSpec, progress func(string)) (prepared, error)
	// start runs the agent on its prompt in a new Rex session there. It returns what the state
	// keeps of the dispatch, and the session's label.
	start(l launch, progress func(string)) (d Dispatched, session string, err error)
	// resume is the command that continues the agent's conversation in d.Dir, on message when
	// there is one. An error says why no agent can start there now.
	resume(key string, d Dispatched, agent, message string) ([]string, error)
	// work is where the agent's commits are on this machine: the repo's checkout, the branch the
	// agent works on and the commit it has reached, each "" when it isn't known.
	work(key string, d Dispatched) (repo, branch, head string)
	// diff is how the agent's work since its dispatch is shown, a review's against its PR's base.
	// An error says why there is nothing to show now.
	diff(key string, d Dispatched, review bool) (workDiff, error)
	// hand puts file, one of this machine's, where the agent reads it, and returns its path there.
	hand(d Dispatched, file string) (string, error)
	// settle is how long an agent just started there may take to say it is working.
	settle() time.Duration
}

// errNoAnswer is a place that didn't answer when a dispatch went to it.
var errNoAnswer = errors.New("didn't answer")

// thisMachine, as the place a dispatch asks for, keeps it here whatever the repo's owner.
const thisMachine = "here"

// placeOf is where d's agent runs.
func placeOf(d Dispatched) place {
	if d.Host == "" {
		return here{}
	}
	return onHost(d.Host)
}

// A worktreeSpec is the worktree a ticket's or a task's dispatch needs. A place takes it as the
// dispatch builds it; an agent host's foreman reads it as JSON (foreman host prepare).
type worktreeSpec struct {
	Kind string `json:"kind"` // ticket or task
	// Repo is the repo's main checkout. An agent host gets it with ~/ for the home directory, and
	// has the repo where it is here.
	Repo string `json:"repo"`
	// Origin is cloned to Repo when an agent host has no checkout there.
	Origin   string `json:"origin,omitempty"`
	Key      string `json:"key"`
	Summary  string `json:"summary,omitempty"` // a ticket's
	Last     string `json:"last,omitempty"`    // the branch a ticket's last worktree was on
	Title    string `json:"title,omitempty"`   // a task's
	N        int    `json:"n,omitempty"`       // a task's number
	Base     string `json:"base,omitempty"`    // the branch a task starts from
	Worktree bool   `json:"worktree"`
	// BranchPrefix is the dispatching machine's, which an agent host without its config doesn't know.
	BranchPrefix string `json:"branchPrefix"`
}

// prepared is what a place made for a dispatch: the directory its agent works in, the branch that
// is on and the commit it starts from, and where the agent's report and evidence go there.
type prepared struct {
	Dir          string   `json:"dir"`
	Branch       string   `json:"branch"`
	From         string   `json:"from"`
	Evidence     string   `json:"evidence"`
	EvidenceRoot string   `json:"evidenceRoot"`
	Log          []string `json:"log"`
	// Skills is a directory on this machine that has the repo's skills as the agent finds them in
	// Dir: Dir itself here, the repo's checkout for a worktree on another machine.
	Skills string `json:"-"`
}

// A launch is the agent to start in what a place prepared.
type launch struct {
	agent, key, title string
	label             string // its Rex session's
	prompt            string
	repo              string // the repo's main checkout on this machine
	at                prepared
}

// A workDiff shows an agent's work: git, run with args. fetch, when there is one, brings the work
// to this machine first, and fetching says so while it runs. note is what the diff leaves out.
type workDiff struct {
	fetching string
	fetch    func() error
	args     []string
	note     string
}

// choosePlace is where a new dispatch of key in repo runs: the place asked for, else the one key
// ran in before, else the one the repo's dispatches go to (placeFor). byRule says the repo alone
// chose it. A dispatch that follows poteto-mode stays here, where its skill is installed.
func choosePlace(asked string, s State, key, repo, skill string) (at place, byRule bool, err error) {
	at, byRule, err = placeFor(asked, s, key, repo)
	if err != nil || skill == "" || at.label() == "" {
		return at, byRule, err
	}
	if !byRule {
		return nil, false, fmt.Errorf("poteto-mode's skill is on this machine; dispatch with --host %s to use it", thisMachine)
	}
	return here{}, false, nil
}

// prepareAt has the place prepare what spec asks for. A place the repo alone chose that doesn't
// answer leaves the dispatch to this machine, which note says; one asked for by name, or where
// the key ran before, fails instead.
func prepareAt(at place, byRule bool, spec worktreeSpec, progress func(string)) (place, prepared, string, error) {
	w, err := at.prepare(spec, progress)
	if !byRule || !errors.Is(err, errNoAnswer) {
		return at, w, "", err
	}
	progress(err.Error() + "; dispatching on this machine")
	note := " (" + at.label() + " didn't answer)"
	w, err = here{}.prepare(spec, progress)
	return here{}, w, note, err
}

// here is this machine: the place of every dispatch unless the config names agent hosts.
type here struct{}

func (here) label() string { return "" }

func (here) settle() time.Duration { return waitSettle }

func (here) prepare(spec worktreeSpec, progress func(string)) (prepared, error) {
	repo := spec.Repo
	p := prepared{Dir: repo}
	var err error
	switch {
	case spec.Kind == "ticket" && spec.Worktree:
		issue := Issue{Key: spec.Key, Summary: spec.Summary}
		p.Dir, p.Branch, err = prepareWorktree(repo, repo+"-"+strings.ToLower(spec.Key), issue, spec.Last, progress)
	case spec.Kind == "task" && spec.Worktree:
		p.Dir = fmt.Sprintf("%s-task-%d", repo, spec.N)
		p.Branch, err = prepareTaskWorktree(repo, p.Dir, spec.Title, spec.N, spec.Base, progress)
	case spec.Kind == "ticket" || spec.Kind == "task":
		p.Branch, err = workBranch(repo)
	default:
		return p, fmt.Errorf("no %q to prepare", spec.Kind)
	}
	if err != nil {
		return p, err
	}
	if err := resetEvidence(spec.Key); err != nil {
		return p, err
	}
	p.From, p.Evidence, p.EvidenceRoot, p.Skills = headCommit(p.Dir), evidenceDir(spec.Key), evidenceRoot, p.Dir
	return p, nil
}

func (here) start(l launch, progress func(string)) (Dispatched, string, error) {
	id, name, err := start(l.agent, l.key, l.prompt, l.at.Dir, l.label, progress)
	return Dispatched{Dir: l.at.Dir, Session: id, Agent: l.agent, Title: l.title, StartedFrom: l.at.From}, name, err
}

func (here) resume(_ string, d Dispatched, agent, message string) ([]string, error) {
	if !exists(d.Dir) {
		return nil, fmt.Errorf("%s is gone; dispatch it again from the board", tilde(d.Dir))
	}
	return resumeCommand(agent, message), nil
}

func (here) work(_ string, d Dispatched) (repo, branch, head string) {
	branch, head = worktreeHead(d.Dir)
	return mainCheckout(d.Dir), branch, head
}

// diff is the worktree's changes since the dispatch, anything uncommitted included.
func (here) diff(_ string, d Dispatched, review bool) (workDiff, error) {
	if !exists(d.Dir) {
		return workDiff{}, errors.New(tilde(d.Dir) + " is gone")
	}
	args := []string{"-C", d.Dir, "diff"}
	if from := diffFrom(d.Dir, review, d.StartedFrom); from != "" {
		args = append(args, from)
	}
	return workDiff{args: args}, nil
}

func (here) hand(_ Dispatched, file string) (string, error) { return file, nil }
