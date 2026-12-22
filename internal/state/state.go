package state

// The state file: every dispatch and what foreman remembers between runs, shared by each foreman
// that runs, under a lock.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"foreman/internal/paths"
)

// A Dispatched is everything the state keeps of one dispatch, so forgetting its key forgets it all.
type Dispatched struct {
	// Dir is the directory its agent works in.
	Dir string `json:"dir"`
	// Session is its agent's latest Rex session, by its ID, which survives a rename.
	Session string `json:"session,omitempty"`
	// Agent is the agent dispatched, to resume it with once its session is closed.
	Agent string `json:"agent,omitempty"`
	// Effort is the effort level asked for at dispatch, to resume it at; "" for the one saved for
	// its model.
	Effort string `json:"effort,omitempty"`
	// Title is the ticket's or PR's summary, for the queue.
	Title string `json:"title,omitempty"`
	// StartedFrom is the commit a ticket's, task's or fix's worktree was on at dispatch: the board
	// diffs the agent's work from there, leaving out a reused branch's earlier commits.
	StartedFrom string `json:"startedFrom,omitempty"`
	// Hidden is whether I dropped its closed session from the queue. The worktree stays dispatched,
	// for the board's cleanup; reopening the session or dispatching again shows it.
	Hidden bool `json:"hidden,omitempty"`
	// ID tells this dispatch from the key's others in the event log.
	ID string `json:"id,omitempty"`
	// What the event log has of it, so that each change is logged once whichever process sees it:
	// its report's time, the PR it opened and how that one ended ("merged", "closed"), and why the
	// dispatch is over ("merged", "closed", "done").
	Reported time.Time `json:"reported,omitzero"`
	Pr       string    `json:"pr,omitempty"`
	PrEnded  string    `json:"prEnded,omitempty"`
	// Scoping is whether a ticket's agent was told to scope it first, until I approve that.
	Scoping bool `json:"scoping,omitempty"`
	// OpensPr is whether its agent was told to push its branch and open a draft PR of it.
	OpensPr bool `json:"opensPr,omitempty"`
	// OnMain is whether the merge of its PR has reached the repo's main branch.
	OnMain bool   `json:"onMain,omitempty"`
	Ended  string `json:"ended,omitempty"`
	// CIAsked is the head of its PR whose failed CI its agent was last told to fix, and CIAsks how many
	// times foreman told it so by itself since the PR's CI last passed.
	CIAsked string `json:"ciAsked,omitempty"`
	CIAsks  int    `json:"ciAsks,omitempty"`
	// Kept is why its worktree stayed when its PR ended, which cleanup.Auto would have removed:
	// "uncommitted changes", "agent working"…
	Kept string `json:"kept,omitempty"`
	// Drafts is whether a review's agent may leave what it found on the PR as a pending review of
	// mine, and Drafted that review's page once it has.
	Drafts  bool   `json:"drafts,omitempty"`
	Drafted string `json:"drafted,omitempty"`
	// DraftedAt is when.
	DraftedAt time.Time `json:"draftedAt,omitzero"`
	// Host is the agent host it runs on, "" for this machine. Dir is then a path there, and Branch
	// the branch its worktree is on, Repo the repo's checkout here, which its commits are fetched
	// into (hostWorkRef), and HostEvidence its evidence directory there.
	Host         string `json:"host,omitempty"`
	Branch       string `json:"branch,omitempty"`
	Repo         string `json:"repo,omitempty"`
	HostEvidence string `json:"hostEvidence,omitempty"`
	// HostRead is whether its evidence was read from its host since its session there closed:
	// nothing writes it then, so the queue stops asking the host for it.
	HostRead bool `json:"hostRead,omitempty"`
}

type State struct {
	RepoByProject map[string]string `json:"repoByProject"`
	// AgentByRepo maps a repo's main checkout to the agent last dispatched there.
	AgentByRepo map[string]string `json:"agentByRepo,omitempty"`
	// Dispatched maps a ticket, PR or task key to its dispatch.
	Dispatched map[string]Dispatched `json:"dispatches"`
	// Panes maps a Rex session's ID to the pane its agent runs in, as Rex made it at dispatch: the
	// agent's state is read from that pane and replies are typed there, whatever else the session
	// holds. A session without one gets its oldest pane that reports a status.
	Panes map[string]string `json:"panes,omitempty"`
	// Dismissed maps a queue item to what it showed when marked reviewed: an agent item, by its key,
	// moves up again when its report has another outcome or question; a PR item, by "pr:" and its key,
	// when its status changes.
	Dismissed map[string]string `json:"dismissed,omitempty"`
	// TaskSeq holds the last task number used in each repo, by the repo's directory name.
	TaskSeq map[string]int `json:"taskSeq,omitempty"`
	// Branches maps a ticket to the branch its worktree was on when cleanup removed it: of the
	// several a ticket may have, its next dispatch goes back to that one, and drops the note.
	Branches map[string]string `json:"branches,omitempty"`
}

// Change applies fn to key's dispatch, when it has one.
func (s *State) Change(key string, fn func(*Dispatched)) {
	if d, ok := s.Dispatched[key]; ok {
		fn(&d)
		s.Dispatched[key] = d
	}
}

// stateMu serialises read-modify-write cycles: goroutines of one foreman may both update the file.
var stateMu sync.Mutex

// lockState does the same across processes: the commands a block runs side by side each rewrite the file, and
// without the lock one's write drops what the other wrote since its read.
func lockState() (unlock func(), err error) { return LockFile(paths.StateFile + ".lock") }

// LockFile holds an exclusive lock on file, across processes and within this one, until unlock.
func LockFile(file string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return func() {}, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return func() {}, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return func() {}, err
	}
	// Closing the file releases the lock.
	return func() { _ = f.Close() }, nil
}

func Load() State {
	stateMu.Lock()
	defer stateMu.Unlock()
	return readState()
}

func readState() State {
	var s State
	if b, err := os.ReadFile(paths.StateFile); err == nil {
		if json.Unmarshal(b, &s) != nil {
			// Keep the unreadable file for inspection instead of overwriting it on the next save.
			_ = os.Rename(paths.StateFile, paths.StateFile+".corrupt")
			s = State{}
		}
	}
	if s.RepoByProject == nil {
		s.RepoByProject = map[string]string{}
	}
	if s.AgentByRepo == nil {
		s.AgentByRepo = map[string]string{}
	}
	if s.Dispatched == nil {
		s.Dispatched = map[string]Dispatched{}
	}
	if s.Panes == nil {
		s.Panes = map[string]string{}
	}
	if s.Dismissed == nil {
		s.Dismissed = map[string]string{}
	}
	if s.TaskSeq == nil {
		s.TaskSeq = map[string]int{}
	}
	if s.Branches == nil {
		s.Branches = map[string]string{}
	}
	return s
}

// Update applies change to the state on disk and writes it back atomically.
func Update(change func(*State)) (State, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	unlock, err := lockState()
	defer unlock()
	s := readState()
	change(&s)
	if err != nil {
		return s, err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return s, err
	}
	return s, ReplaceFile(paths.StateFile, b)
}

// ReplaceFile writes the file whole: a reader sees the old one or the new one.
func ReplaceFile(file string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // a no-op once renamed
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
