package main

// foreman queue: what needs me, one item at a time. Agents that stopped to ask something or
// finished (with their report and evidence), my PRs whose CI failed, got changes requested or
// conflict, and my approved PRs, ready to merge; then the rest of my open PRs, by what they wait
// on. It is drawn beside the board, by the app, and shares the state file with it.

import (
	"cmp"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

const queuePoll = 3 * time.Second

type (
	queueTickMsg  struct{}
	queueStateMsg struct {
		state    State
		sessions []rexSession
		ok       bool // false when listing the sessions failed
	}
	queuePrsMsg struct {
		prs []Pr
		err error
	}
	// queueStatusMsg is a line for the queue's status bar; the board's own is statusMsg.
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
		pr      *Pr
		context string
	}
	queueDetailMsg struct {
		sig   string
		lines []string
		seen  string // the seen token of the prompt the lines show, for an agent that waits on one
	}
)

type queueModel struct {
	width, height int
	state         State
	sessions      []rexSession
	prs           []Pr
	prsAt         time.Time // the last load attempt, failed or not, so a failing gh isn't retried every poll
	prsLoading    bool
	// reloadPrs, when set, has the board load the PRs, which then reach the queue too: beside the
	// board, the queue loads none of its own.
	reloadPrs  func() tea.Cmd
	all        []queueItem // every item
	items      []queueItem // the rows: all, with the closed agents folded into one unless showClosed
	showClosed bool
	cursor     int
	top        int // the list's first line
	scroll     int
	// reading is how far the reading pane is open on the row under the cursor: 0, the brief,
	// or the whole text, which scroll scrolls.
	reading      int
	unfocused    bool                // the board has the keys: the queue draws no cursor
	docs         map[string]doc      // by key + sig: the item's report, read for its card and brief
	details      map[string][]string // by key + sig
	feedback     *reply              // the reply being typed to an agent
	confirmKill  string              // the session the first K asked to close
	seen         map[string]string   // by key + sig: the seen token of the prompt a detail shows
	portNext     map[string]int      // by key: which of an agent's ports p opens next
	tab          queueTab            // the view showing: the list, today or the stats
	issues       []Issue             // the board's tickets, for today's up next
	events       []logEntry          // the event log as of today's last load
	today        todayList
	todayCursor  int
	todayTop     int
	stats        statsReport
	statsLoaded  bool // stats holds a count, rather than nothing yet
	statsDays    int  // the days it counts, 0 for today
	statsBy      string
	statsCursor  int
	statsTop     int
	statsLoading bool
	statsRead    time.Time         // when the last count started
	glanced      []byte            // the last glance written for the agents' status lines
	reported     string            // the last status reported to Rex
	records      map[string]string // the last record reported to Rex for each item that waits on me
	statusAt     time.Time         // when the status line was set: it clears after statusTTL
	help         bool              // the list of keys is showing
	helpScroll   int
	theme        theme
	status       string
	statusColor  color.Color
}

// A reply names its agent itself: the list is rebuilt on every poll, and by the time enter is
// pressed the row under the cursor may be another agent's.
type reply struct {
	key, session, block, text string
	back                      int // the text's cursor, in runes from its end
}

// detailKey is what an item's detail is kept under.
func detailKey(it queueItem) string { return it.Key + " " + it.Sig }

func (q *queueModel) current() (queueItem, bool) {
	q.cursor = max(0, min(q.cursor, len(q.items)-1))
	if len(q.items) == 0 {
		return queueItem{}, false
	}
	return q.items[q.cursor], true
}

// count is how many items are in the group.
func (q *queueModel) count(g group) int {
	n := 0
	for _, it := range q.all {
		if it.Group == g {
			n++
		}
	}
	return n
}

// needYou counts the items that wait on me: those that ask and the reports to read.
func (q *queueModel) needYou() int { return q.count(needsYou) + q.count(toReview) }

func (q *queueModel) say(text string, c color.Color) {
	q.status, q.statusColor, q.statusAt = text, c, time.Now()
}

