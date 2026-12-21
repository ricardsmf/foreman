package ui

// foreman queue: what needs me, one item at a time. Agents that stopped to ask something or
// finished (with their report and evidence), my PRs whose CI failed, got changes requested or
// conflict, and my approved PRs, ready to merge; then the rest of my open PRs, by what they wait
// on. It is drawn beside the board, by the app, and shares the state file with it.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/cleanup"
	"foreman/internal/config"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/place"
	"foreman/internal/platform"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/stats"
	"foreman/internal/today"
	"foreman/internal/tui"
)

const queuePoll = 3 * time.Second

type (
	queueTickMsg  struct{}
	queueStateMsg struct {
		state    state.State
		sessions []rex.Session
		ok       bool // false when listing the sessions failed
	}
	queuePrsMsg struct {
		prs []github.Pr
		err error
	}
	// queueStatusMsg is a line for the queue's status bar; the board's own is StatusMsg.
	queueStatusMsg struct {
		text  string
		color color.Color
	}
	// closeQueueMsg asks the app to put the queue away and show the board alone.
	closeQueueMsg struct{}
	// openFormMsg asks the board to open its dispatch form on a ticket, or, with pr, on that PR as
	// a fix whose context says what to fix.
	openFormMsg struct {
		key     string
		pr      *github.Pr
		context string
	}
	queueDetailMsg struct {
		sig   string
		lines []string
		seen  string // the seen token of the prompt the lines show, for an agent that waits on one
	}
)

type Queue struct {
	width, height int
	State         state.State
	sessions      []rex.Session
	prs           []github.Pr
	prsAt         time.Time // the last load attempt, failed or not, so a failing gh isn't retried every poll
	prsLoading    bool
	// reloadPrs, when set, has the board load the PRs, which then reach the queue too: beside the
	// board, the queue loads none of its own.
	reloadPrs  func() tea.Cmd
	all        []queue.Item // every item
	items      []queue.Item // the rows: all, with the closed agents folded into one unless showClosed
	showClosed bool
	cursor     int
	top        int // the list's first line
	scroll     int
	// reading is how far the reading pane is open on the row under the cursor: 0, the brief,
	// or the whole text, which scroll scrolls.
	reading      int
	unfocused    bool                // the board has the keys: the queue draws no cursor
	docs         map[string]doc      // by key + sig: the item's report, read for its card and brief
	Details      map[string][]string // by key + sig
	feedback     *reply              // the reply being typed to an agent
	confirmKill  string              // the session the first K asked to close
	seen         map[string]string   // by key + sig: the seen token of the prompt a detail shows
	portNext     map[string]int      // by key: which of an agent's ports p opens next
	tab          queueTab            // the view showing: the list, today or the stats
	issues       []jira.Issue        // the board's tickets, for today's up next
	events       []eventlog.Entry    // the event log as of today's last load
	today        today.List
	todayCursor  int
	todayTop     int
	stats        stats.Report
	statsLoaded  bool // stats holds a count, rather than nothing yet
	statsDays    int  // the days it counts, 0 for today
	statsBy      string
	statsCursor  int
	statsTop     int
	statsLoading bool
	statsRead    time.Time         // when the last count started
	glanced      []byte            // the last glance written for the agents' status lines
	Reported     string            // the last status reported to Rex
	records      map[string]string // the last record reported to Rex for each item that waits on me
	statusAt     time.Time         // when the status line was set: it clears after statusTTL
	help         bool              // the list of keys is showing
	helpScroll   int
	theme        tui.Theme
	status       string
	StatusColor  color.Color
}

// A reply names its agent itself: the list is rebuilt on every poll, and by the time enter is
// pressed the row under the cursor may be another agent's.
type reply struct {
	key, session, block, text string
	back                      int // the text's cursor, in runes from its end
}

// detailKey is what an item's detail is kept under.
func detailKey(it queue.Item) string { return it.Key + " " + it.Sig }

func (q *Queue) current() (queue.Item, bool) {
	q.cursor = max(0, min(q.cursor, len(q.items)-1))
	if len(q.items) == 0 {
		return queue.Item{}, false
	}
	return q.items[q.cursor], true
}

