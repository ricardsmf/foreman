package core

// Today: the dispatches in progress, my tickets no agent is on yet, and what got done since
// yesterday, for the queue's today view and foreman today.

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"foreman/internal/config"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// A TodayRow is a line of one of today's three lists.
type TodayRow struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"` // ticket, review, fix, task
	Title string `json:"title"`
	Repo  string `json:"repo,omitempty"`
	// State is what the queue's row says of a dispatch in progress, Status a ticket's in Jira, and
	// What how a dispatch got done, At being when.
	State  string     `json:"state,omitempty"`
	Status string     `json:"status,omitempty"`
	What   string     `json:"what,omitempty"`
	At     *time.Time `json:"at,omitempty"`
	URL    string     `json:"url,omitempty"`
	// Dispatch is the dispatch's id in the event log.
	Dispatch string `json:"-"`
}

type TodayList struct {
	Since      time.Time  `json:"since"`
	InProgress []TodayRow `json:"inProgress"`
	UpNext     []TodayRow `json:"upNext"`
	Done       []TodayRow `json:"done"`
}

// sinceYesterday is the start of the day before now's.
func sinceYesterday(now time.Time) time.Time { return DaysBack(now, 2) }

// KeyKind is what a dispatch's key says it is.
func KeyKind(key string) string {
	switch {
	case reviewKey(key):
		return "review"
	case state.IsFix(key):
		return "fix"
	case state.IsTask(key):
		return "task"
	}
	return "ticket"
}

// keyURL is the ticket a dispatch's key names, "" for a PR's or a task's.
func keyURL(key string) string {
	if strings.Contains(key, "#") || state.IsTask(key) {
		return ""
	}
	return config.Site + "/browse/" + key
}

// inProgress are the dispatches with something still going on: an open session, or a report or
// a question that waits on me. One whose PR merged, or that is over, is done whatever it shows.
func inProgress(s state.State, items []QueueItem) []TodayRow {
	rows := []TodayRow{}
	for _, it := range items {
		d, ok := s.Dispatched[it.Key]
		if it.Kind != AgentItem || !ok || it.Group == Closed || d.Ended != "" || d.PrEnded == "merged" {
			continue
		}
		_, what := ItemLabel(it)
		rows = append(rows, TodayRow{Key: it.Key, Kind: KeyKind(it.Key), Title: it.Title, Repo: it.Repo,
			State: ansi.Strip(what), URL: keyURL(it.Key), Dispatch: d.ID})
	}
	return rows
}

// notNext is in the status of a ticket whose work is past starting, or can't start: Blocked, In
// Review, Testing, In Staging.
var notNext = []string{"blocked", "review", "testing", "staging"}

// upNext are my open tickets no agent was dispatched on, in the board's order.
func upNext(s state.State, issues []jira.Issue) []TodayRow {
	rows := []TodayRow{}
	for _, i := range issues {
		_, dispatched := s.Dispatched[i.Key]
		status := strings.ToLower(i.Status)
		if !i.Mine || dispatched || i.Category == "Done" || slices.ContainsFunc(notNext, func(w string) bool { return strings.Contains(status, w) }) {
			continue
		}
		rows = append(rows, TodayRow{Key: i.Key, Kind: "ticket", Title: i.Summary, Status: i.Status, URL: keyURL(i.Key)})
	}
	return rows
}

// doneSince are the dispatches the log says got done since since, newest first: a ticket done,
// a PR of mine merged. One dispatch is one row, whatever of the two happened to it. A review's
// PR merging is someone else's work done.
func doneSince(s state.State, events []LogEntry, since time.Time) []TodayRow {
	type run struct{ key, dispatch string }
	started := map[run]LogEntry{}
	prURL := map[string]string{}
	rows := map[run]*TodayRow{}
	for _, e := range events {
		r := run{e.Key, e.Dispatch}
		what := ""
		switch e.Kind {
		case KindDispatched:
			started[r] = e
		case KindPrOpened:
			pr, url, _ := strings.Cut(e.Text, " ")
			prURL[pr] = url
		case "ticket-done":
			what = "ticket done"
		case "pr-merged":
			if !reviewKey(e.Key) {
				what = cmp.Or(e.Text, strings.TrimPrefix(e.Key, state.FixPrefix)) + " merged"
			}
		}
		if what == "" || e.At.Before(since) {
			continue
		}
		row := rows[r]
		if row == nil {
			row = &TodayRow{Key: e.Key, Kind: KeyKind(e.Key), URL: keyURL(e.Key), Dispatch: e.Dispatch}
			rows[r] = row
		}
		if row.What != "" {
			what = row.What + ", " + what
		}
		row.What = what
		if at := e.At; row.At == nil || at.After(*row.At) {
			row.At = &at
		}
		if row.URL == "" {
			row.URL = prURL[e.Text]
		}
	}
	out := []TodayRow{}
	for r, row := range rows {
		d := s.Dispatched[r.key]
		if d.ID != r.dispatch {
			d = state.Dispatched{}
		}
		e := started[r]
		row.Title = cmp.Or(e.Title, d.Title)
		row.Repo = git.RepoOf(r.key, cmp.Or(e.Dir, d.Dir))
		if e.Repo != "" {
			row.Repo = filepath.Base(e.Repo)
		}
		out = append(out, *row)
	}
	slices.SortFunc(out, func(a, b TodayRow) int { return cmp.Or(b.At.Compare(*a.At), strings.Compare(a.Key, b.Key)) })
	return out
}

// TodayOf is today's three lists, from the state, the queue's items, the board's tickets and
// the event log.
func TodayOf(s state.State, items []QueueItem, issues []jira.Issue, events []LogEntry, now time.Time) TodayList {
	since := sinceYesterday(now)
	return TodayList{since, inProgress(s, items), upNext(s, issues), doneSince(s, events, since)}
}

// TodayHead counts the three lists in a line.
func TodayHead(t TodayList) string {
	return fmt.Sprintf("%d in progress · %d up next · %d done since yesterday", len(t.InProgress), len(t.UpNext), len(t.Done))
}

// Timeline lists what the log has of one dispatch, oldest first, for a row's detail.
func Timeline(events []LogEntry, key, dispatch string) []string {
	out := []string{"## Timeline", ""}
	for _, e := range events {
		if e.Key != key || e.Dispatch != dispatch {
			continue
		}
		line := "- `" + e.At.Local().Format("2 Jan 15:04") + "` **" + e.Kind + "**"
		if e.By != "" {
			line += " by " + e.By
		}
		if text := shell.FirstLine(cmp.Or(e.Text, e.Title)); text != "" {
			line += ": " + text
		}
		out = append(out, line)
	}
	if len(out) == 2 {
		return nil
	}
	return out
}
