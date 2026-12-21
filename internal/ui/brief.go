package ui

// The reading pane's first view of an item, its brief: what it is, what it asks or found, the
// facts, what it leaves open and what else its report holds. The whole text is a key further.

import (
	"cmp"
	"fmt"
	"image/color"
	"regexp"
	"strings"

	"foreman/internal/evidence"
	"foreman/internal/queue"
	"foreman/internal/tui"
)

// How far the reading pane is open: the brief, then the whole text.
const (
	readBrief = 1
	readAll   = 2
)

// A section is a part of a report or a description, under its "## " heading.
type section struct {
	name  string
	lines []string
}

// A doc is a report or a description read for a glance: its headline, and its sections.
type doc struct {
	head     string
	sections []section
}

var (
	// openRe names the section where a report keeps what it leaves to me.
	openRe = regexp.MustCompile(`(?i)^(open|open points|open questions|left open|left for you|not covered|to decide|risks?|follow-ups?)\s*(\(.*\)|:.*)?$`)
)

// parseDoc reads markdown for its headline, the first "# " line, and its sections. A text with
// no headline, as a PR's description, has its first sentence of prose stand for one.
func parseDoc(lines []string) doc {
	var d doc
	cur := section{}
	fenced := false
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		}
		switch {
		case fenced:
			cur.lines = append(cur.lines, l)
		case strings.HasPrefix(l, "# ") && d.head == "" && len(d.sections) == 0 && cur.name == "":
			d.head = tui.Plain(l[2:])
		case strings.HasPrefix(l, "## "):
			if cur.name != "" || len(prose(cur.lines)) > 0 {
				d.sections = append(d.sections, trimSection(cur))
			}
			cur = section{name: tui.Plain(l[3:])}
		default:
			cur.lines = append(cur.lines, l)
		}
	}
	if cur.name != "" || len(prose(cur.lines)) > 0 {
		d.sections = append(d.sections, trimSection(cur))
	}
	if d.head == "" {
		for _, s := range d.sections {
			if p := prose(s.lines); len(p) > 0 {
				d.head = p[0]
				break
			}
		}
	}
	return d
}

// trimSection drops the blank lines around a section's text, which its length leaves out.
func trimSection(s section) section {
	for len(s.lines) > 0 && strings.TrimSpace(s.lines[0]) == "" {
		s.lines = s.lines[1:]
	}
	for len(s.lines) > 0 && strings.TrimSpace(s.lines[len(s.lines)-1]) == "" {
		s.lines = s.lines[:len(s.lines)-1]
	}
	return s
}

// open is what the report leaves to me: the points of its section for them, and the section's name.
func (d doc) open() (string, []string) {
	for _, s := range d.sections {
		if openRe.MatchString(s.name) {
			return s.name, prose(s.lines)
		}
	}
	return "", nil
}

// outline is the report's other sections, those the brief doesn't show.
func (d doc) outline() []section {
	var out []section
	for _, s := range d.sections {
		if s.name != "" && !openRe.MatchString(s.name) {
			out = append(out, s)
		}
	}
	return out
}

// prose is the paragraphs and list items of lines, each on one line, without their code and
// tables. A nested item goes on with the item above it.
func prose(lines []string) []string {
	var out []string
	fenced, joined := false, false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		item := strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "+ ") || orderedRe.MatchString(t)
		switch {
		case strings.HasPrefix(t, "```"):
			fenced, joined = !fenced, false
		case fenced || t == "" || strings.HasPrefix(t, "|") || strings.HasPrefix(t, "#"):
			joined = false
		case item && t != l && len(out) > 0:
			out[len(out)-1] += " " + tui.Plain(tui.ListIndent.ReplaceAllString(t, ""))
		case item:
			out, joined = append(out, tui.Plain(tui.ListIndent.ReplaceAllString(t, ""))), true
		case joined:
			out[len(out)-1] += " " + tui.Plain(t)
		default:
			out, joined = append(out, tui.Plain(t)), true
		}
	}
	return out
}

var orderedRe = regexp.MustCompile(`^\d+[.)]\s`)