// count is how many items are in the group.
func (q *Queue) count(g queue.Group) int {
	n := 0
	for _, it := range q.all {
		if it.Group == g {
			n++
		}
	}
	return n
}

// needYou counts the items that wait on me: those that ask and the reports to read.
func (q *Queue) needYou() int { return q.count(queue.NeedsYou) + q.count(queue.ToReview) }

func (q *Queue) say(text string, c color.Color) {
	q.status, q.StatusColor, q.statusAt = text, c, time.Now()
}

// pollQueue reads the state file and the sessions: from Rex's events while they arrive, which
// costs no call, else by listing them. It logs the reports written since the last poll.
func pollQueue() tea.Msg {
	place.SyncHosts(state.Load())
	sessions, err := rex.AgentSessions()
	return queueStateMsg{eventlog.NoteReports(state.Load()), sessions, err == nil}
}

// foldClosed is the rows of items: the closed agents become one row that counts them, unless show.
// What is closed has nothing for me, and a list of it buries what has.
func foldClosed(items []queue.Item, show bool) []queue.Item {
	if show {
		return items
	}
	var out []queue.Item
	n := 0
	for _, it := range items {
		if it.Group == queue.Closed {
			n++
			continue
		}
		out = append(out, it)
	}
	if n > 0 {
		out = append(out, queue.Item{Kind: queue.AgentItem, Group: queue.Closed, Fold: n, Sig: "fold"})
	}
	return out
}

// foldDetail lists the closed agents the fold stands for.
func foldDetail(items []queue.Item) []string {
	out := []string{"# Closed agents", "",
		"`c` lists them here, where `enter` resumes one and `K` twice drops it. The board drops one whose ticket is Done or whose PR is merged or closed, and `^x` there cleans up the worktrees.", ""}
	for _, it := range items {
		if it.Group == queue.Closed {
			_, what := queue.ItemLabel(it)
			line := "- `" + it.Key + "` " + it.Title + tui.Fg(tui.Surface, " · ") + what
			if a := age(it.When); a != "" {
				line += tui.Fg(tui.Surface, " · ") + tui.Fg(tui.Overlay, a)
			}
			out = append(out, line)
		}
	}
	return out
}

func (q *Queue) loadPrs() tea.Cmd {
	if q.prsLoading {
		return nil
	}
	if q.reloadPrs != nil {
		// Asked once: the board's load answers, or its own refresh does.
		q.prsAt = time.Now()
		return q.reloadPrs()
	}
	q.prsLoading = true
	return func() tea.Msg {
		prs, _, err := github.OpenPrs()
		return queuePrsMsg{prs, err}
	}
}

func (q *Queue) Init() tea.Cmd {
	return tea.Batch(pollQueue, queueTick(), q.loadPrs(), tui.RequestTheme())
}

// queueTick schedules the next poll. Only queueTickMsg reschedules it, so ^r doesn't start another loop.
func queueTick() tea.Cmd {
	return tea.Tick(queuePoll, func(time.Time) tea.Msg { return queueTickMsg{} })
}

// rebuild recomputes the items, keeping the cursor on the same item when it is still there.
func (q *Queue) rebuild() tea.Cmd {
	prev, had := q.current()
	q.all = queue.Items(q.State, q.sessions, q.prs)
	q.items = foldClosed(q.all, q.showClosed)
	if had {
		// The kind too: a review agent and the PR it reviews share a key.
		if n := slices.IndexFunc(q.items, func(it queue.Item) bool { return it.Key == prev.Key && it.Kind == prev.Kind }); n >= 0 {
			q.cursor = n
		}
	}
	if q.tab == todayTab {
		q.loadToday()
	}
	return tea.Batch(q.loadDetail(), q.report(), q.glance())
}

