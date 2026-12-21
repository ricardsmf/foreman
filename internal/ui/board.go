package ui

// The board: my Jira tickets, or the open PRs, a row each over a detail pane. Its keys are in
// board_input.go, its screen in board_view.go, and the form a dispatch from it takes in form.go.

import (
	"cmp"
	"context"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/core"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/tui"
)

// Row is a ticket or a PR in the board's common shape.
type Row struct {
	Key, Summary, Status, Category, Assignee string
	Pr                                       *github.Pr
	Issue                                    *jira.Issue
}

// isMine is whether the row is my ticket or my PR.
// ShowJiraLog puts a line Jira logs, as it connects or signs in through the browser, on the
// board's status line until something replaces it.
func ShowJiraLog(line string) {
	Prog.Send(StatusMsg{strings.ReplaceAll(line, "\n", " "), tui.Yellow, true})
}

func (r Row) isMine() bool {
	if r.Pr != nil {
		return r.Pr.Mine
	}
	return r.Issue != nil && r.Issue.Mine
}

func issueRow(i jira.Issue) Row {
	return Row{i.Key, i.Summary, i.Status, i.Category, i.Assignee, nil, &i}
}

func prRow(p github.Pr) Row {
	return Row{p.Key, p.Summary, p.Status, p.Category, p.Assignee, &p, nil}
}

type ViewKind int

const (
	tickets ViewKind = iota
	Prs
)

// How long a background call may take before the board gives up on it. Jira searches page
// through up to 500 tickets; a PR load runs a git command per repo and up to five GraphQL pages.
const (
	refreshInterval = 5 * time.Minute
	agentsInterval  = 5 * time.Second
)

// Messages from background work.
type (
	loadedMsg struct {
		which     ViewKind
		rows      []Row
		truncated bool // Jira or GitHub had more than the board loads
		err       error
	}
	detailTickMsg struct{ seq int }
	detailMsg     struct {
		key   string
		lines []string
		ok    bool
	}
	StatusMsg struct {
		text  string
		color color.Color
		// progress lines come from a running dispatch; a load finishing doesn't clear other text.
		sticky bool
	}
	dispatchedMsg struct {
		text string
		err  error
	}
	refreshTickMsg struct{}
	agentsTickMsg  struct{}
	agentsMsg      struct {
		states map[string]string // nil when listing the sessions failed
		state  state.State
	}
	// formRowMsg carries a requested ticket the board hadn't loaded.
	formRowMsg struct {
		row Row
		err error
	}
	editedMsg struct {
		text string
		err  error
	}
)

type Board struct {
	Jira  *jira.Jira
	Jql   string
	Title string

	width, height int
	Tab           ViewKind
	issues        []Row
	truncated     bool // the search matched more than jira.MaxIssues tickets
	prs           []Row
	prsLoaded     bool
	prsTruncated  bool   // the repos have more than github.MaxPrs open PRs
	PrFilter      string // "all" | "requested" | "mine"
	cursor, top   int
	query         string
	queryBack     int // the filter's cursor, in runes from its end
	Mine          bool
	assignee      *string // nil = everyone, "" = unassigned
	// Views with a load in flight. PRs load in the background from the start, so each view tracks its own.
	InFlight     map[ViewKind]bool
	LastLoad     map[ViewKind]time.Time
	status       string
	StatusColor  color.Color
	statusSticky bool
	statusAt     time.Time // when the status line was set: it clears after statusTTL
	help         bool      // the list of keys is showing
	helpScroll   int
	theme        tui.Theme
	// reading is how far the reading pane is open on the row under the cursor: 0, the brief,
	// or the whole text, which detailScroll scrolls.
	reading      int
	unfocused    bool // the queue has the keys: the board draws no cursor
	detailScroll int
	Details      map[string][]string // nil value = loading
	DetailOK     map[string]bool     // the cached detail is the real thing, not an error
	detailSeq    int
	State        state.State
	Agents       map[string]string // Rex session ID or label → reported agent state
	Repos        []string
	form         *form
	cleanup      *core.CleanupView
	picker       *picker        // the selected ticket's status or assignee being changed
	me           *jira.JiraUser // the signed-in user, once the assignee picker has asked Jira
}

func (m *Board) loading() bool { return m.InFlight[m.Tab] }

func (m *Board) say(text string, c color.Color) {
	m.status, m.StatusColor, m.statusSticky, m.statusAt = text, c, false, time.Now()
}

// statusTTL is how long a status line stays: an error long enough to be seen on coming back to
// the pane, a warning long enough to act on, anything else a glance.
func statusTTL(c color.Color) time.Duration {
	switch c {
	case tui.Red:
		return time.Minute
	case tui.Yellow:
		return 20 * time.Second
	}
	return 10 * time.Second
}

// expireStatus clears a status line past its time. One that says something is under way ("…")
// stays until its result replaces it, as does any line while a load or a dispatch runs.
func (m *Board) expireStatus() {
	busy := len(m.InFlight) > 0 || (m.form != nil && m.form.busy) || (m.picker != nil && m.picker.busy) ||
		(m.cleanup != nil && m.cleanup.Busy) || strings.HasSuffix(m.status, "…")
	if m.status != "" && !busy && time.Since(m.statusAt) > statusTTL(m.StatusColor) {
		m.say("", tui.Overlay)
	}
}

