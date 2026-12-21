package ui

// The board's screen: the rows by status, the detail pane beside or under them, the keys below.

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"foreman/internal/state"
	"foreman/internal/tui"
)

// header names what the board lists, and for whom; extra says what it shows of it.
func (m *Board) header(extra string) string {
	isPrs := m.Tab == Prs
	who := "everyone"
	switch {
	case isPrs && m.PrFilter == "requested":
		who = "review requested"
	case isPrs && m.PrFilter == "mine", m.Mine && !isPrs:
		who = "mine"
	case m.assignee != nil:
		who = cmp.Or(*m.assignee, "unassigned")
	}
	noun, scope := "Tickets", strings.TrimSuffix(m.Title, " open tickets")
	if isPrs {
		noun, scope = "Pull requests", ""
	}
	return tui.Bold(noun) + tui.Fg(tui.Overlay, "  "+strings.Join(nonEmpty(scope, who, extra), " · "))
}

func (m *Board) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.ReportFocus = true
	v.SetContent(m.content())
	return v
}

// content is the board as text, m.height lines of m.width columns; "" before it has a size.
func (m *Board) content() string {
	if m.width == 0 {
		return ""
	}
	return tui.Screen(m, m.width, m.height)
}

// Body is the board's list, or the screen it has open in its place.
func (m *Board) Body(width, h int) []string {
	switch {
	case m.help:
		return tui.Indent(tui.RenderHelp("foreman", tui.BoardHelp, width-2, h, &m.helpScroll), 1)
	case m.cleanup != nil:
		return tui.Indent(m.renderCleanup(width-2, h), 1)
	case m.form != nil:
		return tui.Indent(m.renderForm(width-2, h), 1)
	}
	return m.renderBoard(width, h)
}

// Reader is the reading pane of the row under the cursor, or the picker that changes it.
func (m *Board) Reader(width, h int) []string {
	if m.help || m.form != nil || m.cleanup != nil {
		return nil
	}
	tw := tui.PaneText(width)
	if m.picker != nil {
		return tui.Panel(m.renderPicker(tw, h-1), width, h)
	}
	r, ok := m.current()
	if m.reading == 0 || !ok {
		return nil
	}
	if m.reading == readBrief {
		return tui.Panel(m.rowBrief(r, tw, h-2), width, h)
	}
	detail := m.Details[r.Key]
	if detail == nil {
		detail = []string{tui.Fg(tui.Overlay, "Loading…")}
	}
	return tui.Panel(readAllOf(r.Key, tui.RenderMarkdown(detail, tw), &m.detailScroll, tw, h-2), width, h)
}

func (m *Board) StatusLine() (string, color.Color, time.Time) {
	return m.status, m.StatusColor, m.statusAt
}

// Keys are the footer's: at most five for the moment and the row under the cursor, then ?.
func (m *Board) Keys() string {
	switch {
	case m.help:
		return "↑↓ scroll · any other key back"
	case m.cleanup != nil && m.cleanup.Busy:
		return "removing…"
	case m.cleanup != nil:
		return "↑↓ pick · space toggle · a all/none · enter remove (branches stay; agent sessions close) · esc back"
	case m.form != nil:
		return m.formKeys()
	case m.picker != nil:
		return m.pickerKeys()
	case m.reading == readAll:
		return "^u ^d scroll · ← back · ↑↓ the next one · enter dispatch · ? keys"
	}
	isPrs := m.Tab == Prs
	who := "^o everyone"
	switch {
	case isPrs:
		who = "^o requested/mine"
	case !m.Mine:
		who = "^o mine"
	}
	row, ok := m.current()
	if !ok {
		keys := []string{"tab PRs", who, "^t task", "^r reload"}
		if isPrs {
			keys[0] = "tab tickets"
		}
		if m.query != "" {
			keys = append([]string{"esc clear the filter"}, keys[:3]...)
		}
		return strings.Join(append(keys, "? keys"), " · ")
	}
	enter := "enter dispatch"
	if isPrs {
		enter = "enter review"
	}
	keys := []string{enter, "→ read", who, "^t task"}
	if session := m.State.Dispatched[m.agentKey(row.Key)].Session; session != "" && m.Agents[session] != "" {
		keys = []string{"^s go to its agent", enter + " again", "→ read", who}
	}
	if m.reading == readBrief {
		keys[slices.Index(keys, "→ read")] = "→ the whole text"
		keys = append(keys[:3], "← back")
	}
	return strings.Join(append(keys, "? keys"), " · ")
}

// boardGroup is the heading a row sits under: a ticket's status, or which of the PRs it is.
func boardGroup(r Row) (string, color.Color) {
	if p := r.Pr; p != nil {
		switch {
		case p.Requested:
			return "review requested", tui.Text
		case p.Mine:
			return "yours", tui.Text
		}
		return "others", tui.Text
	}
	tone := tui.Text
	if r.Category == "Blocked" || strings.Contains(strings.ToLower(r.Status), "blocked") {
		tone = tui.Red
	}
	return strings.ToLower(cmp.Or(r.Status, "no status")), tone
}

