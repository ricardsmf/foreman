package eventlog

// The event log: one line per thing that happened in a dispatch, from its start to its cleanup,
// beside the state file. Nothing removes it, so a cleanup or the key's next dispatch keeps what
// happened before.

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// A LogEntry is one line of the event log. Dispatch tells apart the runs of one key: a key is
// dispatched again with --again or after a cleanup.
type Entry struct {
	At       time.Time `json:"at"`
	Key      string    `json:"key,omitempty"`
	Dispatch string    `json:"dispatch,omitempty"`
	By       string    `json:"by"`   // agent, me, foreman
	Kind     string    `json:"kind"` // see the kinds below
	Text     string    `json:"text,omitempty"`
	// What a dispatched event records of the dispatch.
	Title       string `json:"title,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Dir         string `json:"dir,omitempty"`
	Repo        string `json:"repo,omitempty"`
	StartedFrom string `json:"startedFrom,omitempty"`
}

// ByForeman is foreman itself, noting what it saw: a report, a PR, a ticket, a worktree gone.
const ByForeman = "foreman"

const (
	ByAgent = "agent"
	ByMe    = "me"
)

const (
	KindDispatched      = "dispatched"
	kindReported        = "reported"
	kindReportRewritten = "report-rewritten"
	KindPrOpened        = "pr-opened"
	KindCleanedUp       = "cleaned-up"
	// KindReply is a message I had foreman type into the agent's pane: m's merge, t's threads.
	KindReply  = "reply"
	kindMerged = "pr-merged"
	// KindOnMain is the merge of a dispatch's PR reaching the repo's main branch.
	KindOnMain = "on-main"
	// KindDrafted is a review's agent leaving its findings on the PR, pending until I submit them.
	KindDrafted = "review-drafted"
)

// endedKinds name the event for each of finished's reasons.
var endedKinds = map[string]string{"merged": kindMerged, "closed": "pr-closed", "done": "ticket-done"}

func eventsFile() string { return filepath.Join(filepath.Dir(paths.StateFile), "events.jsonl") }

// newDispatchID names a dispatch by when it started, to the millisecond. Two in the same
// millisecond, as one process can start, get the next one up, so no two ids are the same.
func NewDispatchID() string {
	lastID.Lock()
	defer lastID.Unlock()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if !now.After(lastID.at) {
		now = lastID.at.Add(time.Millisecond)
	}
	lastID.at = now
	return now.Format("20060102T150405.000Z")
}

var lastID struct {
	sync.Mutex
	at time.Time
}

// withEvents runs fn on the event log opened for appending, holding an exclusive lock on it: foreman's
// commands and the queue are separate processes that append at once.
func withEvents(fn func(f *os.File) error) error {
	if err := os.MkdirAll(filepath.Dir(eventsFile()), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(eventsFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return fn(f)
}

// WriteEvents appends the events in one write.
func Write(es ...Entry) error {
	if len(es) == 0 {
		return nil
	}
	var b []byte
	for _, e := range es {
		if e.At.IsZero() {
			e.At = time.Now()
		}
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		b = append(append(b, line...), '\n')
	}
	return withEvents(func(f *os.File) error {
		_, err := f.Write(b)
		return err
	})
}

// AppendLog logs e in key's current dispatch.
func Append(key string, e Entry) error {
	e.Key, e.Dispatch = key, state.Load().Dispatched[key].ID
	return Write(e)
}

// ReadMessages is what I had foreman tell key's current dispatch, oldest first.
func ReadMessages(key string) []Entry {
	id := state.Load().Dispatched[key].ID
	return readEntries(eventsFile(), func(e Entry) bool {
		return e.Key == key && e.Dispatch == id && e.Kind == KindReply
	})
}

// ReadEvents is the whole log, oldest first.
func Read() []Entry {
	return readEntries(eventsFile(), func(Entry) bool { return true })
}

func readEntries(file string, keep func(Entry) bool) []Entry {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []Entry
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var e Entry
		if len(line) > 0 && json.Unmarshal(line, &e) == nil && keep(e) {
			out = append(out, e)
		}
		if err != nil {
			return out
		}
	}
}

// reportTitle is the outcome a report's first line states.
func reportTitle(file string) string {
	b, _ := os.ReadFile(file)
	first, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(strings.TrimLeft(first, "# "))
}

// NoteReports logs each dispatch's report the first time it is seen, and again when it is rewritten.
// The queue calls it on every poll, and so does a second foreman's: the time of the report logged,
// kept in the dispatch, makes each change logged once whoever sees it first. It returns the state
// as updated.
func NoteReports(s state.State) state.State {
	seen := map[string]time.Time{}
	for key, d := range s.Dispatched {
		st, err := os.Stat(filepath.Join(state.EvidenceDir(key), "report.md"))
		if err == nil && st.ModTime().After(d.Reported) {
			seen[key] = st.ModTime()
		}
	}
	if len(seen) == 0 {
		return s
	}
	var events []Entry
	updated, err := state.Update(func(s *state.State) {
		for key, at := range seen {
			d, ok := s.Dispatched[key]
			if !ok || !at.After(d.Reported) {
				continue
			}
			kind := kindReported
			if !d.Reported.IsZero() {
				kind = kindReportRewritten
			}
			events = append(events, Entry{At: at, Key: key, Dispatch: d.ID, By: ByAgent, Kind: kind,
				Text: reportTitle(filepath.Join(state.EvidenceDir(key), "report.md"))})
			s.Change(key, func(d *state.Dispatched) { d.Reported = at })
		}
	})
	if err != nil {
		return s
	}
	slices.SortFunc(events, func(a, b Entry) int { return a.At.Compare(b.At) })
	_ = Write(events...)
	return updated
}

// NotePrs logs, once each, the PR of mine that a ticket's or task's dispatch opened: the one on the
// branch its worktree has checked out, in its repo. A review's or a fix's PR was there before it. work
// is where a dispatch's work is: the repo's checkout here, and the branch.
func NotePrs(s state.State, prs []github.Pr, work func(key string, d state.Dispatched) (repo, branch string)) state.State {
	// One closed and opened again is followed again.
	isNew := func(d state.Dispatched, p github.Pr) bool { return p.Key != d.Pr || d.PrEnded == "closed" }
	seen := map[string]github.Pr{}
	for key, d := range s.Dispatched {
		if strings.Contains(key, "#") {
			continue
		}
		repo, branch := work(key, d)
		if p, ok := PrOnBranch(prs, repo, branch); ok && isNew(d, p) {
			seen[key] = p
		}
	}
	if len(seen) == 0 {
		return s
	}
	var events []Entry
	updated, err := state.Update(func(s *state.State) {
		for key, p := range seen {
			if d, ok := s.Dispatched[key]; ok && isNew(d, p) {
				events = append(events, Entry{Key: key, Dispatch: d.ID, By: ByForeman, Kind: KindPrOpened, Text: p.Key + " " + p.URL})
				s.Change(key, func(d *state.Dispatched) { d.Pr, d.PrEnded, d.OnMain, d.Kept = p.Key, "", false, "" })
			}
		}
	})
	if err != nil {
		return s
	}
	_ = Write(events...)
	return updated
}

// noteEnded logs, once per dispatch, why key's dispatch is over: its PR merged or closed, its
// ticket done, as finished tells.
func NoteEnded(key, reason string) {
	kind := endedKinds[reason]
	if kind == "" {
		return
	}
	var event *Entry
	_, err := state.Update(func(s *state.State) {
		if d, ok := s.Dispatched[key]; ok && d.Ended != reason {
			event = &Entry{Key: key, Dispatch: d.ID, By: ByForeman, Kind: kind}
			s.Change(key, func(d *state.Dispatched) { d.Ended = reason })
		}
	})
	if err == nil && event != nil {
		_ = Write(*event)
	}
}

// prEnd asks GitHub how the PR numbered num, in the repo dir is a checkout of, stands: "MERGED"
// or "CLOSED" and when, else "OPEN".
var prEnd = func(dir, num string) (state string, at time.Time, err error) {
	out, err := shell.Run(dir, "gh", "pr", "view", num, "--json", "state,mergedAt,closedAt")
	if err != nil {
		return "", time.Time{}, err
	}
	var v struct {
		State    string
		MergedAt time.Time
		ClosedAt time.Time
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return "", time.Time{}, err
	}
	if v.State == "MERGED" {
		return v.State, v.MergedAt, nil
	}
	return v.State, v.ClosedAt, nil
}

// GoneOwnPrs are the dispatches whose own PR, logged as opened, is no longer among the open
// ones: it was merged or closed, and the log doesn't say so yet.
func GoneOwnPrs(s state.State, prs []github.Pr) map[string]state.Dispatched {
	open := map[string]bool{}
	for _, p := range prs {
		open[p.Key] = true
	}
	gone := map[string]state.Dispatched{}
	for key, d := range s.Dispatched {
		if d.Pr != "" && d.PrEnded == "" && !open[d.Pr] {
			gone[key] = d
		}
	}
	return gone
}

// NoteOwnPrsEnded logs, once each, how those PRs ended, at the time GitHub gives: a ticket's or a
// task's PR merging is what its dispatch was for, and nothing else tells foreman of it. One GitHub still has open, past the PRs foreman loads, is
// asked about again at the next load.
func NoteOwnPrsEnded(gone map[string]state.Dispatched) {
	for _, key := range slices.Sorted(maps.Keys(gone)) {
		d := gone[key]
		_, num, _ := strings.Cut(d.Pr, "#")
		st, at, err := prEnd(cmp.Or(d.Repo, d.Dir), num)
		if err != nil || (st != "MERGED" && st != "CLOSED") {
			continue
		}
		how := strings.ToLower(st)
		var event *Entry
		_, err = state.Update(func(s *state.State) {
			if now, ok := s.Dispatched[key]; ok && now.Pr == d.Pr && now.PrEnded == "" {
				event = &Entry{At: at, Key: key, Dispatch: now.ID, By: ByForeman, Kind: "pr-" + how, Text: d.Pr}
				s.Change(key, func(d *state.Dispatched) { d.PrEnded = how })
			}
		})
		if err == nil && event != nil {
			_ = Write(*event)
		}
	}
}

// PrMerged is the PR a merged event is of: the one it names, else the one a fix's key does.
func PrMerged(e Entry) string { return cmp.Or(e.Text, strings.TrimPrefix(e.Key, state.FixPrefix)) }

// AwaitingMain are the merges logged after since, of PRs of mine, that the log doesn't say have
// reached main.
func AwaitingMain(events []Entry, since time.Time) []Entry {
	type merge struct{ key, dispatch, pr string }
	reached := map[merge]bool{}
	for _, e := range events {
		if e.Kind == KindOnMain {
			reached[merge{e.Key, e.Dispatch, e.Text}] = true
		}
	}
	var out []Entry
	for _, e := range events {
		if e.Kind == kindMerged && !state.IsReview(e.Key) && e.At.After(since) && !reached[merge{e.Key, e.Dispatch, PrMerged(e)}] {
			out = append(out, e)
		}
	}
	return out
}

// NoteOnMain logs, once each, that those merges have reached main, and marks the dispatches still here
// that they are the last PR of. With none logged before, they are from before foreman looked, so each
// has the time of its merge rather than now, which would have them all done today.
func NoteOnMain(merges []Entry) {
	if len(merges) == 0 {
		return
	}
	_, _ = state.Update(func(s *state.State) {
		// Read and written under the state's lock: two blocks may load the PRs at once.
		log := Read()
		first := !slices.ContainsFunc(log, func(e Entry) bool { return e.Kind == KindOnMain })
		waiting := AwaitingMain(log, time.Time{})
		var events []Entry
		for _, m := range merges {
			if !slices.ContainsFunc(waiting, func(w Entry) bool { return w.Key == m.Key && w.Dispatch == m.Dispatch && PrMerged(w) == PrMerged(m) }) {
				continue
			}
			e := Entry{Key: m.Key, Dispatch: m.Dispatch, By: ByForeman, Kind: KindOnMain, Text: PrMerged(m)}
			if first {
				e.At = m.At
			}
			events = append(events, e)
			d, ok := s.Dispatched[m.Key]
			if ok && d.ID == m.Dispatch && (d.PrEnded == "merged" && d.Pr == PrMerged(m) || d.Ended == "merged") {
				s.Change(m.Key, func(d *state.Dispatched) { d.OnMain = true })
			}
		}
		_ = Write(events...)
	})
}

// MessageLines lists the messages, as foreman report does.
func MessageLines(entries []Entry) []string {
	if len(entries) == 0 {
		return nil
	}
	out := []string{"## Messages", ""}
	for _, e := range entries {
		line := fmt.Sprintf("- %s **%s sends**", e.At.Local().Format("15:04"), e.By)
		if e.Text != "" {
			line += ": " + strings.Join(strings.Fields(e.Text), " ")
		}
		out = append(out, line)
	}
	return out
}

// prOn is the open PR of mine on the branch checked out in dir, in the same repo.
func PrOn(prs []github.Pr, dir string) (github.Pr, bool) {
	branch, _ := git.WorktreeHead(dir)
	return PrOnBranch(prs, git.MainCheckout(dir), branch)
}

// prOnBranch is the open PR of mine on branch in the repo whose main checkout is repo.
func PrOnBranch(prs []github.Pr, repo, branch string) (github.Pr, bool) {
	if branch == "" || repo == "" {
		return github.Pr{}, false
	}
	for _, p := range prs {
		if p.Mine && p.Branch == branch && p.Checkout != "" && (filepath.Clean(p.Checkout) == repo || paths.SamePath(p.Checkout, repo)) {
			return p, true
		}
	}
	return github.Pr{}, false
}