func (q *Queue) loadDetail() tea.Cmd {
	it, ok := q.current()
	if !ok {
		return nil
	}
	key := detailKey(it)
	if it.Fold > 0 {
		q.Details[key] = foldDetail(q.all)
		return nil
	}
	// A working agent's screen changes, as does the prompt an agent waits on, so they are read
	// again on every poll, keeping the old one meanwhile.
	prompt := it.Agent == "blocked"
	if _, cached := q.Details[key]; cached && !it.Working() && !prompt {
		return nil
	} else if !cached {
		q.Details[key] = nil
	}
	return func() tea.Msg {
		if prompt {
			if asks, seen := promptDetail(it, queue.CapturePane); seen != "" {
				return queueDetailMsg{key, append(asks, itemDetail(it)...), seen}
			}
		}
		return queueDetailMsg{key, itemDetail(it), ""}
	}
}

// prWaitLines start a PR's detail with what it waits on in full: what its row says, the review
// check's own words, who is asked to review, and the PR it is stacked on.
func prWaitLines(it queue.Item) []string {
	p := it.Pr
	var out []string
	if p.News != "" {
		when := age(p.NewsAt) + " ago"
		if when == "now ago" {
			when = "just now"
		}
		out = append(out, "**Latest from others:** "+p.News+", "+when, "")
	}
	parts := []string{it.Wait}
	if p.Needs != "" && it.Group == queue.Waiting && !p.Draft {
		parts = []string{p.Needs}
	}
	if len(p.Reviewers) > 0 {
		parts = append(parts, "review asked of "+strings.Join(p.Reviewers, ", "))
	}
	if it.On != "" {
		parts = append(parts, "stacked on "+it.On)
	}
	return append(out, "**Waits on:** "+strings.Join(parts, " · "), "")
}

// itemDetail is the item's report, its evidence and terminal captures, or for an agent that wrote
// no report, the end of its screen, where its question is.
func itemDetail(it queue.Item) []string {
	if it.Kind == queue.PrItem {
		v, err := github.ViewPr(*it.Pr)
		if err != nil {
			return []string{tui.Fg(tui.Red, "Failed to load the PR: "+err.Error())}
		}
		return append(prWaitLines(it), strings.Split(github.PrMarkdown(*it.Pr, v), "\n")...)
	}
	var out []string
	if it.Report != "" {
		b, err := os.ReadFile(it.Report)
		if err != nil {
			out = append(out, tui.Fg(tui.Red, err.Error()))
		}
		out = append(out, strings.Split(strings.TrimRight(string(b), "\n"), "\n")...)
	}
	if oracles := evidence.OracleLines(it.Oracles); oracles != nil {
		out = append(append(out, ""), oracles...)
	}
	if sent := eventlog.MessageLines(eventlog.ReadMessages(it.Key)); sent != nil {
		out = append(append(out, ""), sent...)
	}
	media, captures := evidence.Evidence(state.EvidenceDir(it.Key))
	if len(media) > 0 {
		out = append(out, "", "## Evidence", "")
		for _, p := range media {
			out = append(out, "- `"+filepath.Base(p)+"`")
		}
	}
	for _, p := range captures {
		b, _ := os.ReadFile(p)
		out = append(out, "", "## "+filepath.Base(p), "")
		out = append(out, strings.Split(strings.TrimRight(string(b), "\n"), "\n")...)
	}
	if (it.Report == "" || it.Working()) && it.Agent != "" {
		screen, err := rex.Client.Capture(it.Session, it.Block, true)
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, "## Its screen", "")
		if err != nil {
			out = append(out, tui.Fg(tui.Red, shell.FirstLine(err.Error())))
		} else {
			lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
			// A prompt lives in the agent's own frame, so a blocked agent's screen keeps it.
			if it.Agent != "blocked" {
				lines = withoutInputBox(lines)
			}
			out = append(out, lines[max(0, len(lines)-40):]...)
		}
	}
	return out
}