// rowPeek is a few lines of the row's description, for under it while no reading pane shows it.
func (m *Board) rowPeek(r Row, width int) []string {
	p := prose(descriptionOf(m.Details[r.Key]))
	if len(p) == 0 {
		return nil
	}
	return tui.WrapN(strings.Join(p, "  "), width, 3)
}

func (m *Board) renderBoard(width, h int) []string {
	items := m.visible()
	isPrs := m.Tab == Prs
	total := fmt.Sprint(len(m.rows()))
	if (isPrs && m.prsTruncated) || (!isPrs && m.truncated) {
		total += "+"
	}
	count := fmt.Sprintf("%d of %s", len(items), total)
	if m.loading() {
		count = "loading…  " + count
	}
	out := []string{tui.Lr(" "+m.header(""), tui.Fg(tui.Overlay, count)+" ", width)}
	if m.query != "" {
		out = append(out, " "+tui.Fg(tui.Mauve, "› ")+tui.CursorText(m.query, m.queryBack))
	}
	out = append(out, "")
	rows := max(1, h-len(out))
	if len(items) == 0 {
		empty := ""
		switch {
		case m.loading():
		case m.query != "" && isPrs:
			empty = "no PR matches"
		case m.query != "":
			empty = "no ticket matches"
		case isPrs:
			empty = "no open PRs"
		default:
			empty = "no tickets"
		}
		return append(out, tui.Tall([]string{"   " + tui.Fg(tui.Overlay, empty)}, rows)...)
	}

	keyW, whoW, statusW := 7, 0, 0
	for _, i := range items {
		keyW = max(keyW, len(i.Key))
		whoW = max(whoW, ansi.StringWidth(cmp.Or(i.Assignee, "unassigned")))
		if i.Pr != nil && !i.Pr.Requested {
			statusW = max(statusW, ansi.StringWidth(i.Status))
		}
	}
	keyW, whoW, statusW = min(18, keyW), min(14, whoW), min(12, statusW)
	// A list filtered to one person needn't name them on every row.
	showWho := m.assignee == nil && !(isPrs && m.PrFilter == "mine") && !(!isPrs && m.Mine)
	entries := make([]tui.ListEntry, len(items))
	for n, r := range items {
		sel := n == m.cursor && !m.unfocused
		right := ""
		if showWho {
			whoColor := tui.Overlay
			if r.isMine() {
				whoColor = tui.Subtext
			}
			right += tui.Fg(whoColor, tui.Fit(cmp.Or(r.Assignee, "unassigned"), whoW)) + "  "
		}
		// A PR's state is its own, where a ticket's is the heading it sits under.
		if statusW > 0 {
			status, c := "", tui.Overlay
			if r.Pr != nil && !r.Pr.Requested {
				status = r.Status
			}
			switch r.Category {
			case "Blocked":
				c = tui.Red
			case "Done":
				c = tui.Green
			}
			right += tui.Fg(c, tui.Fit(status, statusW)) + "  "
		}
		right += tui.Fg(tui.Overlay, tui.Fit(r.Key, keyW))
		title := tui.DisplayTitle(r.Summary)
		text := tui.Fg(tui.Subtext, title)
		if sel {
			text = tui.Bold(tui.Fg(tui.Text, title))
		}
		lines := []string{tui.Row(sel, m.dispatchMark(m.agentKey(r.Key)), text, right, width)}
		if sel && m.reading == 0 && m.picker == nil {
			lines = append(lines, tui.Peek(m.rowPeek(r, width-6), 3, width)...)
		}
		group, tone := boardGroup(r)
		entries[n] = tui.ListEntry{Group: group, Tone: tone, Lines: lines}
	}
	return append(out, tui.GroupedList(entries, m.cursor, &m.top, rows)...)
}

// agentKey is the dispatch a row's mark and ^s follow: its own, else, for a PR not dispatched for
// review, its fix.
func (m *Board) agentKey(key string) string {
	if m.State.Dispatched[key].Dir == "" && strings.Contains(key, "#") && m.State.Dispatched[state.FixKey(key)].Dir != "" {
		return state.FixKey(key)
	}
	return key
}

// dispatchMark is the board's dispatch column: ◆ red when the agent waits on me or failed, yellow
// while it works, grey when it rests, and ◇ when its session is closed.
func (m *Board) dispatchMark(key string) string {
	if m.State.Dispatched[key].Dir == "" {
		return " "
	}
	session := m.State.Dispatched[key].Session
	switch m.Agents[session] {
	case "blocked", "error":
		return tui.Fg(tui.Red, "◆")
	case "working":
		return tui.Fg(tui.Yellow, "◆")
	case "done", "idle", "open":
		return tui.Fg(tui.Subtext, "◆")
	}
	// No session recorded, or it was closed.
	return tui.Fg(tui.Overlay, "◇")
}
