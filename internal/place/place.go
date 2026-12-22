package place

// Where a dispatch's agent runs. That is this machine, here, unless the config names agent hosts
// (hosts.go). The board, the queue and the commands ask a dispatch's place for whatever another
// machine does differently, so another kind of place is an implementation of place and nothing
// else: none of them knows a host.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"foreman/internal/agents"
	"foreman/internal/evidence"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// A place is the machine a dispatch's agent runs on.
type Place interface {
	// label names the place on a row and in a message: "" for this machine, else the host's.
	Label() string
	// Prepare makes the worktree the dispatch asks for and empties its agent's evidence directory
	// there. An error that is errNoAnswer says the place did nothing, as it didn't answer.
	Prepare(spec WorktreeSpec, progress func(string)) (Prepared, error)
	// start runs the agent on its prompt in a new Rex session there. It returns what the state
	// keeps of the dispatch, and the session's label.
	Start(l Launch, progress func(string)) (d state.Dispatched, session string, err error)
	// Resume is the command that continues the agent's conversation in d.Dir, on message when
	// there is one. An error says why no agent can start there now.
	Resume(key string, d state.Dispatched, agent, message string) ([]string, error)
	// Work is where the agent's commits are on this machine: the repo's checkout, the branch the
	// agent works on and the commit it has reached, each "" when it isn't known.
	Work(key string, d state.Dispatched) (repo, branch, head string)
	// Diff is how the agent's work since its dispatch is shown, a review's against its PR's base.
	// An error says why there is nothing to show now.
	Diff(key string, d state.Dispatched, review bool) (workDiff, error)
	// Hand puts file, one of this machine's, where the agent reads it, and returns its path there.
	Hand(d state.Dispatched, file string) (string, error)
	// Settle is how long an agent just started there may take to say it is working.
	Settle() time.Duration
}

// errNoAnswer is a place that didn't answer when a dispatch went to it.
var errNoAnswer = errors.New("didn't answer")

// thisMachine, as the place a dispatch asks for, keeps it here whatever the repo's owner.
const ThisMachine = "here"

// PlaceOf is where d's agent runs.
func Of(d state.Dispatched) Place {
	if d.Host == "" {
		return Here{}
	}
	return onHost(d.Host)
}