// pollQueue reads the state file and the sessions: from Rex's events while they arrive, which
// costs no call, else by listing them. It logs the reports written since the last poll.
func pollQueue() tea.Msg {
	syncHosts(loadState())
	sessions, err := agentSessions()
	return queueStateMsg{noteReports(loadState()), sessions, err == nil}
}

// foldClosed is the rows of items: the closed agents become one row that counts them, unless show.
// What is closed has nothing for me, and a list of it buries what has.
func foldClosed(items []queueItem, show bool) []queueItem {
	if show {
		return items
	}
	var out []queueItem
	n := 0
	for _, it := range items {
		if it.Group == closed {
			n++
			continue
		}
		out = append(out, it)
	}
	if n > 0 {
		out = append(out, queueItem{Kind: agentItem, Group: closed, Fold: n, Sig: "fold"})
	}
	return out
}

// foldDetail lists the closed agents the fold stands for.
func foldDetail(items []queueItem) []string {
	out := []string{"# Closed agents", "",
		"`c` lists them here, where `enter` resumes one and `K` twice drops it. The board drops one whose ticket is Done or whose PR is merged or closed, and `^x` there cleans up the worktrees.", ""}
	for _, it := range items {
		if it.Group == closed {
			_, what := itemLabel(it)
			line := "- `" + it.Key + "` " + it.Title + fg(cSurface, " · ") + what
			if a := age(it.When); a != "" {
				line += fg(cSurface, " · ") + fg(cOverlay, a)
			}
			out = append(out, line)
		}
	}
	return out
}

func (q *queueModel) loadPrs() tea.Cmd {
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
		prs, _, err := openPrs()
		return queuePrsMsg{prs, err}
	}
}

func (q *queueModel) Init() tea.Cmd {
	return tea.Batch(pollQueue, queueTick(), q.loadPrs(), requestTheme())
}

// queueTick schedules the next poll. Only queueTickMsg reschedules it, so ^r doesn't start another loop.
func queueTick() tea.Cmd {
	return tea.Tick(queuePoll, func(time.Time) tea.Msg { return queueTickMsg{} })
}

// rebuild recomputes the items, keeping the cursor on the same item when it is still there.
func (q *queueModel) rebuild() tea.Cmd {
	prev, had := q.current()
	q.all = queueItems(q.state, q.sessions, q.prs)
	q.items = foldClosed(q.all, q.showClosed)
	if had {
		// The kind too: a review agent and the PR it reviews share a key.
		if n := slices.IndexFunc(q.items, func(it queueItem) bool { return it.Key == prev.Key && it.Kind == prev.Kind }); n >= 0 {
			q.cursor = n
		}
	}
	if q.tab == todayTab {
		q.loadToday()
	}
	return tea.Batch(q.loadDetail(), q.report(), q.glance())
}

func (q *queueModel) loadDetail() tea.Cmd {
	it, ok := q.current()
	if !ok {
		return nil
	}
	key := detailKey(it)
	if it.Fold > 0 {
		q.details[key] = foldDetail(q.all)
		return nil
	}
	// A working agent's screen changes, as does the prompt an agent waits on, so they are read
	// again on every poll, keeping the old one meanwhile.
	prompt := it.Agent == "blocked"
	if _, cached := q.details[key]; cached && !it.working() && !prompt {
		return nil
	} else if !cached {
		q.details[key] = nil
	}
	return func() tea.Msg {
		if prompt {
			if asks, seen := promptDetail(it, capturePane); seen != "" {
				return queueDetailMsg{key, append(asks, itemDetail(it)...), seen}
			}
		}
		return queueDetailMsg{key, itemDetail(it), ""}
	}
}