// descriptionOf is a ticket's or a PR's text without the lines its detail starts with: the
// heading, the link and the facts, up to the second blank line after the heading.
func descriptionOf(lines []string) []string {
	start := -1
	for n, l := range lines {
		if strings.HasPrefix(l, "# ") {
			start = n
			break
		}
	}
	if start < 0 {
		return lines
	}
	blanks := 0
	for n := start; n < len(lines); n++ {
		if lines[n] == "" {
			if blanks++; blanks == 2 {
				return lines[n+1:]
			}
		}
	}
	return nil
}

// A fact is a line of the brief's small print: a label and what it is, in tone when it is a state.
type fact struct {
	label, text string
	tone        color.Color
}

// factsLine sets the facts in a row, wrapped to width.
func factsLine(facts []fact, width int) []string {
	var parts []string
	for _, f := range facts {
		if f.text == "" {
			continue
		}
		parts = append(parts, tui.Fg(tui.Overlay, f.label+" ")+tui.Fg(cmp.Or(f.tone, tui.Subtext), f.text))
	}
	if len(parts) == 0 {
		return nil
	}
	return tui.Wrap(strings.Join(parts, tui.Fg(tui.Surface, "  ·  ")), width)
}

// cutTo keeps the first h lines, the last of them an ellipsis when there were more.
func cutTo(lines []string, h int) []string {
	if len(lines) <= h {
		return lines
	}
	return append(lines[:max(0, h-1)], tui.Fg(tui.Overlay, "…"))
}

// readAllOf is a whole text in the reading pane, h lines from *scroll: what it is, and where in
// it the pane is when it is longer than the pane.
func readAllOf(kicker string, text []string, scroll *int, width, h int) []string {
	rows := max(1, h-2)
	shown := tui.Window(text, scroll, rows)
	pos := ""
	if len(text) > rows {
		pos = fmt.Sprintf("%d–%d of %d", *scroll+1, min(len(text), *scroll+rows), len(text))
	}
	return append([]string{tui.Lr(tui.Fg(tui.Overlay, kicker), tui.Fg(tui.Overlay, pos), width), ""}, shown...)
}

// outlineLines name the sections the brief left out, each with its length.
func outlineLines(d doc, label string, width int) []string {
	secs := d.outline()
	if len(secs) == 0 {
		return nil
	}
	out := []string{"", tui.Fg(tui.Overlay, label)}
	for _, s := range secs {
		out = append(out, tui.Lr("  "+tui.Fg(tui.Subtext, s.name), tui.Fg(tui.Overlay, tui.Plural(len(s.lines), "line")), min(width, 56)))
	}
	return out
}

// bullets are the points of a list, each wrapped under its mark, at most n of them.
func bullets(points []string, n, width int) []string {
	var out []string
	for _, p := range points[:min(n, len(points))] {
		for i, l := range tui.WrapN(tui.Inline(p), width-2, 3) {
			if i == 0 {
				out = append(out, tui.Fg(tui.Overlay, "· ")+l)
			} else {
				out = append(out, "  "+l)
			}
		}
	}
	if len(points) > n {
		out = append(out, tui.Fg(tui.Overlay, fmt.Sprintf("  and %d more", len(points)-n)))
	}
	return out
}

// itemKicker is the brief's first line: what the item is, and how old.
func (q *Queue) itemKicker(it queue.Item) (left, right string) {
	switch {
	case it.Fold > 0:
		return "Closed agents", ""
	case it.Kind == queue.PrItem:
		left = it.Key
		if it.Pr.Base != "" {
			left += " · into " + it.Pr.Base
		}
		return left, "open " + age(it.When)
	}
	parts := []string{it.Key}
	if it.Repo != "" && !strings.HasPrefix(strings.TrimPrefix(it.Key, "task:"), it.Repo) {
		parts = append(parts, it.Repo)
	}
	if a := q.State.Dispatched[it.Key].Agent; a != "" {
		parts = append(parts, a)
	}
	return strings.Join(parts, " · "), age(it.When)
}

