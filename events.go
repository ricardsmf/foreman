package main

// The event log: one line per thing that happened in a dispatch, from its start to its cleanup,
// beside the state file. Nothing removes it, so a cleanup or the key's next dispatch keeps what
// happened before.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// A logEntry is one line of the event log. Dispatch tells apart the runs of one key: a key is
// dispatched again with --again or after a cleanup. A dispatch from before the log has none.
type logEntry struct {
	At       time.Time `json:"at"`
	Key      string    `json:"key,omitempty"`
	Dispatch string    `json:"dispatch,omitempty"`
	By       string    `json:"by"`   // agent, orchestrator, me, foreman
	Kind     string    `json:"kind"` // see the kinds below
	Text     string    `json:"text,omitempty"`
	// What a dispatched event records of the dispatch.
	Title       string `json:"title,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Dir         string `json:"dir,omitempty"`
	Repo        string `json:"repo,omitempty"`
	StartedFrom string `json:"startedFrom,omitempty"`
}

// byForeman is foreman itself, noting what it saw: a report, a PR, a ticket, a worktree gone.
const byForeman = "foreman"

const (
	byAgent        = "agent"
	byOrchestrator = "orchestrator"
	byMe           = "me"
	// roleEnv tells foreman, in the orchestrator's commands, who is acting.
	roleEnv = "FOREMAN_ROLE"
)

func role() string {
	if os.Getenv(roleEnv) == byOrchestrator {
		return byOrchestrator
	}
	return byMe
}

// The kinds of the events that aren't questions and what answers them.
const (
	kindDispatched      = "dispatched"
	kindReported        = "reported"
	kindReportRewritten = "report-rewritten"
	kindPrOpened        = "pr-opened"
	kindCleanedUp       = "cleaned-up"
)

// questionKinds are the entries the queue's Questions section lists. question, decision, answer,
// confirm, aside and expired are foreman ask's, which agents no longer have: its entries still show.
var questionKinds = []string{"question", "decision", "answer", "confirm", "aside", "reply", "expired", "review"}

// endedKinds name the event for each of finished's reasons.
var endedKinds = map[string]string{"merged": "pr-merged", "closed": "pr-closed", "done": "ticket-done"}

func eventsFile() string { return filepath.Join(filepath.Dir(stateFile), "events.jsonl") }

// newDispatchID names a dispatch by when it started, to the millisecond.
func newDispatchID() string { return time.Now().UTC().Format("20060102T150405.000Z") }

// withEvents runs fn on the event log opened for appending, holding an exclusive lock on it: foreman's
// commands, the queue and foreman watch are separate processes that append at once.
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

// writeEvents appends the events in one write.
func writeEvents(es ...logEntry) error {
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

// appendLog logs e in key's current dispatch.
func appendLog(key string, e logEntry) error {
	e.Key, e.Dispatch = key, loadState().Dispatched[key].ID
	return writeEvents(e)
}

// readLog is the questions and answers of key's current dispatch, oldest first: those logged, after
// those a dispatch from before the log kept in its evidence.
func readLog(key string) []logEntry {
	id := loadState().Dispatched[key].ID
	var out []logEntry
	if id == "" {
		out = readEntries(legacyLogFile(key), func(logEntry) bool { return true })
	}
	return append(out, readEntries(eventsFile(), func(e logEntry) bool {
		return e.Key == key && e.Dispatch == id && slices.Contains(questionKinds, e.Kind)
	})...)
}

// readEvents is the whole log, oldest first.
func readEvents() []logEntry {
	return readEntries(eventsFile(), func(logEntry) bool { return true })
}

func readEntries(file string, keep func(logEntry) bool) []logEntry {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []logEntry
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var e logEntry
		if len(line) > 0 && json.Unmarshal(line, &e) == nil && keep(e) {
			out = append(out, e)
		}
		if err != nil {
			return out
		}
	}
}

// legacyLogFile is where a dispatch from before the log kept its questions, in its evidence.
func legacyLogFile(key string) string { return filepath.Join(evidenceDir(key), "questions.jsonl") }

// keepLegacyLog moves key's questions.jsonl into the log, as its dispatch id's, before its evidence
// goes. Under the log's lock, so two processes don't both move it.
func keepLegacyLog(key, id string) error {
	return withEvents(func(f *os.File) error {
		entries := readEntries(legacyLogFile(key), func(logEntry) bool { return true })
		var b []byte
		for _, e := range entries {
			e.Key, e.Dispatch = key, id
			line, _ := json.Marshal(e)
			b = append(append(b, line...), '\n')
		}
		if _, err := f.Write(b); err != nil {
			return err
		}
		if err := os.Remove(legacyLogFile(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}

// reportTitle is the outcome a report's first line states.
func reportTitle(file string) string {
	b, _ := os.ReadFile(file)
	first, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(strings.TrimLeft(first, "# "))
}

// noteReports logs each dispatch's report the first time it is seen, and again when it is rewritten.
// The queue and foreman watch both call it on every poll: the time of the report logged, kept in the
// dispatch, makes each change logged once whoever sees it first. It returns the state as updated.
func noteReports(s State) State {
	seen := map[string]time.Time{}
	for key, d := range s.Dispatched {
		st, err := os.Stat(filepath.Join(evidenceDir(key), "report.md"))
		if err == nil && st.ModTime().After(d.Reported) {
			seen[key] = st.ModTime()
		}
	}
	if len(seen) == 0 {
		return s
	}
	var events []logEntry
	updated, err := updateState(func(s *State) {
		for key, at := range seen {
			d, ok := s.Dispatched[key]
			if !ok || !at.After(d.Reported) {
				continue
			}
			kind := kindReported
			if !d.Reported.IsZero() {
				kind = kindReportRewritten
			}
			events = append(events, logEntry{At: at, Key: key, Dispatch: d.ID, By: byAgent, Kind: kind,
				Text: reportTitle(filepath.Join(evidenceDir(key), "report.md"))})
			s.change(key, func(d *Dispatched) { d.Reported = at })
		}
	})
	if err != nil {
		return s
	}
	slices.SortFunc(events, func(a, b logEntry) int { return a.At.Compare(b.At) })
	_ = writeEvents(events...)
	return updated
}

// notePrs logs, once each, the PR of mine that a ticket's or task's dispatch opened: the one on the
// branch its worktree has checked out, in its repo. A review's or a fix's PR was there before it.
// link links each to the dispatch's card, moved to in review: it runs the plannotator CLI, so the
// queue calls it off its update loop. nil when no PR is new.
func notePrs(s State, prs []Pr) (updated State, link func()) {
	seen := map[string]Pr{}
	for key, d := range s.Dispatched {
		if strings.Contains(key, "#") {
			continue
		}
		if p, ok := prOn(prs, d.Dir); ok && p.Key != d.Pr {
			seen[key] = p
		}
	}
	if len(seen) == 0 {
		return s, nil
	}
	var events []logEntry
	opened := map[string]Dispatched{}
	updated, err := updateState(func(s *State) {
		for key, p := range seen {
			if d, ok := s.Dispatched[key]; ok && d.Pr != p.Key {
				events = append(events, logEntry{Key: key, Dispatch: d.ID, By: byForeman, Kind: kindPrOpened, Text: p.Key + " " + p.URL})
				s.change(key, func(d *Dispatched) { d.Pr, d.PrEnded = p.Key, "" })
				opened[key] = d
			}
		}
	})
	if err != nil {
		return s, nil
	}
	_ = writeEvents(events...)
	if len(opened) == 0 {
		return updated, nil
	}
	return updated, func() {
		for key, d := range opened {
			cardOp(d, "link", "--pr", seen[key].URL)
			cardOp(d, "move", "in_review")
		}
	}
}

// noteEnded logs, once per dispatch, why key's dispatch is over: its PR merged or closed, its
// ticket done, as finished tells; and ships or drops its card.
func noteEnded(key, reason string) {
	kind := endedKinds[reason]
	if kind == "" {
		return
	}
	var event *logEntry
	var was Dispatched
	_, err := updateState(func(s *State) {
		if d, ok := s.Dispatched[key]; ok && d.Ended != reason {
			event, was = &logEntry{Key: key, Dispatch: d.ID, By: byForeman, Kind: kind}, d
			s.change(key, func(d *Dispatched) { d.Ended = reason })
		}
	})
	if err == nil && event != nil {
		_ = writeEvents(*event)
		endCard(was, reason)
	}
}

// prEnd asks GitHub how the PR numbered num, in the repo dir is a checkout of, stands: "MERGED"
// or "CLOSED" and when, else "OPEN".
var prEnd = func(dir, num string) (state string, at time.Time, err error) {
	out, err := sh(dir, "gh", "pr", "view", num, "--json", "state,mergedAt,closedAt")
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

// goneOwnPrs are the dispatches whose own PR, logged as opened, is no longer among the open
// ones: it was merged or closed, and the log doesn't say so yet.
func goneOwnPrs(s State, prs []Pr) map[string]Dispatched {
	open := map[string]bool{}
	for _, p := range prs {
		open[p.Key] = true
	}
	gone := map[string]Dispatched{}
	for key, d := range s.Dispatched {
		if d.Pr != "" && d.PrEnded == "" && !open[d.Pr] {
			gone[key] = d
		}
	}
	return gone
}

// noteOwnPrsEnded logs, once each, how those PRs ended, at the time GitHub gives, and ships or
// drops the dispatch's card: a ticket's or a task's PR merging is what its dispatch was for, and
// nothing else tells foreman of it. One GitHub still has open, past the PRs foreman loads, is
// asked about again at the next load.
func noteOwnPrsEnded(gone map[string]Dispatched) {
	for _, key := range slices.Sorted(maps.Keys(gone)) {
		d := gone[key]
		_, num, _ := strings.Cut(d.Pr, "#")
		state, at, err := prEnd(d.Dir, num)
		if err != nil || (state != "MERGED" && state != "CLOSED") {
			continue
		}
		how := strings.ToLower(state)
		var event *logEntry
		var was Dispatched
		_, err = updateState(func(s *State) {
			if now, ok := s.Dispatched[key]; ok && now.Pr == d.Pr && now.PrEnded == "" {
				event, was = &logEntry{At: at, Key: key, Dispatch: now.ID, By: byForeman, Kind: "pr-" + how, Text: d.Pr}, now
				s.change(key, func(d *Dispatched) { d.PrEnded = how })
			}
		})
		if err == nil && event != nil {
			_ = writeEvents(*event)
			endCard(was, how)
		}
	}
}

// logLines renders the log for the queue's detail pane.
func logLines(entries []logEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	verbs := map[string]string{"question": "asks", "decision": "asks, and goes on", "answer": "answers", "confirm": "confirms", "reply": "sends", "expired": "gave up", "aside": "sets the question aside", "review": "sends"}
	out := []string{"## Questions", ""}
	for _, e := range entries {
		line := fmt.Sprintf("- %s **%s %s**", e.At.Local().Format("15:04"), e.By, verbs[e.Kind])
		if e.Text != "" {
			line += ": " + strings.Join(strings.Fields(e.Text), " ")
		}
		out = append(out, line)
	}
	return out
}
