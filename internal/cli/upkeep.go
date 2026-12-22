package cli

// What the reads of the queue block do besides, with --upkeep: note in the event log what the
// queue shows for the first time, and clear away what is over. foreman runs no process of its own
// for it, so it happens while a block is open.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"foreman/internal/cleanup"
	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
)

// upkeepSays starts a line of stderr that says what the upkeep did: the block shows it.
const upkeepSays = "upkeep: "

// keepAgents logs the reports written since the last read, records the session of an agent found
// by its label, and keeps the glance the agents' status lines read.
func keepAgents(sessions []rex.Session) {
	s := eventlog.NoteReports(state.Load())
	if fixes := queue.SessionFixes(s, sessions); len(fixes) > 0 {
		s, _ = state.Update(func(s *state.State) {
			for k, id := range fixes {
				s.Change(k, func(d *state.Dispatched) { d.Session = id })
			}
		})
	}
	prs := lastPrs()
	keepGlance(queue.GlanceOf(queue.Items(s, sessions, prs), prs), time.Now())
}

// keepPrs logs the PRs that opened and ended, forgets the marks of what can't show again, and
// removes the worktrees of the PRs that ended, those nothing can be lost from.
func keepPrs(prs []github.Pr, says io.Writer) {
	if b, err := json.Marshal(prs); err == nil {
		_ = state.ReplaceFile(prsFile(), b)
	}
	s := eventlog.NotePrs(state.Load(), prs)
	if stale := queue.StaleDismissals(s, prs); len(stale) > 0 {
		s, _ = state.Update(func(s *state.State) {
			for _, k := range stale {
				delete(s.Dismissed, k)
			}
		})
	}
	eventlog.NoteOwnPrsEnded(eventlog.GoneOwnPrs(s, prs))
	keepOnMain(time.Now())
	if said := cleanup.Auto(prs); said != "" {
		fmt.Fprintln(says, upkeepSays+said)
	}
}

// mainFor is how long after its merge a PR is still looked for on main.
const mainFor = 30 * 24 * time.Hour

// onMain is github.OnMain, replaced in tests.
var onMain = github.OnMain

// keepOnMain logs the merged PRs that have reached main. What GitHub can't say now it is asked again
// at the next load.
func keepOnMain(now time.Time) {
	merges := eventlog.AwaitingMain(eventlog.Read(), now.Add(-mainFor))
	if len(merges) == 0 {
		return
	}
	var keys []string
	for _, m := range merges {
		keys = append(keys, eventlog.PrMerged(m))
	}
	on, _ := onMain(keys)
	eventlog.NoteOnMain(slices.DeleteFunc(merges, func(m eventlog.Entry) bool { return !on[eventlog.PrMerged(m)] }))
}

// keepTickets logs the dispatched tickets that are Done, and drops from the queue the closed agents
// whose work is over. Jira has just answered with issues.
func keepTickets(ctx context.Context, jc *jira.Jira, issues []jira.Issue, says io.Writer) {
	listed := map[string]string{}
	for _, i := range issues {
		listed[i.Key] = i.Category
	}
	cleanup.NoteTicketsDone(ctx, jc, listed)
	if keys := cleanup.DropFinished(ctx, jc); len(keys) > 0 {
		fmt.Fprintln(says, upkeepSays+"Dropped "+strings.Join(keys, ", ")+" from the queue: done, merged or closed. ^x cleans up the worktrees")
	}
}

// prsFile keeps the PRs as last loaded, for the glance: the agents are read far more often.
func prsFile() string { return filepath.Join(filepath.Dir(paths.StateFile), "prs.json") }

func lastPrs() []github.Pr {
	var prs []github.Pr
	if b, err := os.ReadFile(prsFile()); err == nil {
		_ = json.Unmarshal(b, &prs)
	}
	return prs
}

// keepGlance writes the glance when it says something new or the one there is about to go stale.
func keepGlance(g queue.Glance, now time.Time) {
	if old := ReadGlance(); old != nil && now.Sub(old.At) < queue.GlanceKept/4 {
		same := slices.Equal(old.Needs, g.Needs) && slices.Equal(old.Review, g.Review) && len(old.Prs) == len(g.Prs) && maps.Equal(old.Stages, g.Stages)
		for k, p := range g.Prs {
			same = same && old.Prs[k] == p
		}
		if same {
			return
		}
	}
	g.At = now
	if b, err := json.Marshal(g); err == nil {
		_ = state.ReplaceFile(queue.GlanceFile(), b)
	}
}
