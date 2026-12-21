package ui

// The queue's two other views, which tab turns to: today, and the stats.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/eventlog"
	"foreman/internal/jira"
	"foreman/internal/platform"
	"foreman/internal/queue"
	"foreman/internal/stats"
	"foreman/internal/today"
	"foreman/internal/tui"
)

type queueTab int

const (
	listTab queueTab = iota
	todayTab
	statsTab
)

type (
	// queueTicketsMsg carries the board's tickets to the queue, for today's up next.
	queueTicketsMsg struct{ issues []jira.Issue }
	queueStatsMsg   struct{ report stats.Report }
)

// statPeriods are the days the stats view counts, which ←→ turn through, and statsRefresh how
// often it counts again while it shows.
var statPeriods = []int{1, 7, 30}

const statsRefresh = time.Minute

// showTab turns the queue to a view, loading what it shows.
func (q *Queue) showTab(t queueTab) tea.Cmd {
	q.tab, q.scroll = t, 0
	switch t {
	case todayTab:
		q.loadToday()
	case statsTab:
		return q.loadStats()
	}
	return nil
}

func (q *Queue) loadToday() {
	q.events = eventlog.Read()
	q.today = today.Of(q.State, q.all, q.issues, q.events, time.Now())
}

// loadStats counts the stats off the screen's thread: it reads every conversation of the period.
func (q *Queue) loadStats() tea.Cmd {
	if q.statsLoading {
		return nil
	}
	q.statsLoading, q.statsRead = true, time.Now()
	s, days, by := q.State, max(1, q.statsDays), cmp.Or(q.statsBy, stats.ByTicket)
	return func() tea.Msg { return queueStatsMsg{stats.Of(s, eventlog.Read(), days, by, time.Now())} }
}

// A todayPick is a row of the today view: one of the three lists', and which list.
type todayPick struct {
	section int
	row     today.Row
}

var todaySections = []string{"progress", "up next", "done"}

func (q *Queue) todayRows() []todayPick {
	var out []todayPick
	for n, rows := range [][]today.Row{q.today.InProgress, q.today.UpNext, q.today.Done} {
		for _, r := range rows {
			out = append(out, todayPick{n, r})
		}
	}
	return out
}

// agent is the dispatched agent's item with the key.
func (q *Queue) agent(key string) (queue.Item, bool) {
	n := slices.IndexFunc(q.all, func(it queue.Item) bool { return it.Kind == queue.AgentItem && it.Key == key })
	if n < 0 {
		return queue.Item{}, false
	}
	return q.all[n], true
}

// tabInput takes a key on the today or the stats view. handled is false for the keys every view
// has, which the queue's own input takes; the rest of the queue's keys act on a row of its
// list, which isn't showing.
func (q *Queue) tabInput(msg tea.KeyPressMsg) (cmd tea.Cmd, handled bool) {
	key := msg.String()
	switch key {
	case "ctrl+c", "q", "ctrl+u", "ctrl+d", "space", "?", "tab":
		return nil, false
	}
	if q.tab == statsTab {
		return q.statsInput(key), true
	}
	return q.todayInput(key), true
}

func (q *Queue) todayInput(key string) tea.Cmd {
	rows := q.todayRows()
	switch key {
	case "up", "k", "ctrl+p":
		q.todayCursor, q.scroll = q.todayCursor-1, 0
	case "down", "j", "ctrl+n":
		q.todayCursor, q.scroll = q.todayCursor+1, 0
	case "ctrl+r":
		return tea.Batch(pollQueue, q.loadPrs())
	case "enter", "s", "o", "O":
		if q.todayCursor < 0 || q.todayCursor >= len(rows) {
			return nil
		}
		p := rows[q.todayCursor]
		if key == "enter" || key == "s" {
			switch p.section {
			case 0:
				if it, ok := q.agent(p.row.Key); ok {
					return q.open(it)
				}
			case 1:
				return func() tea.Msg { return openFormMsg{key: p.row.Key} }
			}
		}
		if p.row.URL == "" {
			q.say(p.row.Key+" has no ticket or PR to open", tui.Overlay)
			return nil
		}
		if key == "O" {
			platform.OpenURL(p.row.URL)
			return nil
		}
		return q.browse(p.row.URL)
	}
	q.todayCursor = max(0, min(q.todayCursor, len(rows)-1))
	return nil
}