// itemFacts are an agent's small print: its PR, oracles, evidence, ports and session.
func itemFacts(it queue.Item) []fact {
	var out []fact
	if _, n, ok := strings.Cut(it.InPr, "#"); ok {
		out = append(out, fact{"pull", "#" + n, nil})
	}
	if len(it.Oracles) > 0 {
		tone := tui.Green
		if greens, unseen := evidence.OracleTally(it.Oracles); greens < len(it.Oracles) || unseen > 0 {
			tone = tui.Yellow
		}
		out = append(out, fact{"oracles", evidence.OracleCount(it.Oracles), tone})
	}
	out = append(out, fact{"evidence", evidenceMark(it), nil}, fact{"listening", portsMark(it.Ports), nil})
	if it.Agent == "" && it.Kind == queue.AgentItem {
		out = append(out, fact{"session", "closed", nil})
	}
	return out
}

// prFacts are a PR's small print: what someone did on it, its checks, its reviews, and where it goes.
func prFacts(it queue.Item) []fact {
	p := it.Pr
	checks := p.CI
	if p.CI == "failed" {
		checks = "failed: " + queue.Listed(p.Failing, 2)
	}
	tone := color.Color(nil)
	switch p.CI {
	case "failed":
		tone = tui.Red
	case "running":
		tone = tui.Yellow
	}
	review := p.Review
	if review == "" && len(p.Reviewers) > 0 {
		review = "asked of " + queue.Listed(p.Reviewers, 2)
	}
	return []fact{{"new", it.News, nil}, {"checks", checks, tone}, {"review", review, nil}, {"stacked on", it.On, nil}}
}

// evidenceMark counts the item's screenshots and videos.
func evidenceMark(it queue.Item) string {
	var ev []string
	if it.Shots > 0 {
		ev = append(ev, fmt.Sprintf("▣ %d", it.Shots))
	}
	if it.Videos > 0 {
		ev = append(ev, "▶ video")
	}
	return strings.Join(ev, " ")
}

// promptOf is what a blocked agent's pane asks, from the detail that starts with it.
func promptOf(detail []string) []string {
	if len(detail) == 0 || detail[0] != "# It waits on this" {
		return nil
	}
	var out []string
	in := false
	for _, l := range detail {
		if strings.HasPrefix(l, "```") {
			if in {
				return out
			}
			in = true
			continue
		}
		if in {
			out = append(out, l)
		}
	}
	return out
}