func (q *Queue) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if q.theme.Take(msg) {
		return q, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		q.width, q.height = msg.Width, msg.Height
	case queueTickMsg:
		if q.status != "" && time.Since(q.statusAt) > statusTTL(q.StatusColor) {
			q.say("", tui.Overlay)
			q.confirmKill = ""
		}
		cmds := []tea.Cmd{pollQueue, queueTick()}
		if time.Since(q.prsAt) >= refreshInterval {
			cmds = append(cmds, q.loadPrs())
		}
		if q.tab == statsTab && time.Since(q.statsRead) >= statsRefresh {
			cmds = append(cmds, q.loadStats())
		}
		return q, tea.Batch(cmds...)
	case queueStateMsg:
		q.State = msg.state
		if msg.ok {
			q.sessions = msg.sessions
			if fixes := queue.SessionFixes(q.State, q.sessions); len(fixes) > 0 {
				q.State, _ = state.Update(func(s *state.State) {
					for k, id := range fixes {
						s.Change(k, func(d *state.Dispatched) { d.Session = id })
					}
				})
			}
		}
		return q, q.rebuild()
	case queuePrsMsg:
		q.prsLoading, q.prsAt = false, time.Now()
		if msg.err != nil {
			q.say("PRs: "+shell.FirstLine(msg.err.Error()), tui.Red)
			break
		}
		q.prs = msg.prs
		q.State = eventlog.NotePrs(q.State, q.prs)
		gone, prs := eventlog.GoneOwnPrs(q.State, q.prs), q.prs
		// GitHub says how each ended; the next poll reads what that logged. Then the worktrees of
		// the PRs that ended go, those that nothing there can be lost from.
		ended := func() tea.Msg {
			eventlog.NoteOwnPrsEnded(gone)
			if said := cleanup.Auto(prs); said != "" {
				return queueStatusMsg{text: said, color: tui.Subtext}
			}
			return nil
		}
		if stale := queue.StaleDismissals(q.State, q.prs); len(stale) > 0 {
			q.State, _ = state.Update(func(s *state.State) {
				for _, k := range stale {
					delete(s.Dismissed, k)
				}
			})
		}
		return q, tea.Batch(q.rebuild(), ended)
	case queueTicketsMsg:
		q.issues = msg.issues
		if q.tab == todayTab {
			q.loadToday()
		}
	case queueStatsMsg:
		q.statsLoading = false
		// A count of the days or the grouping I have since left is counted again.
		if msg.report.Days != max(1, q.statsDays) || msg.report.By != cmp.Or(q.statsBy, stats.ByTicket) {
			return q, q.loadStats()
		}
		q.stats, q.statsLoaded = msg.report, true
	case rex.EventMsg:
		return q, pollQueue
	case queueDetailMsg:
		q.Details[msg.sig] = msg.lines
		if q.seen == nil {
			q.seen = map[string]string{}
		}
		q.seen[msg.sig] = msg.seen
	case queueStatusMsg:
		q.say(msg.text, msg.color)
	case tea.FocusMsg:
		if time.Since(q.prsAt) >= refreshInterval {
			return q, q.loadPrs()
		}
	case tea.PasteMsg:
		if q.feedback != nil {
			q.feedback.text = tui.InsertText(q.feedback.text, q.feedback.back, strings.Join(strings.Fields(msg.Content), " "))
		}
	case tea.KeyPressMsg:
		if q.help {
			q.help = tui.HelpInput(msg, &q.helpScroll)
			return q, nil
		}
		if q.feedback != nil {
			return q, q.feedbackInput(msg)
		}
		if msg.String() != "K" {
			q.confirmKill = ""
		}
		return q, q.input(msg)
	}
	return q, nil
}

