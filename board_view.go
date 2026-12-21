package main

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
)

// header names what the board lists, and for whom; extra says what it shows of it.
func (m *model) header(extra string) string {
	isPrs := m.view == prs
	who := "everyone"
	switch {
	case isPrs && m.prFilter == "requested":
		who = "review requested"
	case isPrs && m.prFilter == "mine", m.mine && !isPrs:
		who = "mine"
	case m.assignee != nil:
		who = cmp.Or(*m.assignee, "unassigned")
	}
	noun, scope := "Tickets", strings.TrimSuffix(m.title, " open tickets")
	if isPrs {
		noun, scope = "Pull requests", ""
	}
	return bold(noun) + fg(cOverlay, "  "+strings.Join(nonEmpty(scope, who, extra), " · "))
}

func (m *model) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.ReportFocus = true
	v.SetContent(m.content())
	return v
}

// content is the board as text, m.height lines of m.width columns; "" before it has a size.
func (m *model) content() string {
	if m.width == 0 {
		return ""
	}
	return screen(m, m.width, m.height)
}

// body is the board's list, or the screen it has open in its place.
func (m *model) body(width, h int) []string {
	switch {
	case m.help:
		return indent(renderHelp("foreman", boardHelp, width-2, h, &m.helpScroll), 1)
	case m.cleanup != nil:
		return indent(m.renderCleanup(width-2, h), 1)
	case m.form != nil:
		return indent(m.renderForm(width-2, h), 1)
	}
	return m.renderBoard(width, h)
}

// reader is the reading pane of the row under the cursor, or the picker that changes it.
func (m *model) reader(width, h int) []string {
	if m.help || m.form != nil || m.cleanup != nil {
		return nil
	}
	tw := paneText(width)
	if m.picker != nil {
		return panel(m.renderPicker(tw, h-1), width, h)
	}
	r, ok := m.current()
	if m.reading == 0 || !ok {
		return nil
	}
	if m.reading == readBrief {
		return panel(m.rowBrief(r, tw, h-2), width, h)
	}
	detail := m.details[r.Key]
	if detail == nil {
		detail = []string{fg(cOverlay, "Loading…")}
	}
	return panel(readAllOf(r.Key, renderMarkdown(detail, tw), &m.detailScroll, tw, h-2), width, h)
}

func (m *model) statusLine() (string, color.Color, time.Time) {
	return m.status, m.statusColor, m.statusAt
}

// keys are the footer's: at most five for the moment and the row under the cursor, then ?.
func (m *model) keys() string {
	switch {
	case m.help:
		return "↑↓ scroll · any other key back"
	case m.cleanup != nil && m.cleanup.busy:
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
	isPrs := m.view == prs
	who := "^o everyone"
	switch {
	case isPrs:
		who = "^o requested/mine"
	case !m.mine:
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
	if session := m.state.Dispatched[m.agentKey(row.Key)].Session; session != "" && m.agents[session] != "" {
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
			return "review requested", cText
		case p.Mine:
			return "yours", cText
		}
		return "others", cText
	}
	tone := cText
	if r.Category == "Blocked" || strings.Contains(strings.ToLower(r.Status), "blocked") {
		tone = cRed
	}
	return strings.ToLower(cmp.Or(r.Status, "no status")), tone
}

// rowPeek is a few lines of the row's description, for under it while no reading pane shows it.
func (m *model) rowPeek(r Row, width int) []string {
	p := prose(descriptionOf(m.details[r.Key]))
	if len(p) == 0 {
		return nil
	}
	return wrapN(strings.Join(p, "  "), width, 3)
}

func (m *model) renderBoard(width, h int) []string {
	items := m.visible()
	isPrs := m.view == prs
	total := fmt.Sprint(len(m.rows()))
	if (isPrs && m.prsTruncated) || (!isPrs && m.truncated) {
		total += "+"
	}
	count := fmt.Sprintf("%d of %s", len(items), total)
	if m.loading() {
		count = "loading…  " + count
	}
	out := []string{lr(" "+m.header(""), fg(cOverlay, count)+" ", width)}
	if m.query != "" {
		out = append(out, " "+fg(cMauve, "› ")+cursorText(m.query, m.queryBack))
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
		return append(out, tall([]string{"   " + fg(cOverlay, empty)}, rows)...)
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
	showWho := m.assignee == nil && !(isPrs && m.prFilter == "mine") && !(!isPrs && m.mine)
	entries := make([]listEntry, len(items))
	for n, r := range items {
		sel := n == m.cursor && !m.unfocused
		right := ""
		if showWho {
			whoColor := cOverlay
			if r.isMine() {
				whoColor = cSubtext
			}
			right += fg(whoColor, fit(cmp.Or(r.Assignee, "unassigned"), whoW)) + "  "
		}
		// A PR's state is its own, where a ticket's is the heading it sits under.
		if statusW > 0 {
			status, c := "", cOverlay
			if r.Pr != nil && !r.Pr.Requested {
				status = r.Status
			}
			switch r.Category {
			case "Blocked":
				c = cRed
			case "Done":
				c = cGreen
			}
			right += fg(c, fit(status, statusW)) + "  "
		}
		right += fg(cOverlay, fit(r.Key, keyW))
		title := displayTitle(r.Summary)
		text := fg(cSubtext, title)
		if sel {
			text = bold(fg(cText, title))
		}
		lines := []string{row(sel, m.dispatchMark(m.agentKey(r.Key)), text, right, width)}
		if sel && m.reading == 0 && m.picker == nil {
			lines = append(lines, peek(m.rowPeek(r, width-6), 3, width)...)
		}
		group, tone := boardGroup(r)
		entries[n] = listEntry{group, tone, lines}
	}
	return append(out, groupedList(entries, m.cursor, &m.top, rows)...)
}

// agentKey is the dispatch a row's mark and ^s follow: its own, else, for a PR not dispatched for
// review, its fix.
func (m *model) agentKey(key string) string {
	if m.state.Dispatched[key].Dir == "" && strings.Contains(key, "#") && m.state.Dispatched[fixKey(key)].Dir != "" {
		return fixKey(key)
	}
	return key
}

// dispatchMark is the board's dispatch column: ◆ red when the agent waits on me or failed, yellow
// while it works, grey when it rests, and ◇ when its session is closed.
func (m *model) dispatchMark(key string) string {
	if m.state.Dispatched[key].Dir == "" {
		return " "
	}
	session := m.state.Dispatched[key].Session
	switch m.agents[session] {
	case "blocked", "error":
		return fg(cRed, "◆")
	case "working":
		return fg(cYellow, "◆")
	case "done", "idle", "open":
		return fg(cSubtext, "◆")
	}
	// No session recorded, or it was closed.
	return fg(cOverlay, "◇")
}
