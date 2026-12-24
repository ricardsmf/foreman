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
	"foreman/internal/config"
	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
)

// upkeepSays starts a line of stderr that says what the upkeep did: the block shows it.
const upkeepSays = "upkeep: "

// keepAgents logs the reports written since the last read, records the session of an agent found
// by its label, forgets the marks of prompts since answered, and keeps the glance the agents' status
// lines read.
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
	items := queue.Items(s, sessions, prs)
	if passed := queue.PassedStops(s, items); len(passed) > 0 {
		_, _ = state.Update(func(s *state.State) {
			for _, k := range passed {
				delete(s.Dismissed, k)
			}
		})
	}
	keepGlance(queue.GlanceOf(items, prs), time.Now())
}

// keepPrs logs the PRs that opened and ended, forgets the marks of what can't show again, and
// removes the worktrees of the PRs that ended, those nothing can be lost from.
func keepPrs(prs []github.Pr, says io.Writer) {
	if b, err := json.Marshal(prs); err == nil {
		_ = state.ReplaceFile(prsFile(), b)
	}
	s := eventlog.NotePrs(state.Load(), prs, func(key string, d state.Dispatched) (string, string) {
		repo, branch, _ := place.Of(d).Work(key, d)
		return repo, branch
	})
	if stale := queue.StaleDismissals(s, prs); len(stale) > 0 {
		s, _ = state.Update(func(s *state.State) {
			for _, k := range stale {
				delete(s.Dismissed, k)
			}
		})
	}
	eventlog.NoteOwnPrsEnded(eventlog.GoneOwnPrs(s, prs))
	keepOnMain(time.Now())
	said := keepCI(prs)
	if cleaned := cleanup.Auto(prs); cleaned != "" {
		said = append(said, cleaned)
	}
	if len(said) > 0 {
		fmt.Fprintln(says, upkeepSays+strings.Join(said, ". "))
	}
}

// ciTries is how often foreman sends a PR's failed CI back to its agent by itself before it waits on me.
const ciTries = 2

// keepCI sends the failed CI of a PR back to the ticket's agent that was told to open it, once a commit,
// and returns what it told whom. Only in a repo whose agents may open PRs, and only to one whose pane
// says it is at rest: a closed one I put away, what it asks comes first, and a pane that says nothing
// may be a shell.
func keepCI(prs []github.Pr) []string {
	s := state.Load()
	failed := map[string]github.Pr{} // by dispatch
	for key, d := range s.Dispatched {
		n := slices.IndexFunc(prs, func(p github.Pr) bool { return p.Mine && p.Key == d.Pr })
		if n < 0 || !d.OpensPr || !state.IsTicket(key) || !config.OpensDraftPrs(git.RepoOf(key, d.Dir)) {
			continue
		}
		switch p := prs[n]; {
		case p.CI == "passed" && d.CIAsks > 0:
			_, _ = state.Update(func(s *state.State) { s.Change(key, func(d *state.Dispatched) { d.CIAsks = 0 }) })
		case p.CI == "failed" && p.Head != d.CIAsked && d.CIAsks < ciTries && dispatch.PublishesFix(p.Mine, p.Branch):
			failed[key] = p
		}
	}
	if len(failed) == 0 {
		return nil
	}
	s, items, err := itemsWith(prs)
	if err != nil {
		return nil
	}
	var said []string
	for _, key := range slices.Sorted(maps.Keys(failed)) {
		p := failed[key]
		agent, ok := dispatch.BranchAgent(s, items, p)
		// With commits the PR lacks, it is past what failed.
		if !ok || agent.Key != key || agent.InPr != p.Key || agent.Next.Do != queue.StepCI || agent.Agent != "idle" && agent.Agent != "done" {
			continue
		}
		// Two blocks load the PRs at once: the first to record the commit tells it.
		mine := false
		_, err := state.Update(func(s *state.State) {
			s.Change(key, func(d *state.Dispatched) {
				if mine = d.CIAsked != p.Head; mine {
					d.CIAsked = p.Head
					d.CIAsks++
				}
			})
		})
		if err != nil || !mine {
			continue
		}
		// The try still counts: a send that fails may have arrived.
		if _, err := dispatch.ReturnCI(s, agent, p); err != nil {
			_, _ = state.Update(func(s *state.State) { s.Change(key, func(d *state.Dispatched) { d.CIAsked = "" }) })
			continue
		}
		said = append(said, fmt.Sprintf("Sent #%d's failed CI back to %s", p.Number, key))
	}
	return said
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