func (q *Queue) input(msg tea.KeyPressMsg) tea.Cmd {
	if q.tab != listTab {
		if cmd, handled := q.tabInput(msg); handled {
			return cmd
		}
	}
	it, ok := q.current()
	move := func(to int) tea.Cmd {
		q.cursor, q.scroll = max(0, to), 0
		return q.loadDetail()
	}
	switch msg.String() {
	case "ctrl+c":
		return tea.Quit
	// q closes the queue, not foreman: the board stays. No esc: it is easy to press.
	case "q":
		return func() tea.Msg { return closeQueueMsg{} }
	case "up", "k", "ctrl+p":
		return move(q.cursor - 1)
	case "down", "j", "ctrl+n":
		return move(q.cursor + 1)
	// space and → open the reading pane on the row, then its whole text; ← goes back, esc closes it.
	case "space", "right":
		switch {
		case q.tab != listTab:
			q.scroll += 10
		case q.reading < readAll:
			q.reading, q.scroll = q.reading+1, 0
		case msg.String() == "space":
			q.scroll += 10
		}
	case "left":
		if q.reading > 0 {
			q.reading, q.scroll = q.reading-1, 0
		}
	case "esc":
		q.reading, q.scroll = 0, 0
	case "ctrl+u", "ctrl+d":
		if q.tab == listTab && q.reading != readAll {
			q.reading, q.scroll = readAll, 0
		} else if msg.String() == "ctrl+u" {
			q.scroll -= 10
		} else {
			q.scroll += 10
		}
	case "ctrl+r":
		q.Details = map[string][]string{}
		return tea.Batch(pollQueue, q.loadPrs())
	case "?":
		q.help = true
		return nil
	case "tab":
		q.reading = 0
		return q.showTab((q.tab + 1) % 3)
	case "c":
		q.showClosed = !q.showClosed
		return q.rebuild()
	}
	if !ok {
		return nil
	}
	if it.Fold > 0 {
		if k := msg.String(); k == "enter" || k == "s" {
			q.showClosed = true
			return q.rebuild()
		}
		return nil
	}
	switch msg.String() {
	case "y", "n":
		seen := q.seen[detailKey(it)]
		if it.Kind == queue.AgentItem && it.Agent == "blocked" && !pressable(it) {
			q.say(it.Key+" "+waitsFor(it.Waits)+": enter goes to its session, f types a reply", tui.Overlay)
			return nil
		}
		if !pressable(it) || seen == "" {
			q.say(it.Key+" shows no prompt to answer here", tui.Overlay)
			return nil
		}
		key, did := "enter", "✓ Pressed enter in "
		if msg.String() == "n" {
			key, did = "escape", "✓ Pressed esc in "
		}
		// Read again whatever happens: the prompt is gone, or it wasn't the one shown.
		delete(q.seen, detailKey(it))
		return tea.Sequence(func() tea.Msg {
			if err := pressPrompt(it, seen, key); err != nil {
				return queueStatusMsg{text: shell.FirstLine(err.Error()), color: tui.Red}
			}
			return queueStatusMsg{text: did + it.Key + "'s pane", color: tui.Green}
		}, pollQueue)
	case "enter", "s":
		return q.open(it)
	case "v":
		if it.Kind == queue.PrItem {
			return nil
		}
		media, captures := evidence.Evidence(state.EvidenceDir(it.Key))
		if len(media) == 0 && len(captures) == 0 {
			q.say("No screenshots or video for "+it.Key, tui.Overlay)
			return nil
		}
		key, title := it.Key, it.Title
		return func() tea.Msg { return showEvidence(key, title, media) }
	case "d":
		if it.Kind == queue.AgentItem {
			return q.openDiff(it)
		}
	case "r":
		return q.openReview(it)
	case "m":
		return q.mergeBase(it)
	case "t":
		return q.fixThreads(it)
	case "p":
		if len(it.Ports) == 0 {
			q.say("Nothing in "+it.Key+"'s session listens on a port", tui.Overlay)
			return nil
		}
		// One port a press, in turn: which of several is the app, only I can tell.
		n := q.portNext[it.Key] % len(it.Ports)
		if q.portNext == nil {
			q.portNext = map[string]int{}
		}
		q.portNext[it.Key] = n + 1
		said := "Opened " + it.Ports[n].Url()
		if len(it.Ports) > 1 {
			said += fmt.Sprintf("; p again opens :%d", it.Ports[(n+1)%len(it.Ports)].Port)
		}
		q.say(said, tui.Overlay)
		return q.browse(it.Ports[n].Url())
	case "o", "O":
		url := ""
		switch {
		case state.IsTask(it.Key):
			q.say("A task has no ticket or PR to open", tui.Overlay)
		case it.Pr != nil:
			url = it.Pr.URL
		case it.Review(), state.IsFix(it.Key):
			if n := slices.IndexFunc(q.prs, func(p github.Pr) bool { return p.Key == strings.TrimPrefix(it.Key, state.FixPrefix) }); n >= 0 {
				url = q.prs[n].URL
			}
		default:
			url = config.Site + "/browse/" + it.Key
		}
		if url == "" {
			return nil
		}
		var show tea.Cmd
		if msg.String() == "O" {
			platform.OpenURL(url)
		} else {
			show = q.browse(url)
		}
		// Opened, what someone did on it is read.
		if it.Pr != nil && it.News != "" {
			return tea.Batch(show, q.markReviewed(it))
		}
		return show
	case "f":
		if it.Kind == queue.PrItem || it.Agent == "" {
			q.say("No open agent session to reply to", tui.Overlay)
			return nil
		}
		q.feedback = &reply{key: it.Key, session: it.Session, block: it.Block}
	case "x":
		if !it.Pending() {
			q.say(it.Key+" has nothing waiting for you", tui.Overlay)
			return nil
		}
		return q.markReviewed(it)
	case "K":
		if it.Kind == queue.PrItem {
			q.say("A PR has no agent session to close", tui.Overlay)
			return nil
		}
		if it.Agent == "" {
			return q.hide(it)
		}
		// Twice: it ends the agent and whatever else runs in the session.
		if q.confirmKill != it.Session {
			q.confirmKill = it.Session
			warn := ""
			if it.Working() {
				warn = " It is still working."
			}
			q.say("K again closes "+it.Key+"'s session."+warn, tui.Yellow)
			return nil
		}
		q.confirmKill = ""
		session, key := it.Session, it.Key
		q.say("Closing "+key+"'s session…", tui.Subtext)
		kill := func() tea.Msg {
			if err := rex.Client.Kill(session); err != nil {
				return queueStatusMsg{text: "Closing " + key + "'s session: " + err.Error(), color: tui.Red}
			}
			return queueStatusMsg{text: "✓ Closed " + key + "'s session", color: tui.Green}
		}
		// Poll right after, so the row moves to closed now rather than on the next tick.
		return tea.Sequence(kill, pollQueue)
	}
	return nil
}