// A WorktreeSpec is the worktree a ticket's or a task's dispatch needs. A place takes it as the
// dispatch builds it; an agent host's foreman reads it as JSON (foreman host prepare).
type WorktreeSpec struct {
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

// Prepared is what a place made for a dispatch: the directory its agent works in, the branch that
// is on and the commit it starts from, and where the agent's report and evidence go there.
type Prepared struct {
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
type Launch struct {
	Agent, Key, Title string
	Effort            string // "" for the level saved for its model
	Label             string // its Rex session's
	Prompt            string
	Images            string // a directory of the ticket's images, "" for none
	Repo              string // the repo's main checkout on this machine
	At                Prepared
}

// ImagesDir is where in the evidence directory the ticket's images go: one below it, so they
// don't count as the agent's evidence.
const ImagesDir = "ticket"

// addImages copies the launch's images into its evidence directory on this machine.
func (l Launch) addImages() error {
	if l.Images == "" {
		return nil
	}
	return os.CopyFS(filepath.Join(state.EvidenceDir(l.Key), ImagesDir), os.DirFS(l.Images))
}

// A workDiff shows an agent's work: git, run with args. fetch, when there is one, brings the work
// to this machine first, and fetching says so while it runs. note is what the diff leaves out.
type workDiff struct {
	Fetching string
	Fetch    func() error
	Args     []string
	Note     string
}

// choosePlace is where a new dispatch of key in repo runs: the place asked for, else the one key
// ran in before, else the one the repo's dispatches go to (placeFor). byRule says the repo alone
// chose it. A dispatch that follows poteto-mode stays here, where its skill is installed.
func Choose(asked string, s state.State, key, repo, skill string) (at Place, byRule bool, err error) {
	at, byRule, err = placeFor(asked, s, key, repo)
	if err != nil || skill == "" || at.Label() == "" {
		return at, byRule, err
	}
	if !byRule {
		return nil, false, fmt.Errorf("poteto-mode's skill is on this machine; dispatch with --host %s to use it", ThisMachine)
	}
	return Here{}, false, nil
}

// prepareAt has the place prepare what spec asks for. A place the repo alone chose that doesn't
// answer leaves the dispatch to this machine, which note says; one asked for by name, or where
// the key ran before, fails instead.
func PrepareAt(at Place, byRule bool, spec WorktreeSpec, progress func(string)) (Place, Prepared, string, error) {
	w, err := at.Prepare(spec, progress)
	if !byRule || !errors.Is(err, errNoAnswer) {
		return at, w, "", err
	}
	progress(err.Error() + "; dispatching on this machine")
	note := " (" + at.Label() + " didn't answer)"
	w, err = Here{}.Prepare(spec, progress)
	return Here{}, w, note, err
}

// Here is this machine: the place of every dispatch unless the config names agent hosts.
type Here struct{}

func (Here) Label() string { return "" }

func (Here) Settle() time.Duration { return WaitSettle }

func (Here) Prepare(spec WorktreeSpec, progress func(string)) (Prepared, error) {
	repo := spec.Repo
	p := Prepared{Dir: repo}
	var err error
	switch {
	case spec.Kind == "ticket" && spec.Worktree:
		issue := jira.Issue{Key: spec.Key, Summary: spec.Summary}
		p.Dir, p.Branch, err = git.PrepareWorktree(repo, repo+"-"+strings.ToLower(spec.Key), issue, spec.Last, progress)
	case spec.Kind == "task" && spec.Worktree:
		p.Dir = fmt.Sprintf("%s-task-%d", repo, spec.N)
		p.Branch, err = git.PrepareTaskWorktree(repo, p.Dir, spec.Title, spec.N, spec.Base, progress)
	case spec.Kind == "ticket" || spec.Kind == "task":
		p.Branch, err = git.WorkBranch(repo)
	default:
		return p, fmt.Errorf("no %q to prepare", spec.Kind)
	}
	if err != nil {
		return p, err
	}
	if err := evidence.Reset(spec.Key); err != nil {
		return p, err
	}
	p.From, p.Evidence, p.EvidenceRoot, p.Skills = git.HeadCommit(p.Dir), state.EvidenceDir(spec.Key), paths.EvidenceRoot, p.Dir
	return p, nil
}

func (Here) Start(l Launch, progress func(string)) (state.Dispatched, string, error) {
	if err := l.addImages(); err != nil {
		return state.Dispatched{}, "", err
	}
	id, name, err := agents.Start(l.Agent, l.Effort, l.Key, l.Prompt, l.At.Dir, l.Label, progress)
	return state.Dispatched{Dir: l.At.Dir, Session: id, Agent: l.Agent, Effort: l.Effort, Title: l.Title, StartedFrom: l.At.From}, name, err
}

func (Here) Resume(_ string, d state.Dispatched, agent, message string) ([]string, error) {
	if !paths.Exists(d.Dir) {
		return nil, fmt.Errorf("%s is gone; dispatch it again from the board", paths.Tilde(d.Dir))
	}
	return agents.ResumeCommand(agent, d.Effort, message), nil
}

func (Here) Work(_ string, d state.Dispatched) (repo, branch, head string) {
	branch, head = git.WorktreeHead(d.Dir)
	return git.MainCheckout(d.Dir), branch, head
}

// Diff is the worktree's changes since the dispatch, anything uncommitted included.
func (Here) Diff(_ string, d state.Dispatched, review bool) (workDiff, error) {
	if !paths.Exists(d.Dir) {
		return workDiff{}, errors.New(paths.Tilde(d.Dir) + " is gone")
	}
	args := []string{"-C", d.Dir, "diff"}
	if from := DiffFrom(d.Dir, review, d.StartedFrom); from != "" {
		args = append(args, from)
	}
	return workDiff{Args: args}, nil
}

func (Here) Hand(_ state.Dispatched, file string) (string, error) { return file, nil }

// DiffFrom is the commit the board diffs dir's work from: started, the commit its dispatch
// recorded, while the repo still has it; else, for none recorded (a review, a repo with no commit
// yet) or a commit gone with a gc, where the branch forked from diffBase. "" diffs against the
// index alone.
func DiffFrom(dir string, review bool, started string) string {
	if started != "" {
		if _, err := shell.Run(dir, "git", "cat-file", "-e", started+"^{commit}"); err == nil {
			return started
		}
	}
	if base := diffBase(dir, review); base != "" {
		if mb, err := shell.Run(dir, "git", "merge-base", base, "HEAD"); err == nil {
			return strings.TrimSpace(mb)
		}
	}
	return ""
}

// diffBase is the branch the work started from: a ticket branch's upstream when it tracks one,
// else develop or origin's default branch. A review worktree is detached, so it is the latter.
func diffBase(dir string, review bool) string {
	if !review {
		if up, err := shell.Run(dir, "git", "rev-parse", "--abbrev-ref", "@{upstream}"); err == nil {
			return strings.TrimSpace(up)
		}
	}
	out, _ := shell.Run(dir, "git", "for-each-ref", "--format=%(refname:short)", "refs/remotes/origin")
	head, _ := shell.Run(dir, "git", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	return git.BaseBranch(strings.Fields(out), strings.TrimSpace(head))
}

// WaitSettle is how long wait gives an agent that isn't working to start: a reply sent just
// before takes a moment to show as working.
const WaitSettle = 10 * time.Second
