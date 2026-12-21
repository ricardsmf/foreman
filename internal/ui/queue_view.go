package ui

// The queue's screen. Size follows urgency: what waits on me is a card that says what it asks or
// found, what moves without me a line or two, and what is at rest a quieter line. The row under
// the cursor opens in the reading pane.

import (
	"cmp"
	"fmt"
	"image/color"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/evidence"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/tui"
)

func (q *Queue) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	v.ReportFocus = true
	v.WindowTitle = "queue"
	if n := q.needYou(); n > 0 {
		v.WindowTitle = fmt.Sprintf("queue (%d)", n)
	}
	v.SetContent(q.content())
	return v
}

// content is the queue as text, q.height lines of q.width columns; "" before it has a size.
func (q *Queue) content() string {
	if q.width == 0 {
		return ""
	}
	return tui.Screen(q, q.width, q.height)
}

// Body is the queue's list, or the view it has open in its place.
func (q *Queue) Body(width, h int) []string {
	switch {
	case q.help:
		return tui.Indent(tui.RenderHelp("queue", tui.QueueHelp, width-2, h, &q.helpScroll), 1)
	case q.tab == todayTab:
		return tui.Indent(q.renderToday(width-2, h), 1)
	case q.tab == statsTab:
		return tui.Indent(q.renderStats(width-2, h), 1)
	}
	return q.render(width, h)
}

func (q *Queue) StatusLine() (string, color.Color, time.Time) {
	return q.status, q.StatusColor, q.statusAt
}

// Reader is the reading pane of the item under the cursor: its brief, or its whole text.
func (q *Queue) Reader(width, h int) []string {
	it, ok := q.current()
	if q.reading == 0 || !ok || q.help || q.tab != listTab || q.feedback != nil {
		return nil
	}
	tw := tui.PaneText(width)
	if q.reading == readBrief {
		return tui.Panel(q.itemBrief(it, tw, h-2), width, h)
	}
	kick, _ := q.itemKicker(it)
	return tui.Panel(readAllOf(kick, tui.RenderMarkdown(q.detailLines(it), tw), &q.scroll, tw, h-2), width, h)
}

// detailLines are the item's whole text: its report, evidence and screen, or a PR's
// description, with what its session listens on.
func (q *Queue) detailLines(it queue.Item) []string {
	lines := q.Details[detailKey(it)]
	if lines == nil {
		lines = []string{"# " + it.Key + ": " + it.Title, "", tui.Fg(tui.Overlay, "Loading…")}
	}
	// Not part of the detail that is kept: the ports change while a report stays as it is.
	// Under a prompt, which the detail starts with, else over the rest.
	switch {
	case len(it.Ports) == 0:
	case it.Agent == "blocked":
		lines = append(slices.Clone(lines), "", portsLine(it.Ports))
	default:
		lines = append([]string{portsLine(it.Ports), ""}, lines...)
	}
	return lines
}

