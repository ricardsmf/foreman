package cli

// What the reads of the queue block do besides, with --upkeep: note in the event log what the
// queue shows for the first time, and clear away what is over. foreman runs no process of its own
// for it, so it happens while a block is open.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	keepGlance(queue.GlanceOf(queue.Items(s, sessions, prs), prs, 0), time.Now())
}

// keepPrs logs the PRs that opened and ended, forgets the marks of what can't show again, and
// removes the worktrees of the PRs that ended, those nothing can be lost from.
func keepPrs(prs []github.Pr, says io.Writer) {
	if b, err := json.Marshal(prs); err == nil {
		_ = replaceFile(prsFile(), b)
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
	if said := cleanup.Auto(prs); said != "" {
		fmt.Fprintln(says, upkeepSays+said)
	}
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
		same := slices.Equal(old.Needs, g.Needs) && slices.Equal(old.Review, g.Review) && len(old.Prs) == len(g.Prs)
		for k, p := range g.Prs {
			same = same && old.Prs[k] == p
		}
		if same {
			return
		}
	}
	g.At = now
	if b, err := json.Marshal(g); err == nil {
		_ = replaceFile(queue.GlanceFile(), b)
	}
}

// replaceFile writes the file whole: a reader sees the old one or the new one.
func replaceFile(file string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