func (q *Queue) feedbackInput(msg tea.KeyPressMsg) tea.Cmd {
	switch k := msg.String(); k {
	case "esc":
		q.feedback = nil
	case "ctrl+c":
		return tea.Quit
	case "enter":
		r := *q.feedback
		q.feedback = nil
		text := strings.TrimSpace(r.text)
		if text == "" {
			return nil
		}
		q.say("Sending to "+r.key+"…", tui.Subtext)
		return func() tea.Msg {
			if err := rex.SendToAgent(r.session, r.block, text); err != nil {
				return queueStatusMsg{text: "Reply to " + r.key + ": " + err.Error(), color: tui.Red}
			}
			return queueStatusMsg{text: "✓ Sent to " + r.key, color: tui.Green}
		}
	default:
		if text, back, ok := tui.EditText(q.feedback.text, q.feedback.back, msg); ok {
			q.feedback.text, q.feedback.back = text, back
		}
	}
	return nil
}

// glance writes the glance when the queue's changed. The latest alone is written: a write runs
// beside the next rebuild, and an older one landing last would stay until the queue changed again.
func (q *Queue) glance() tea.Cmd {
	if q.glanced == nil {
		// An empty queue reads as no glance does, so one that starts empty writes nothing.
		q.glanced, _ = json.Marshal(queue.GlanceOf(nil, nil, os.Getpid()))
	}
	b, err := json.Marshal(queue.GlanceOf(q.all, q.prs, os.Getpid()))
	if err != nil || bytes.Equal(b, q.glanced) {
		return nil
	}
	q.glanced = b
	file, seq := queue.GlanceFile(), queue.GlanceSeq.Add(1)
	return func() tea.Msg {
		queue.GlanceMu.Lock()
		defer queue.GlanceMu.Unlock()
		if queue.GlanceSeq.Load() != seq {
			return nil
		}
		tmp := file + ".tmp"
		if os.WriteFile(tmp, b, 0o644) == nil {
			_ = os.Rename(tmp, file)
		}
		return nil
	}
}