func age(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// portsMark is the row's note of what the agent's session listens on: its lowest port, and how
// many more there are.
func portsMark(ports []rex.Port) string {
	if len(ports) == 0 {
		return ""
	}
	mark := ":" + strconv.Itoa(ports[0].Port)
	if len(ports) > 1 {
		mark += fmt.Sprintf(" +%d", len(ports)-1)
	}
	return mark
}

// portsLine is the detail's line about those ports: where each is opened and what holds it.
func portsLine(ports []rex.Port) string {
	var urls []string
	for _, p := range ports {
		u := p.Url()
		if p.Proc != "" {
			u += " (" + p.Proc + ")"
		}
		urls = append(urls, u)
	}
	return "**Listening:** " + strings.Join(urls, " · ") + ", `p` opens it"
}

// shortKey is the item's key as a row has room for it: #1434, task 18, fix #12.
func shortKey(it queue.Item) string {
	key := it.Key
	n := strings.Index(key, "#")
	switch {
	case it.Kind == queue.PrItem && n >= 0:
		return key[n:]
	case state.IsTask(key):
		return "task " + key[strings.LastIndexAny(key, ":-")+1:]
	case state.IsFix(key) && n >= 0:
		return "fix " + key[n:]
	case it.Review() && n >= 0:
		return "review " + key[n:]
	}
	return key
}

// itemTitle is the title a row shows: without its tags, or for a PR under the one it is stacked
// on, what its title adds to that one's.
func itemTitle(it queue.Item) string {
	if it.Under != "" {
		// What it adds keeps its kind, docs: or fix:, and drops its tags.
		rest := it.Title[queue.SharedLead(it.Under, it.Title):]
		kind := tui.ConventionalRe.FindString(rest)
		return "↳ " + kind + strings.TrimLeft(tui.TagRe.ReplaceAllString(strings.TrimSpace(rest[len(kind):]), ""), " ")
	}
	return tui.DisplayTitle(it.Title)
}

// doc is the item's report read for a glance, once for what the item shows.
func (q *Queue) doc(it queue.Item) doc {
	if it.Kind != queue.AgentItem || it.Report == "" {
		return doc{}
	}
	key := detailKey(it)
	if d, ok := q.docs[key]; ok {
		return d
	}
	b, _ := os.ReadFile(it.Report)
	d := parseDoc(strings.Split(string(b), "\n"))
	if q.docs == nil {
		q.docs = map[string]doc{}
	}
	q.docs[key] = d
	return d
}

// render is the queue's list, h lines: a card for each item that waits on me, then the agents
// at work, then what waits on others and what is at rest.
func (q *Queue) render(width, h int) []string {
	var box []string
	if f := q.feedback; f != nil {
		box = append(box, tui.Fg(tui.Surface, strings.Repeat("─", width)), " "+tui.Bold("Reply to "+f.key))
		for _, l := range tui.Wrap(tui.CursorText(f.text, f.back), width-4) {
			box = append(box, "   "+l)
		}
	}
	rows := max(1, h-len(box))
	lines, from, to := q.listLines(width)
	q.top = tui.ScrollSpan(q.top, max(0, from-1), to, rows, len(lines))
	// The cards come first: while the cursor's fits from the top, the top stays.
	if to < rows {
		q.top = 0
	}
	shown := tui.Window(lines, &q.top, rows)
	if q.top+rows < len(lines) {
		shown[rows-1] = " " + tui.Fg(tui.Overlay, "↓ more below")
	}
	return append(shown, box...)
}

// listLines are the list's lines, and the first and last of the item under the cursor.
func (q *Queue) listLines(width int) (lines []string, from, to int) {
	heading := func(name string, c color.Color) {
		lines = append(lines, "", " "+tui.Fg(c, name))
	}
	count := ""
	if n := q.needYou(); n > 0 {
		count = fmt.Sprint(n)
	}
	if q.prsLoading {
		count = strings.TrimSpace("loading PRs…  " + count)
	}
	lines = append(lines, tui.Lr(" "+tui.Bold("Your move"), tui.Fg(tui.Overlay, count)+" ", width))
	if q.needYou() == 0 {
		lines = append(lines, "", "   "+tui.Fg(tui.Overlay, "Nothing waits on you."))
	}
	if len(q.items) == 0 {
		lines = append(lines, "", "   "+tui.Fg(tui.Overlay, "no agents dispatched"))
	}
	// What each row at rest says lines up in a column.
	whatW := 0
	for _, it := range q.items {
		if _, what := queue.ItemLabel(it); !it.Pending() && it.Group != queue.Working {
			whatW = max(whatW, tui.TextWidth(what))
		}
	}
	whatW = min(whatW, max(12, width*2/5))
	extraW := 0
	for _, it := range q.items {
		if !it.Pending() && it.Group != queue.Working {
			extraW = max(extraW, tui.TextWidth(portsMark(it.Ports)))
		}
	}
	prev := queue.Group(-1)
	for n, it := range q.items {
		sel := n == q.cursor && !q.unfocused
		start := len(lines)
		switch {
		case it.Pending():
			lines = append(lines, "")
			lines = append(lines, q.card(it, sel, width)...)
		case it.Group == queue.Working:
			if prev != queue.Working {
				heading("Agents at work", tui.Subtext)
			}
			lines = append(lines, q.workingRow(it, sel, width)...)
		default:
			rest := it.Group == queue.Idle || it.Group == queue.Closed
			switch {
			case it.Group == queue.Waiting && prev != queue.Waiting:
				heading("Waiting on others", tui.Subtext)
			case rest && prev != queue.Idle && prev != queue.Closed:
				heading("At rest", tui.Overlay)
			}
			lines = append(lines, q.restRow(it, sel, width, whatW, extraW)...)
		}
		if n == q.cursor {
			from, to = start, len(lines)-1
		}
		prev = it.Group
	}
	return lines, from, to
}

// card is an item that waits on me, with what it asks or what it found.
func (q *Queue) card(it queue.Item, sel bool, width int) []string {
	cw := tui.PaneText(width)
	mark, what := queue.ItemLabel(it)
	body := []string{tui.Lr(mark+" "+tui.Bold(shortKey(it))+" "+what, tui.Fg(tui.Overlay, age(it.When)), cw)}
	for _, l := range tui.WrapN(itemTitle(it), cw, 2) {
		body = append(body, tui.Fg(tui.Subtext, l))
	}
	if more := q.cardBody(it, cw); len(more) > 0 {
		body = append(append(body, ""), more...)
	}
	bg, bar := tui.BgPanel, " "
	if sel {
		bg, bar = tui.BgSelected, tui.Fg(tui.Mauve, "▌")
	}
	out := []string{bar + tui.Paint(bg, "", width-1)}
	for _, l := range body {
		out = append(out, bar+tui.Paint(bg, "  "+l, width-1))
	}
	return append(out, bar+tui.Paint(bg, "", width-1))
}

// cardBody is what a card says under its title: what the pane asks, or the report's headline and a
// line of its facts.
func (q *Queue) cardBody(it queue.Item, width int) []string {
	if it.Kind == queue.PrItem {
		return factsLine(prFacts(it), width)
	}
	var out []string
	if it.Agent == "blocked" {
		asks := promptOf(q.Details[detailKey(it)])
		for _, l := range asks[max(0, len(asks)-6):] {
			out = append(out, tui.Fg(tui.Subtext, tui.Cut(l, width)))
		}
		if len(asks) == 0 {
			out = append(out, tui.Fg(tui.Subtext, cmp.Or(it.Doing, "It "+waitsFor(it.Waits))))
		}
	}
	d := q.doc(it)
	switch {
	case d.head != "":
		out = append(out, tui.WrapN(tui.Inline(d.head), width, 3)...)
	case it.Report == "" && it.Agent != "blocked":
		out = append(out, tui.Fg(tui.Overlay, "It wrote no report."))
	}
	var facts []string
	for _, f := range itemFacts(it) {
		if f.text != "" && f.label != "session" {
			facts = append(facts, tui.Fg(cmp.Or(f.tone, tui.Subtext), f.text))
		}
	}
	if _, points := d.open(); len(points) > 0 {
		facts = append(facts, tui.Fg(tui.Yellow, fmt.Sprintf("%d left open", len(points))))
	}
	if len(facts) > 0 {
		out = append(out, "", strings.Join(facts, tui.Fg(tui.Surface, "  ·  ")))
	}
	return out
}

// workingRow is an agent at work: its title, and under it what it says it is doing.
func (q *Queue) workingRow(it queue.Item, sel bool, width int) []string {
	mark, what := queue.ItemLabel(it)
	if it.Doing != "" {
		what = tui.Fg(tui.Yellow, it.Doing)
	}
	second := tui.Fg(tui.Overlay, shortKey(it)+" · ") + what
	if o := evidence.OracleMark(it.Oracles); o != "" {
		second += tui.Fg(tui.Overlay, " · ") + o
	}
	if p := portsMark(it.Ports); p != "" {
		second += tui.Fg(tui.Overlay, " · "+p)
	}
	title := itemTitle(it)
	text := tui.Fg(tui.Subtext, title)
	if sel {
		text = tui.Bold(tui.Fg(tui.Text, title))
	}
	out := []string{tui.Row(sel, mark, text, tui.Fg(tui.Overlay, age(it.When)), width), barLine(sel, "  "+second, width)}
	if sel {
		out = append(out, tui.Peek(q.rowPeek(it, width-5), 3, width)...)
	}
	return out
}

// restRow is an item that waits on others or rests: one line, quieter for what rests.
func (q *Queue) restRow(it queue.Item, sel bool, width, whatW, portsW int) []string {
	if it.Fold > 0 {
		text := tui.Fg(tui.Overlay, fmt.Sprintf("%d closed", it.Fold))
		if sel {
			text = tui.Bold(tui.Fg(tui.Text, fmt.Sprintf("%d closed", it.Fold)))
		}
		return []string{tui.Row(sel, tui.Fg(tui.Overlay, "▸"), text, tui.Fg(tui.Overlay, "c lists them"), width)}
	}
	mark, what := queue.ItemLabel(it)
	tone := tui.Subtext
	if it.Group != queue.Waiting {
		tone = tui.Overlay
	}
	keyColor, title := tui.Overlay, tui.Fg(tone, itemTitle(it))
	if sel {
		keyColor, title = tui.Text, tui.Bold(tui.Fg(tui.Text, itemTitle(it)))
	}
	right := ""
	if portsW > 0 {
		right = tui.Fg(tui.Overlay, tui.Fit(portsMark(it.Ports), portsW)) + "  "
	}
	right += tui.Fit(what, whatW) + tui.Fg(tui.Overlay, fmt.Sprintf(" %4s", age(it.When)))
	out := []string{tui.Row(sel, mark, tui.Fg(keyColor, tui.Fit(shortKey(it), 9))+" "+title, right, width)}
	if sel {
		out = append(out, tui.Peek(q.rowPeek(it, width-15), 13, width)...)
	}
	return out
}

// barLine is a row's further line, marked as the cursor's when it is.
func barLine(sel bool, text string, width int) string {
	if sel {
		return tui.Selected(tui.Fg(tui.Mauve, "▌")+text, width)
	}
	return " " + text
}

// rowPeek is what the row under the cursor shows under itself while no reading pane does: the
// end of a working agent's screen, a PR's first sentence and facts, a report's headline.
func (q *Queue) rowPeek(it queue.Item, width int) []string {
	detail := q.Details[detailKey(it)]
	switch {
	case it.Fold > 0 || q.reading > 0:
		return nil
	case it.Group == queue.Working:
		var out []string
		for _, l := range screenOf(detail, 3) {
			out = append(out, tui.Cut(l, width))
		}
		return out
	case it.Kind == queue.PrItem:
		var out []string
		if detail != nil {
			if d := parseDoc(descriptionOf(detail)); d.head != "" {
				out = tui.WrapN(d.head, width, 2)
			}
		}
		var facts []string
		for _, f := range prFacts(it) {
			if f.text != "" {
				facts = append(facts, f.label+" "+f.text)
			}
		}
		return append(out, tui.Cut(strings.Join(facts, " · "), width))
	}
	if d := q.doc(it); d.head != "" {
		return tui.WrapN(d.head, width, 2)
	}
	return nil
}

// Keys are the footer's: at most five for the moment and the row under the cursor, then ?.
func (q *Queue) Keys() string {
	switch {
	case q.help:
		return "↑↓ scroll · any other key back"
	case q.tab == todayTab:
		return "↑↓ pick · enter go to it, dispatch or open · o open · space scroll · tab stats · ? keys"
	case q.tab == statsTab:
		return "↑↓ pick · ←→ today, 7 or 30 days · g by ticket or repo · tab the queue · ? keys"
	case q.feedback != nil:
		return "type the reply · enter send · esc cancel"
	case q.reading == readAll:
		return "^u ^d scroll · esc back · ↑↓ the next one · ? keys"
	}
	it, ok := q.current()
	if !ok {
		return "^l board · tab today · ^r reload · ? keys"
	}
	keys := q.rowKeys(it)
	if q.reading == readBrief {
		if n := slices.Index(keys, "space read"); n >= 0 {
			keys = slices.Delete(keys, n, n+1)
		}
		keys = append([]string{"space the whole text", "esc back"}, keys...)
	}
	return strings.Join(append(keys[:min(5, len(keys))], "? keys"), " · ")
}

// rowKeys are the keys of the row under the cursor, the likeliest first.
func (q *Queue) rowKeys(it queue.Item) []string {
	var keys []string
	switch {
	case it.Fold > 0:
		return []string{"enter list them", "space read", "^l board"}
	case pressable(it) && q.seen[detailKey(it)] != "":
		keys = []string{"y press enter", "n press esc", "space read", "enter go to it", "f reply"}
	case it.Kind == queue.PrItem:
		keys = []string{"enter go to its agent", "o open the PR", "space read"}
		if it.Pr.Threads > 0 {
			keys = slices.Insert(keys, 0, "t fix the threads")
		}
		if it.Pr.Conflict {
			keys = slices.Insert(keys, 0, "m merge "+it.Pr.Base+" in")
		}
		if it.Pending() {
			keys = append(keys, "x seen")
		}
	case it.Group == queue.ToReview:
		keys = []string{"space read", "x reviewed", "d diff", "r review it", "enter go to it"}
		if it.Shots+it.Videos > 0 {
			keys[3] = "v evidence"
		}
	case it.Agent == "":
		keys = []string{"enter resume", "space read", "K K drop", "c fold"}
	case it.Group == queue.Working:
		keys = []string{"enter go to it", "f reply", "space read", "^l board"}
	default:
		keys = []string{"enter go to it", "f reply", "space read", "d diff", "K K close"}
	}
	if len(it.Ports) > 0 {
		keys = slices.Insert(keys, min(2, len(keys)), "p open "+portsMark(it.Ports[:1]))
	}
	return keys
}