// screenOf is the end of an agent's screen, from its detail: the last n lines with text.
func screenOf(detail []string, n int) []string {
	at := -1
	for i, l := range detail {
		if l == "## Its screen" {
			at = i
		}
	}
	if at < 0 {
		return nil
	}
	var out []string
	for _, l := range detail[at+1:] {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out[max(0, len(out)-n):]
}

// itemBrief is the brief of the item under the queue's cursor, h lines width wide.
func (q *Queue) itemBrief(it queue.Item, width, h int) []string {
	kick, right := q.itemKicker(it)
	out := []string{tui.Lr(tui.Fg(tui.Overlay, kick), tui.Fg(tui.Overlay, right), width), ""}
	if it.Fold > 0 {
		out = append(out, tui.Bold(tui.Plural(it.Fold, "agent")+" whose session is closed"), "")
		return cutTo(append(out, tui.RenderMarkdown(foldDetail(q.all)[2:], width)...), h)
	}
	out = append(out, tui.WrapN(tui.Bold(itemTitle(it)), width, 3)...)
	out = append(out, "")
	detail := q.Details[detailKey(it)]
	d := q.doc(it)
	switch {
	case it.Kind == queue.PrItem:
		_, what := queue.ItemLabel(it)
		out = append(out, tui.Fg(tui.Overlay, "Waits on  ")+what)
		out = append(out, factsLine(prFacts(it), width)...)
		if detail == nil {
			out = append(out, "", tui.Fg(tui.Overlay, "Loading…"))
			break
		}
		pd := parseDoc(descriptionOf(detail))
		if pd.head != "" {
			out = append(append(out, ""), tui.WrapN(tui.Inline(pd.head), width, 6)...)
		}
		out = append(out, outlineLines(pd, "Also in the PR", width)...)
	case it.Agent == "blocked":
		out = append(out, tui.Fg(tui.Red, "It "+waitsFor(it.Waits)))
		if it.Doing != "" {
			out = append(out, tui.Fg(tui.Subtext, it.Doing))
		}
		if asks := promptOf(detail); len(asks) > 0 {
			out = append(out, "")
			for _, l := range asks {
				out = append(out, tui.Fg(tui.Subtext, tui.Cut(l, width)))
			}
		}
		out = append(append(out, ""), factsLine(itemFacts(it), width)...)
	case it.Group == queue.Working:
		line := tui.Fg(tui.Yellow, cmp.Or(it.Doing, "working"))
		if o := evidence.OracleMark(it.Oracles); o != "" {
			line += tui.Fg(tui.Surface, "  ·  ") + o
		}
		out = append(out, line, "")
		screen := screenOf(detail, h)
		for _, l := range screen[max(0, len(screen)-(h-len(out))):] {
			out = append(out, tui.Fg(tui.Subtext, tui.Cut(l, width)))
		}
	case d.head != "":
		out = append(out, tui.WrapN(tui.Inline(d.head), width, 6)...)
		if facts := factsLine(itemFacts(it), width); len(facts) > 0 {
			out = append(append(out, ""), facts...)
		}
		if name, points := d.open(); len(points) > 0 {
			out = append(out, "", tui.Bold(name))
			out = append(out, bullets(points, 4, width)...)
		}
		out = append(out, outlineLines(d, "Also in the report", width)...)
	default:
		_, what := queue.ItemLabel(it)
		out = append(out, what)
		if facts := factsLine(itemFacts(it), width); len(facts) > 0 {
			out = append(out, facts...)
		}
		if detail != nil {
			out = append(append(out, ""), tui.RenderMarkdown(detail, width)...)
		}
	}
	return cutTo(out, h)
}

// rowFacts are a board row's small print: the tags its title starts with, its parent, and its agent.
func (m *Board) rowFacts(r Row) []fact {
	var out []fact
	if tags := tui.TitleTags(r.Summary); len(tags) > 0 {
		out = append(out, fact{"area", strings.Join(tags, ", "), nil})
	}
	if p := r.Pr; p != nil {
		checks, tone := p.CI, color.Color(nil)
		if p.CI == "failed" {
			checks, tone = "failed: "+queue.Listed(p.Failing, 2), tui.Red
		}
		out = append(out, fact{"checks", checks, tone}, fact{"review", p.Review, nil}, fact{"new", p.News, nil})
	}
	key := m.agentKey(r.Key)
	if d := m.State.Dispatched[key]; d.Dir != "" {
		what, tone := "session closed", color.Color(nil)
		switch m.Agents[d.Session] {
		case "blocked", "error":
			what, tone = "waits on you", tui.Red
		case "working":
			what, tone = "at work", tui.Yellow
		case "done", "idle", "open":
			what = "idle, session open"
		}
		out = append(out, fact{"agent", what, tone})
	}
	return out
}

// rowBrief is the brief of the board's row under the cursor: what it is, its facts, and its
// description as far as the pane goes.
func (m *Board) rowBrief(r Row, width, h int) []string {
	kick, right := r.Key, strings.ToLower(r.Status)
	if i := r.Issue; i != nil {
		kick = strings.Join(nonEmpty(r.Key, i.Type, i.Priority), " · ")
		right = strings.Join(nonEmpty(right, cmp.Or(r.Assignee, "unassigned")), " · ")
	}
	if p := r.Pr; p != nil {
		kick = strings.Join(nonEmpty(r.Key, p.Branch), " · ")
		right = strings.Join(nonEmpty(right, r.Assignee), " · ")
	}
	out := []string{tui.Lr(tui.Fg(tui.Overlay, kick), tui.Fg(tui.Overlay, right), width), ""}
	out = append(out, tui.WrapN(tui.Bold(tui.DisplayTitle(r.Summary)), width, 3)...)
	if facts := factsLine(m.rowFacts(r), width); len(facts) > 0 {
		out = append(append(out, ""), facts...)
	}
	out = append(out, "")
	switch detail := m.Details[r.Key]; {
	case detail == nil:
		out = append(out, tui.Fg(tui.Overlay, "Loading…"))
	default:
		out = append(out, tui.RenderMarkdown(descriptionOf(detail), width)...)
	}
	return cutTo(out, h)
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