func (m *Board) rows() []Row {
	if m.Tab == Prs {
		return m.prs
	}
	return m.issues
}

func (m *Board) reload(which ViewKind) tea.Cmd {
	if m.InFlight[which] {
		return nil
	}
	m.InFlight[which] = true
	jc, jql := m.Jira, m.Jql
	return func() tea.Msg {
		if which == Prs {
			list, truncated, err := github.OpenPrs()
			rows := make([]Row, len(list))
			for n, p := range list {
				rows[n] = prRow(p)
			}
			return loadedMsg{which, rows, truncated, err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
		defer cancel()
		list, truncated, err := jc.Issues(ctx, jql)
		rows := make([]Row, len(list))
		for n, i := range list {
			rows[n] = issueRow(i)
		}
		return loadedMsg{which, rows, truncated, err}
	}
}

func (m *Board) assignees() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range m.rows() {
		if !seen[r.Assignee] {
			seen[r.Assignee] = true
			out = append(out, r.Assignee)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		if a == "" {
			return -1
		}
		if b == "" {
			return 1
		}
		return jira.LocaleCompare(a, b)
	})
	return out
}

func (m *Board) visible() []Row {
	return filterRows(m.rows(), m.query, m.PrFilter, m.Mine, m.assignee)
}

// filterRows keeps the rows that pass the view's filters and contain every word of the query.
func filterRows(rows []Row, query, prFilter string, mine bool, assignee *string) []Row {
	words := strings.Fields(strings.ToLower(query))
	var out []Row
	for _, r := range rows {
		if r.Pr != nil {
			if (prFilter == "requested" && !r.Pr.Requested) || (prFilter == "mine" && !r.Pr.Mine) {
				continue
			}
		} else if mine && !r.isMine() {
			continue
		}
		if assignee != nil && r.Assignee != *assignee {
			continue
		}
		hay := strings.ToLower(fmt.Sprintf("%s %s %s %s", r.Key, r.Status, cmp.Or(r.Assignee, "unassigned"), r.Summary))
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(hay, w) }) {
			out = append(out, r)
		}
	}
	return out
}

func (m *Board) current() (Row, bool) {
	items := m.visible()
	m.cursor = max(0, min(m.cursor, len(items)-1))
	if len(items) == 0 {
		return Row{}, false
	}
	return items[m.cursor], true
}

// scheduleDetail debounces loading the selected row's detail, so scrolling through the list doesn't fetch every row.
func (m *Board) scheduleDetail() tea.Cmd {
	row, ok := m.current()
	if !ok || m.form != nil || m.cleanup != nil {
		return nil
	}
	if _, cached := m.Details[row.Key]; cached {
		return nil
	}
	m.detailSeq++
	seq := m.detailSeq
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return detailTickMsg{seq} })
}

func (m *Board) fetchDetail(row Row) tea.Cmd {
	m.Details[row.Key] = nil
	jc := m.Jira
	return func() tea.Msg {
		var md string
		var err error
		if row.Pr != nil {
			var v github.PrView
			if v, err = github.ViewPr(*row.Pr); err == nil {
				md = github.PrMarkdown(*row.Pr, v)
			}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
			defer cancel()
			md, err = jc.Detail(ctx, row.Key)
		}
		if err != nil {
			return detailMsg{row.Key, []string{tui.Fg(tui.Red, fmt.Sprintf("Failed to load %s: %v", row.Key, err))}, false}
		}
		return detailMsg{row.Key, strings.Split(md, "\n"), true}
	}
}

var Prog *tea.Program

// pollAgents reads the agents' states and the state file: the queue and any other board write it
// too. The states come from Rex's events while they arrive, which costs no call.
func pollAgents() tea.Msg {
	states, err := rex.AgentStates()
	if err != nil {
		states = nil
	}
	return agentsMsg{states, state.Load()}
}

func (m *Board) Init() tea.Cmd {
	return tea.Batch(m.reload(tickets), m.reload(Prs), pollAgents, agentsTick(), tui.RequestTheme(),
		tea.Tick(refreshInterval, func(time.Time) tea.Msg { return refreshTickMsg{} }))
}

// agentsTick schedules the next poll. Only agentsTickMsg reschedules it: extra polls (focus, a
// dispatch) must not each start another loop.
func agentsTick() tea.Cmd {
	return tea.Tick(agentsInterval, func(time.Time) tea.Msg { return agentsTickMsg{} })
}

// refreshStale reloads the views whose data is older than the refresh interval.
func (m *Board) refreshStale() tea.Cmd {
	var cmds []tea.Cmd
	for _, v := range []ViewKind{tickets, Prs} {
		if time.Since(m.LastLoad[v]) >= refreshInterval {
			cmds = append(cmds, m.reload(v))
		}
	}
	return tea.Batch(cmds...)
}