// prWaitLines start a PR's detail with what it waits on in full: what its row says, the review
// check's own words, who is asked to review, and the PR it is stacked on.
func prWaitLines(it queueItem) []string {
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
	if p.Needs != "" && it.Group == waiting && !p.Draft {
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
func itemDetail(it queueItem) []string {
	if it.Kind == prItem {
		v, err := viewPr(*it.Pr)
		if err != nil {
			return []string{fg(cRed, "Failed to load the PR: "+err.Error())}
		}
		return append(prWaitLines(it), strings.Split(prMarkdown(*it.Pr, v), "\n")...)
	}
	var out []string
	if it.Report != "" {
		b, err := os.ReadFile(it.Report)
		if err != nil {
			out = append(out, fg(cRed, err.Error()))
		}
		out = append(out, strings.Split(strings.TrimRight(string(b), "\n"), "\n")...)
	}
	if oracles := oracleLines(it.Oracles); oracles != nil {
		out = append(append(out, ""), oracles...)
	}
	if sent := messageLines(readMessages(it.Key)); sent != nil {
		out = append(append(out, ""), sent...)
	}
	media, captures := evidence(evidenceDir(it.Key))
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
	if (it.Report == "" || it.working()) && it.Agent != "" {
		screen, err := rex.capture(it.Session, it.Block, true)
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, "## Its screen", "")
		if err != nil {
			out = append(out, fg(cRed, firstLine(err.Error())))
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

func (q *queueModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if q.theme.take(msg) {
		return q, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		q.width, q.height = msg.Width, msg.Height
	case queueTickMsg:
		if q.status != "" && time.Since(q.statusAt) > statusTTL(q.statusColor) {
			q.say("", cOverlay)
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
		q.state = msg.state
		if msg.ok {
			q.sessions = msg.sessions
			if fixes := sessionFixes(q.state, q.sessions); len(fixes) > 0 {
				q.state, _ = updateState(func(s *State) {
					for k, id := range fixes {
						s.change(k, func(d *Dispatched) { d.Session = id })
					}
				})
			}
		}
		return q, q.rebuild()
	case queuePrsMsg:
		q.prsLoading, q.prsAt = false, time.Now()
		if msg.err != nil {
			q.say("PRs: "+firstLine(msg.err.Error()), cRed)
			break
		}
		q.prs = msg.prs
		q.state = notePrs(q.state, q.prs)
		gone, prs := goneOwnPrs(q.state, q.prs), q.prs
		// GitHub says how each ended; the next poll reads what that logged. Then the worktrees of
		// the PRs that ended go, those that nothing there can be lost from.
		ended := func() tea.Msg {
			noteOwnPrsEnded(gone)
			if said := autoCleanup(prs); said != "" {
				return queueStatusMsg{text: said, color: cSubtext}
			}
			return nil
		}
		if stale := staleDismissals(q.state, q.prs); len(stale) > 0 {
			q.state, _ = updateState(func(s *State) {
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
		if msg.report.Days != max(1, q.statsDays) || msg.report.By != cmp.Or(q.statsBy, byTicket) {
			return q, q.loadStats()
		}
		q.stats, q.statsLoaded = msg.report, true
	case rexEventMsg:
		return q, pollQueue
	case queueDetailMsg:
		q.details[msg.sig] = msg.lines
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
			q.feedback.text = insertText(q.feedback.text, q.feedback.back, strings.Join(strings.Fields(msg.Content), " "))
		}
	case tea.KeyPressMsg:
		if q.help {
			q.help = helpInput(msg, &q.helpScroll)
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

func (q *queueModel) input(msg tea.KeyPressMsg) tea.Cmd {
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
		q.details = map[string][]string{}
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
		if it.Kind == agentItem && it.Agent == "blocked" && !pressable(it) {
			q.say(it.Key+" "+waitsFor(it.Waits)+": enter goes to its session, f types a reply", cOverlay)
			return nil
		}
		if !pressable(it) || seen == "" {
			q.say(it.Key+" shows no prompt to answer here", cOverlay)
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
				return queueStatusMsg{text: firstLine(err.Error()), color: cRed}
			}
			return queueStatusMsg{text: did + it.Key + "'s pane", color: cGreen}
		}, pollQueue)
	case "enter", "s":
		return q.open(it)
	case "v":
		if it.Kind == prItem {
			return nil
		}
		media, captures := evidence(evidenceDir(it.Key))
		if len(media) == 0 && len(captures) == 0 {
			q.say("No screenshots or video for "+it.Key, cOverlay)
			return nil
		}
		key, title := it.Key, it.Title
		return func() tea.Msg { return showEvidence(key, title, media) }
	case "d":
		if it.Kind == agentItem {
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
			q.say("Nothing in "+it.Key+"'s session listens on a port", cOverlay)
			return nil
		}
		// One port a press, in turn: which of several is the app, only I can tell.
		n := q.portNext[it.Key] % len(it.Ports)
		if q.portNext == nil {
			q.portNext = map[string]int{}
		}
		q.portNext[it.Key] = n + 1
		said := "Opened " + it.Ports[n].url()
		if len(it.Ports) > 1 {
			said += fmt.Sprintf("; p again opens :%d", it.Ports[(n+1)%len(it.Ports)].Port)
		}
		q.say(said, cOverlay)
		return q.browse(it.Ports[n].url())
	case "o", "O":
		url := ""
		switch {
		case isTask(it.Key):
			q.say("A task has no ticket or PR to open", cOverlay)
		case it.Pr != nil:
			url = it.Pr.URL
		case it.review(), isFix(it.Key):
			if n := slices.IndexFunc(q.prs, func(p Pr) bool { return p.Key == strings.TrimPrefix(it.Key, fixPrefix) }); n >= 0 {
				url = q.prs[n].URL
			}
		default:
			url = site + "/browse/" + it.Key
		}
		if url == "" {
			return nil
		}
		var show tea.Cmd
		if msg.String() == "O" {
			openURL(url)
		} else {
			show = q.browse(url)
		}
		// Opened, what someone did on it is read.
		if it.Pr != nil && it.News != "" {
			return tea.Batch(show, q.markReviewed(it))
		}
		return show
	case "f":
		if it.Kind == prItem || it.Agent == "" {
			q.say("No open agent session to reply to", cOverlay)
			return nil
		}
		q.feedback = &reply{key: it.Key, session: it.Session, block: it.Block}
	case "x":
		if !it.pending() {
			q.say(it.Key+" has nothing waiting for you", cOverlay)
			return nil
		}
		return q.markReviewed(it)
	case "K":
		if it.Kind == prItem {
			q.say("A PR has no agent session to close", cOverlay)
			return nil
		}
		if it.Agent == "" {
			return q.hide(it)
		}
		// Twice: it ends the agent and whatever else runs in the session.
		if q.confirmKill != it.Session {
			q.confirmKill = it.Session
			warn := ""
			if it.working() {
				warn = " It is still working."
			}
			q.say("K again closes "+it.Key+"'s session."+warn, cYellow)
			return nil
		}
		q.confirmKill = ""
		session, key := it.Session, it.Key
		q.say("Closing "+key+"'s session…", cSubtext)
		kill := func() tea.Msg {
			if err := rex.kill(session); err != nil {
				return queueStatusMsg{text: "Closing " + key + "'s session: " + err.Error(), color: cRed}
			}
			return queueStatusMsg{text: "✓ Closed " + key + "'s session", color: cGreen}
		}
		// Poll right after, so the row moves to closed now rather than on the next tick.
		return tea.Sequence(kill, pollQueue)
	}
	return nil
}

func (q *queueModel) feedbackInput(msg tea.KeyPressMsg) tea.Cmd {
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
		q.say("Sending to "+r.key+"…", cSubtext)
		return func() tea.Msg {
			if err := sendToAgent(r.session, r.block, text); err != nil {
				return queueStatusMsg{text: "Reply to " + r.key + ": " + err.Error(), color: cRed}
			}
			return queueStatusMsg{text: "✓ Sent to " + r.key, color: cGreen}
		}
	default:
		if text, back, ok := editText(q.feedback.text, q.feedback.back, msg); ok {
			q.feedback.text, q.feedback.back = text, back
		}
	}
	return nil
}