func (q *Queue) statsInput(key string) tea.Cmd {
	at := max(0, slices.Index(statPeriods, max(1, q.statsDays)))
	switch key {
	case "up", "k", "ctrl+p":
		q.statsCursor, q.scroll = q.statsCursor-1, 0
	case "down", "j", "ctrl+n":
		q.statsCursor, q.scroll = q.statsCursor+1, 0
	case "left", "h":
		q.statsDays, q.statsCursor = statPeriods[max(0, at-1)], 0
		return q.loadStats()
	case "right", "l":
		q.statsDays, q.statsCursor = statPeriods[min(len(statPeriods)-1, at+1)], 0
		return q.loadStats()
	case "g":
		q.statsBy, q.statsCursor = stats.ByRepo, 0
		if q.stats.By == stats.ByRepo {
			q.statsBy = stats.ByTicket
		}
		return q.loadStats()
	case "ctrl+r":
		return q.loadStats()
	}
	q.statsCursor = max(0, min(q.statsCursor, len(q.stats.Rows)-1))
	return nil
}

// tabLayout splits the h lines under head lines of heading between a list of total lines and
// the detail of the row picked, as the queue's own list does.
func tabLayout(h, head, total int) (listRows, detailRows int) {
	listRows = max(3, min(total, (h-head-1)*50/100))
	return listRows, h - head - listRows - 1
}

func (q *Queue) renderToday(width, h int) []string {
	dot := tui.Fg(tui.Surface, " · ")
	t := q.today
	head := tui.Bold("Today") + "  " + tui.Fg(tui.Overlay, time.Now().Format("Mon 2 Jan")) + dot +
		tui.Fg(tui.Subtext, fmt.Sprintf("%d in progress", len(t.InProgress))) + dot +
		tui.Fg(tui.Subtext, fmt.Sprintf("%d up next", len(t.UpNext))) + dot +
		tui.Fg(tui.Subtext, fmt.Sprintf("%d done since yesterday", len(t.Done)))
	out := []string{head, ""}
	rows := q.todayRows()
	q.todayCursor = max(0, min(q.todayCursor, len(rows)-1))
	sections := 0
	for n, r := range rows {
		if n == 0 || rows[n-1].section != r.section {
			sections++
		}
	}
	listRows, detailRows := tabLayout(h, len(out), len(rows)+sections*2)
	if len(rows) == 0 {
		out = append(out, tui.Tall([]string{tui.Fg(tui.Overlay, "  nothing in progress, up next or done since yesterday")}, listRows)...)
	} else {
		keyW := 8
		for _, r := range rows {
			keyW = max(keyW, len(r.row.Key))
		}
		keyW = min(18, keyW)
		entries := make([]tui.ListEntry, len(rows))
		for n, r := range rows {
			sel := n == q.todayCursor
			mark, what := q.todayLabel(r)
			right := tui.Cut(what, max(16, width/3))
			if r.row.At != nil {
				right += "  " + tui.Fg(tui.Overlay, fmt.Sprintf("%3s", age(*r.row.At)))
			}
			right += "  " + tui.Fg(tui.Overlay, tui.Fit(r.row.Key, keyW))
			title := tui.DisplayTitle(r.row.Title)
			text := tui.Fg(tui.Subtext, title)
			if sel {
				text = tui.Bold(tui.Fg(tui.Text, title))
			}
			entries[n] = tui.ListEntry{Group: todaySections[r.section], Tone: tui.Text, Lines: []string{tui.Row(sel, mark, text, right, width)}}
		}
		out = append(out, tui.GroupedList(entries, q.todayCursor, &q.todayTop, listRows)...)
	}
	var detail []string
	if len(rows) > 0 {
		detail = tui.RenderMarkdown(q.todayDetail(rows[q.todayCursor]), width)
	}
	shown := tui.Window(detail, &q.scroll, detailRows)
	out = append(out, tui.Divider(width, q.scroll, detailRows, len(detail)))
	return append(out, shown...)
}

// todayLabel is a row's mark and what it says: a dispatch in progress as its row in the queue,
// a ticket by its status, one done by what ended it.
func (q *Queue) todayLabel(p todayPick) (mark, what string) {
	switch p.section {
	case 1:
		return tui.Fg(tui.Overlay, "○"), tui.Fg(tui.Subtext, strings.ToLower(p.row.Status))
	case 2:
		return tui.Fg(tui.Green, "✓"), tui.Fg(tui.Green, p.row.What)
	}
	if it, ok := q.agent(p.row.Key); ok {
		return queue.ItemLabel(it)
	}
	return tui.Fg(tui.Overlay, "◇"), tui.Fg(tui.Overlay, p.row.State)
}