func (m *Board) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.theme.Take(msg) {
		return m, nil
	}
	if cmd, ok := m.pickerUpdate(msg); ok {
		return m, cmd
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case loadedMsg:
		delete(m.InFlight, msg.which)
		if msg.err != nil {
			name := "Tickets"
			if msg.which == Prs {
				name = "PRs"
			}
			m.say(fmt.Sprintf("%s: %v", name, msg.err), tui.Red)
			break
		}
		m.LastLoad[msg.which] = time.Now()
		prev, had := m.current()
		if msg.which == Prs {
			m.prs, m.prsLoaded, m.prsTruncated = msg.rows, true, msg.truncated
		} else {
			m.issues, m.truncated = msg.rows, msg.truncated
		}
		// A reload reorders the rows; without this the cursor ends up on another ticket.
		if had && msg.which == m.Tab {
			if n := slices.IndexFunc(m.visible(), func(r Row) bool { return r.Key == prev.Key }); n >= 0 {
				m.cursor = n
			} else {
				m.detailScroll = 0
			}
		}
		// PR keys hold a `#`, ticket keys don't: keep the other view's cached details.
		for key := range m.Details {
			if strings.Contains(key, "#") == (msg.which == Prs) {
				delete(m.Details, key)
				delete(m.DetailOK, key)
			}
		}
		// Clear the previous error or "loading" note, but not a dispatch's result or progress.
		if msg.which == m.Tab && !m.statusSticky {
			m.say("", tui.Overlay)
			switch {
			case msg.truncated && msg.which == Prs:
				m.say(fmt.Sprintf("Showing the first %d open PRs; the rest aren't loaded", github.MaxPrs), tui.Yellow)
			case msg.truncated:
				m.say(fmt.Sprintf("Showing the first %d tickets; narrow the JQL to see the rest", jira.MaxIssues), tui.Yellow)
			}
		}
		if msg.which == tickets {
			return m, tea.Batch(m.scheduleDetail(), m.dropFinished())
		}
	case detailTickMsg:
		if msg.seq != m.detailSeq || m.form != nil {
			return m, nil
		}
		if row, ok := m.current(); ok {
			if _, cached := m.Details[row.Key]; !cached {
				return m, m.fetchDetail(row)
			}
		}
		return m, nil
	case detailMsg:
		m.Details[msg.key] = msg.lines
		if msg.ok {
			m.DetailOK[msg.key] = true
		} else {
			delete(m.DetailOK, msg.key)
		}
	case StatusMsg:
		m.say(msg.text, msg.color)
		m.statusSticky = msg.sticky
	case dispatchedMsg:
		if msg.err != nil {
			if m.form != nil {
				m.form.busy = false
			}
			m.say(msg.err.Error(), tui.Red)
		} else {
			m.State = state.Load()
			m.form = nil
			m.say(msg.text, tui.Green)
		}
		m.statusSticky = true
		return m, tea.Batch(pollAgents, m.scheduleDetail())
	case refreshTickMsg:
		next := tea.Tick(refreshInterval, func(time.Time) tea.Msg { return refreshTickMsg{} })
		return m, tea.Batch(next, m.refreshStale())
	case tea.FocusMsg:
		// Coming back to the board after a while: show what changed since.
		return m, tea.Batch(m.refreshStale(), pollAgents)
	case agentsTickMsg:
		m.expireStatus()
		return m, tea.Batch(pollAgents, agentsTick())
	case rex.EventMsg:
		return m, pollAgents
	case agentsMsg:
		m.State = msg.state
		if msg.states != nil {
			m.Agents = msg.states
		}
		return m, nil
	case formRowMsg:
		if msg.err != nil {
			m.say(msg.err.Error(), tui.Red)
			break
		}
		m.openRequested(msg.row)
	case editedMsg:
		if msg.err != nil {
			m.say("Editor: "+msg.err.Error(), tui.Red)
		} else if m.form != nil {
			m.form.context = msg.text
		}
	case core.CleanupMsg:
		m.openCleanup(msg)
	case core.CleanedMsg:
		m.State = state.Load()
		m.cleanup = nil
		done := fmt.Sprintf("Removed %d worktrees", msg.Removed)
		if msg.Forgotten > 0 {
			done += fmt.Sprintf(", forgot %d dispatches without one", msg.Forgotten)
		}
		if len(msg.Errs) > 0 {
			m.say(done+"; "+strings.Join(msg.Errs, "; "), tui.Red)
		} else {
			m.say("✓ "+done, tui.Green)
		}
		m.statusSticky = true
	case tea.PasteMsg:
		m.paste(msg.Content)
		return m, m.scheduleDetail()
	case tea.KeyPressMsg:
		if m.help {
			m.help = tui.HelpInput(msg, &m.helpScroll)
			return m, nil
		}
		var cmd tea.Cmd
		switch {
		case m.cleanup != nil:
			cmd = m.cleanupInput(msg)
		case m.form != nil:
			cmd = m.formInput(msg)
		case m.picker != nil:
			cmd = m.pickerInput(msg)
		default:
			cmd = m.boardInput(msg)
		}
		return m, tea.Batch(cmd, m.scheduleDetail())
	}
	return m, m.scheduleDetail()
}
