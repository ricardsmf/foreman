package today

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
	"foreman/internal/eventlog"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/queue"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/stats"
)

// A TodayRow is a line of one of today's three lists.
type Row struct {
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
	Dispatch string `json:"dispatch,omitempty"`
}

type List struct {
	Since      time.Time `json:"since"`
	InProgress []Row     `json:"inProgress"`
	UpNext     []Row     `json:"upNext"`
	Done       []Row     `json:"done"`
}

// sinceYesterday is the start of the day before now's.
func sinceYesterday(now time.Time) time.Time { return stats.DaysBack(now, 2) }

// KeyKind is what a dispatch's key says it is.
func KeyKind(key string) string {
	switch {
	case state.IsReview(key):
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
// a question that waits on me. One whose change is over is done whatever it
// shows, but for a ticket whose PR was closed without merging: that is still to do.
func inProgress(s state.State, items []queue.Item) []Row {
	rows := []Row{}
	for _, it := range items {
		d, ok := s.Dispatched[it.Key]
		if it.Kind != queue.AgentItem || !ok || it.Group == queue.Closed || it.Stage.Over() && (d.PrEnded != "closed" || d.Ended != "") {
			continue
		}
		_, what := queue.ItemLabel(it)
		rows = append(rows, Row{Key: it.Key, Kind: KeyKind(it.Key), Title: it.Title, Repo: it.Repo,
			State: ansi.Strip(what), URL: keyURL(it.Key), Dispatch: d.ID})
	}
	return rows
}

// notNext is in the status of a ticket whose work is past starting, or can't start: Blocked, In
// Review, Testing, In Staging.
var notNext = []string{"blocked", "review", "testing", "staging"}

// upNext are my open tickets no agent was dispatched on, in the board's order.
func upNext(s state.State, issues []jira.Issue) []Row {
	rows := []Row{}
	for _, i := range issues {
		_, dispatched := s.Dispatched[i.Key]
		status := strings.ToLower(i.Status)
		if !i.Mine || dispatched || i.Category == "Done" || slices.ContainsFunc(notNext, func(w string) bool { return strings.Contains(status, w) }) {
			continue
		}
		rows = append(rows, Row{Key: i.Key, Kind: "ticket", Title: i.Summary, Status: i.Status, URL: keyURL(i.Key)})
	}
	return rows
}

// doneSince are the dispatches the log says got done since since, newest first: a ticket done,
// a PR of mine merged, that merge on main. One dispatch is one row, whatever of those happened to it. A review's
// PR merging is someone else's work done.
func doneSince(s state.State, events []eventlog.Entry, since time.Time) []Row {
	type run struct{ key, dispatch string }
	started := map[run]eventlog.Entry{}
	prURL := map[string]string{}
	rows := map[run]*Row{}
	for _, e := range events {
		r := run{e.Key, e.Dispatch}
		what := ""
		switch e.Kind {
		case eventlog.KindDispatched:
			started[r] = e
		case eventlog.KindPrOpened:
			pr, url, _ := strings.Cut(e.Text, " ")
			prURL[pr] = url
		case "ticket-done":
			what = "ticket done"
		case "pr-merged":
			if !state.IsReview(e.Key) {
				what = eventlog.PrMerged(e) + " merged"
			}
		case eventlog.KindOnMain:
			if what = queue.OnMain.String(); rows[r] == nil {
				what = e.Text + " " + what
			}
		}
		if what == "" || e.At.Before(since) {
			continue
		}
		row := rows[r]
		if row == nil {
			row = &Row{Key: e.Key, Kind: KeyKind(e.Key), URL: keyURL(e.Key), Dispatch: e.Dispatch}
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
	out := []Row{}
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
	slices.SortFunc(out, func(a, b Row) int { return cmp.Or(b.At.Compare(*a.At), strings.Compare(a.Key, b.Key)) })
	return out
}

// TodayOf is today's three lists, from the state, the queue's items, the board's tickets and
// the event log.
func Of(s state.State, items []queue.Item, issues []jira.Issue, events []eventlog.Entry, now time.Time) List {
	since := sinceYesterday(now)
	return List{since, inProgress(s, items), upNext(s, issues), doneSince(s, events, since)}
}

// TodayHead counts the three lists in a line.
func Head(t List) string {
	return fmt.Sprintf("%d in progress · %d up next · %d done since yesterday", len(t.InProgress), len(t.UpNext), len(t.Done))
}

// Timeline lists what the log has of one dispatch, oldest first, for a row's detail.
func Timeline(events []eventlog.Entry, key, dispatch string) []string {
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