// todayDetail is what shows under the row picked: what it is, and what the log has of its dispatch.
func (q *Queue) todayDetail(p todayPick) []string {
	r := p.row
	out := []string{"# " + r.Key + ": " + r.Title, ""}
	switch p.section {
	case 1:
		return append(out, "**Status:** "+r.Status, "", r.URL, "", "`enter` opens the board's dispatch form on it.")
	case 2:
		out = append(out, "**Done:** "+r.What+", "+r.At.Local().Format("Mon 2 Jan 15:04"), "")
	default:
		out = append(out, "**Now:** "+r.State, "")
	}
	return append(out, today.Timeline(q.events, r.Key, r.Dispatch)...)
}

func (q *Queue) renderStats(width, h int) []string {
	dot := tui.Fg(tui.Surface, " · ")
	rep := q.stats
	days := max(1, q.statsDays)
	var periods []string
	for _, d := range statPeriods {
		if d == days {
			periods = append(periods, tui.Bold(tui.Fg(tui.Text, stats.PeriodName(d))))
		} else {
			periods = append(periods, tui.Fg(tui.Overlay, stats.PeriodName(d)))
		}
	}
	head := tui.Bold("Stats") + "  " + strings.Join(periods, "  ") + dot + tui.Fg(tui.Overlay, "by "+cmp.Or(q.statsBy, stats.ByTicket))
	if q.statsLoading {
		head += tui.Fg(tui.Overlay, "  counting…")
	}
	totals := tui.Fg(tui.Overlay, "nothing counted yet")
	if q.statsLoaded {
		parts := stats.Head(rep)[1:]
		parts[0] = tui.Bold(tui.Fg(tui.Text, parts[0]))
		for n := range parts[1:] {
			parts[n+1] = tui.Fg(tui.Subtext, parts[n+1])
		}
		totals = strings.Join(parts, dot)
	}
	out := []string{head, totals, ""}
	listRows, detailRows := tabLayout(h, len(out), len(rep.Rows))
	q.statsCursor = max(0, min(q.statsCursor, len(rep.Rows)-1))
	q.statsTop = tui.ScrollTo(q.statsTop, q.statsCursor, listRows, len(rep.Rows))
	nameW := 8
	for _, r := range rep.Rows {
		nameW = max(nameW, len(r.Name))
	}
	nameW = min(22, nameW)
	for n := q.statsTop; n < q.statsTop+listRows; n++ {
		if n >= len(rep.Rows) {
			empty := ""
			if n == 0 && q.statsLoaded {
				empty = tui.Fg(tui.Overlay, "  no agent of foreman's worked in these days")
			}
			out = append(out, empty)
			continue
		}
		r, sel := rep.Rows[n], n == q.statsCursor
		title := tui.DisplayTitle(r.Title)
		text := tui.Fg(tui.Subtext, title)
		if sel {
			text = tui.Bold(tui.Fg(tui.Text, title))
		}
		meta := tui.Fg(tui.Subtext, fmt.Sprintf("%8s  %6s  %7s", stats.Money(r.Cost), stats.TokenCount(r.Tokens()), stats.WorkTime(r.Seconds)))
		out = append(out, tui.Row(sel, " ", text, meta+"  "+tui.Fg(tui.Overlay, tui.Fit(r.Name, nameW)), width))
	}
	var detail []string
	if len(rep.Rows) > 0 {
		detail = tui.RenderMarkdown(statDetail(rep.Rows[q.statsCursor]), width)
	}
	shown := tui.Window(detail, &q.scroll, detailRows)
	out = append(out, tui.Divider(width, q.scroll, detailRows, len(detail)))
	return append(out, shown...)
}

// statDetail is a row's tokens by kind, under what they cost and the time its agents worked.
func statDetail(r stats.Row) []string {
	head := "# " + r.Name
	if r.Title != "" {
		head += ": " + r.Title
	}
	out := []string{head, "",
		"**Cost:** " + stats.Money(r.Cost) + " at API prices",
		"**Tokens:** " + stats.TokenCount(r.Tokens()) + ": " + stats.TokenCount(r.In) + " in · " + stats.TokenCount(r.Out) + " out · " +
			stats.TokenCount(r.CacheRead) + " cache read · " + stats.TokenCount(r.CacheWrite) + " cache write",
		"**Agent time:** " + stats.WorkTime(r.Seconds)}
	if r.Repo != "" {
		out = append(out, "**Repo:** "+r.Repo)
	}
	if r.Unpriced > 0 {
		out = append(out, "", stats.TokenCount(r.Unpriced)+" of the tokens are on models foreman has no price for; the cost leaves them out.")
	}
	return out
}
