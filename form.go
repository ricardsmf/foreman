package main

// The dispatch form: the agent, the worktree, the method, the repo and the extra context a
// dispatch from the board takes, or the task itself for one with no ticket behind it.

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// The dispatch form's fields, in tab order. A PR has prFields: the agent, whether to fix it rather
// than review it, which takes the worktree's place, and the context.
const (
	fieldAgent = iota
	fieldWorktree
	fieldPoteto
	fieldRepo
	fieldContext
)

var (
	prFields     = []int{fieldAgent, fieldWorktree, fieldContext}
	noRepoFields = []int{fieldAgent, fieldPoteto, fieldRepo, fieldContext}
	allFields    = []int{fieldAgent, fieldWorktree, fieldPoteto, fieldRepo, fieldContext}
)

type form struct {
	row Row
	// task is a dispatch with no ticket or PR: the context field holds the task itself.
	task  bool
	field int
	agent int
	// agentPicked is set once I choose the agent by hand; until then it follows the repo.
	agentPicked bool
	worktree    bool
	poteto      bool
	fix         bool // a PR's: fix it on its branch instead of reviewing it
	repo        int
	repoQuery   string
	context     string
	contextBack int // the context's cursor, in runes from its end
	busy        bool
	// confirmed is set by the first enter on a row whose agent session is still open.
	confirmed bool
}

// noRepoChoice names the task form's last repo choice, "", which a query can filter to.
const noRepoChoice = "no repo"

// repoChoices are the repos the form's query matches; a task's end with "", no repo.
func (m *model) repoChoices() []string {
	q := ""
	if m.form != nil {
		q = strings.ToLower(m.form.repoQuery)
	}
	var out []string
	for _, r := range m.repos {
		if q == "" || strings.Contains(strings.ToLower(tilde(r)), q) {
			out = append(out, r)
		}
	}
	if m.form != nil && m.form.task && strings.Contains(noRepoChoice, q) {
		out = append(out, "")
	}
	return out
}

func (m *model) openForm(row Row) {
	m.form = &form{
		row:      row,
		worktree: true,
		repo:     max(0, slices.Index(m.repos, m.state.RepoByProject[project(row.Key)])),
	}
	m.followRepo()
}

// openTaskForm opens the form for a task, on the repo of the ticket under the cursor.
func (m *model) openTaskForm() {
	repo := 0
	if row, ok := m.current(); ok && row.Issue != nil {
		repo = max(0, slices.Index(m.repos, m.state.RepoByProject[project(row.Key)]))
	}
	m.form = &form{task: true, worktree: true, field: fieldContext, repo: repo}
	m.followRepo()
}

// formRepo is the main checkout the form would dispatch in: the PR's, or the picked repo; "" for
// a task with no repo, or no repo matching.
func (m *model) formRepo() string {
	f := m.form
	if f.row.Pr != nil {
		return f.row.Pr.Checkout
	}
	choices := m.repoChoices()
	if len(choices) == 0 {
		return ""
	}
	return choices[max(0, min(f.repo, len(choices)-1))]
}

// noRepoPicked is whether the form is on a task with no repo, which has no worktree to choose.
func (m *model) noRepoPicked() bool {
	return m.form.task && m.formRepo() == "" && len(m.repoChoices()) > 0
}

// formFields are the form's fields in tab order: a PR's, a task's with no repo, or a ticket's or
// task's in a repo.
func (m *model) formFields() []int {
	switch {
	case m.form.row.Pr != nil:
		return prFields
	case m.noRepoPicked():
		return noRepoFields
	}
	return allFields
}

// followRepo puts the form on its repo's default agent, unless I picked one.
func (m *model) followRepo() {
	if f := m.form; !f.agentPicked {
		want := defaultAgent(m.state, m.formRepo())
		f.agent = max(0, slices.IndexFunc(agents, func(a Agent) bool { return a.Label == want }))
	}
}

// requestForm opens the dispatch form on a ticket the queue asked for, loading the ticket when the
// board's search doesn't hold it.
func (m *model) requestForm(key string) tea.Cmd {
	if n := slices.IndexFunc(m.issues, func(r Row) bool { return r.Key == key }); n >= 0 {
		m.openRequested(m.issues[n])
		return nil
	}
	m.say("Loading "+key+"…", cSubtext)
	jira := m.jira
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), jiraTimeout)
		defer cancel()
		list, _, err := jira.issues(ctx, "key = "+key)
		if err == nil && len(list) == 0 {
			err = fmt.Errorf("%s isn't in Jira", key)
		}
		if err != nil {
			return formRowMsg{err: fmt.Errorf("%s: %w", key, err)}
		}
		return formRowMsg{row: issueRow(list[0])}
	}
}

// openRequested opens the form on a requested ticket, unless a dispatch is running from the form.
func (m *model) openRequested(row Row) {
	if m.form != nil && m.form.busy {
		m.say("A dispatch is running; "+row.Key+" waits until it ends, then press enter on its PR again", cYellow)
		return
	}
	m.cleanup = nil
	m.openForm(row)
	m.say("Dispatch "+row.Key+" from the queue", cSubtext)
}

// requestFix opens the dispatch form on a PR the queue asked a fix of, with what to fix written
// in, unless a dispatch is running from the form.
func (m *model) requestFix(p Pr, context string) {
	if m.form != nil && m.form.busy {
		m.say("A dispatch is running; "+p.Key+" waits until it ends, then press m on it again", cYellow)
		return
	}
	m.cleanup = nil
	m.openForm(prRow(p))
	m.form.fix, m.form.context = true, context
	m.say("No agent is on "+p.Branch+": enter dispatches a fix of "+p.Key, cSubtext)
}

func (m *model) submit() tea.Cmd {
	f := m.form
	choices := m.repoChoices()
	repo := ""
	if f.repo < len(choices) {
		repo = choices[f.repo]
	}
	if (f.row.Pr == nil && (f.repo >= len(choices) || repo == "" && !f.task)) || f.busy {
		return nil
	}
	if f.task && strings.TrimSpace(f.context) == "" {
		f.field = fieldContext
		m.say("Describe the task first", cYellow)
		return nil
	}
	key := f.row.Key
	if f.row.Pr != nil && f.fix {
		key = fixKey(key)
	}
	// A second agent would work in the first one's worktree, and the board would lose track of the first.
	if session := m.state.Dispatched[key].Session; session != "" && m.agents[session] != "" && !f.confirmed {
		f.confirmed = true
		m.say(fmt.Sprintf("%s's agent session is still open (%s); enter again starts a second agent", key, m.agents[session]), cYellow)
		m.statusSticky = true
		return nil
	}
	f.busy = true
	agent := agents[f.agent].Label
	isTicket, agentRepo := f.row.Issue != nil, m.formRepo()
	m.state, _ = updateState(func(s *State) {
		if isTicket {
			s.RepoByProject[project(f.row.Key)] = repo
		}
		s.AgentByRepo[agentRepo] = agent
	})
	progress := func(line string) { prog.Send(statusMsg{line, cSubtext, true}) }
	jira, row, task, worktree, poteto, fix, extra := m.jira, f.row, f.task, f.worktree, f.poteto, f.fix, strings.TrimSpace(f.context)
	ticket := ""
	if m.detailOK[row.Key] && row.Pr == nil {
		ticket = strings.Join(m.details[row.Key], "\n")
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), dispatchTimeout)
		defer cancel()
		var text string
		var err error
		switch {
		case task:
			text, err = dispatchTask(TaskDispatch{Repo: repo, Agent: agent, Worktree: worktree, Poteto: poteto, Task: extra}, progress)
			if err != nil {
				err = fmt.Errorf("task: %w", err)
			}
			return dispatchedMsg{text, err}
		case row.Pr != nil:
			text, err = dispatchPr(ctx, jira, PrDispatch{Pr: *row.Pr, Agent: agent, Context: extra, Fix: fix}, progress)
		default:
			text, err = dispatch(ctx, jira, Dispatch{Issue: *row.Issue, Agent: agent, Worktree: worktree, Poteto: poteto, Repo: repo, Context: extra, Ticket: ticket}, progress)
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", row.Key, err)
		}
		return dispatchedMsg{text, err}
	}
}

func (m *model) formInput(msg tea.KeyPressMsg) tea.Cmd {
	f := m.form
	if f.busy {
		return nil
	}
	k := msg.String()
	if k != "enter" {
		f.confirmed = false
	}
	text := msg.Key().Text
	left, right := k == "left", k == "right"
	isPr := f.row.Pr != nil
	switch {
	case k == "esc":
		m.form = nil
	case k == "ctrl+c":
		return tea.Quit
	case k == "enter":
		return m.submit()
	case k == "ctrl+e":
		f.field = fieldContext
		return editContext(f.context)
	case k == "tab" || (k == "down" && f.field != fieldRepo):
		fields := m.formFields()
		f.field = fields[(slices.Index(fields, f.field)+1)%len(fields)]
	case k == "shift+tab" || (k == "up" && f.field != fieldRepo):
		fields := m.formFields()
		f.field = fields[(slices.Index(fields, f.field)+len(fields)-1)%len(fields)]
	case f.field == fieldAgent && (left || right):
		if left {
			f.agent = (f.agent + len(agents) - 1) % len(agents)
		} else {
			f.agent = (f.agent + 1) % len(agents)
		}
		f.agentPicked = true
	case f.field == fieldWorktree && isPr && (k == "space" || left || right):
		f.fix = !f.fix
	case f.field == fieldWorktree && (k == "space" || left || right):
		f.worktree = !f.worktree
	case f.field == fieldPoteto && (k == "space" || left || right):
		f.poteto = !f.poteto
	case f.field == fieldRepo:
		switch {
		case left || k == "up":
			f.repo = max(0, f.repo-1)
		case right || k == "down":
			f.repo++
		case k == "backspace":
			f.repoQuery, f.repo = dropLast(f.repoQuery), 0
		case text != "":
			f.repoQuery, f.repo = f.repoQuery+text, 0
		}
		m.followRepo()
	case f.field == fieldContext:
		if k == "alt+enter" || k == "shift+enter" {
			f.context = insertText(f.context, f.contextBack, "\n")
		} else if context, back, ok := editText(f.context, f.contextBack, msg); ok {
			f.context, f.contextBack = context, back
		}
	}
	return nil
}

// paste adds pasted text to the field being typed in. It arrives as one PasteMsg, not as keys.
func (m *model) paste(text string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if f := m.form; f != nil && !f.busy {
		switch f.field {
		case fieldRepo:
			f.repoQuery, f.repo = f.repoQuery+strings.Join(strings.Fields(text), " "), 0
		case fieldContext:
			f.context = insertText(f.context, f.contextBack, text)
		}
		return
	}
	if m.cleanup == nil {
		m.query = insertText(m.query, m.queryBack, strings.Join(strings.Fields(text), " "))
		m.cursor, m.detailScroll = 0, 0
	}
}

// editContext opens the extra context in $VISUAL or $EDITOR, suspending the board while it runs.
func editContext(text string) tea.Cmd {
	f, err := os.CreateTemp("", "foreman-context-*.md")
	if err != nil {
		return func() tea.Msg { return editedMsg{err: err} }
	}
	path := f.Name()
	_, err = f.WriteString(text)
	_ = f.Close()
	if err != nil {
		_ = os.Remove(path)
		return func() tea.Msg { return editedMsg{err: err} }
	}
	editor := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "nvim")
	// Through the shell, so an editor with arguments ("code --wait") works.
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", path)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		defer func() { _ = os.Remove(path) }()
		if err != nil {
			return editedMsg{err: fmt.Errorf("%s: %w", editor, err)}
		}
		b, err := os.ReadFile(path)
		return editedMsg{text: strings.TrimRight(string(b), "\n"), err: err}
	})
}

func (m *model) renderForm(width, h int) []string {
	f := m.form
	verb := "dispatch"
	if f.row.Pr != nil {
		verb = "review"
		if f.fix {
			verb = "fix"
		}
	}
	header, heading := m.header(verb+" "+f.row.Key), bold(f.row.Key)+" "+fg(cSubtext, displayTitle(f.row.Summary))
	if f.task {
		header, heading = m.header("new task"), bold("New task")
		if repo := m.formRepo(); repo != "" {
			heading += fg(cOverlay, " in "+filepath.Base(repo))
		} else if len(m.repoChoices()) > 0 {
			heading += fg(cOverlay, " with "+noRepoChoice)
		}
	}
	return m.renderFormFields([]string{header, "", heading, fg(cSurface, strings.Repeat("─", width))}, width, h)
}

// formKeys are the dispatch form's.
func (m *model) formKeys() string {
	f := m.form
	if f.busy {
		return "dispatching…"
	}
	verb := "dispatch"
	if f.row.Pr != nil {
		verb = "review"
		if f.fix {
			verb = "fix"
		}
	}
	fieldKeys := []string{"←→ agent", "space toggle", "space toggle", "←→ repo", "type · alt+enter newline"}[f.field]
	return fmt.Sprintf("tab/↑↓ field · %s · ^e editor · enter %s · esc back", fieldKeys, verb)
}

// renderFormFields draws the form's fields under its heading, out.
func (m *model) renderFormFields(out []string, width, h int) []string {
	f := m.form
	isPr := f.row.Pr != nil
	label := func(n int, text string) string {
		if f.field == n {
			return fg(cMauve, "› "+text)
		}
		return "  " + text
	}
	radio := func(on bool) string {
		if on {
			return fg(cGreen, "●")
		}
		return fg(cOverlay, "○")
	}

	out = append(out, label(fieldAgent, bold("Agent")))
	for n, a := range agents {
		name := a.Label
		if n == f.agent {
			name = bold(name)
		}
		out = append(out, "    "+radio(n == f.agent)+" "+fit(name, 16)+fg(cOverlay, a.Note))
	}
	if repo := m.formRepo(); hasSkills(repo) {
		out = append(out, "    "+fg(cOverlay, filepath.Base(repo)+" ships Claude Code skills"))
	}
	option := func(n int, on bool, name, note string) string {
		mark, box := "    ", "[ ]"
		if f.field == n {
			mark = "  " + fg(cMauve, "› ")
		}
		if on {
			box = fg(cGreen, "[x]")
		}
		return mark + box + " " + name + " " + fg(cOverlay, note)
	}
	if isPr {
		p := f.row.Pr
		checkout := "    " + fg(cSubtext, tilde(fmt.Sprintf("%s-pr-%d", p.Checkout, p.Number))) + " " + fg(cOverlay, "(worktree at the PR head)")
		if f.fix {
			checkout = "    " + fg(cOverlay, "the worktree on ") + fg(cSubtext, p.Branch) + fg(cOverlay, ", else ") +
				fg(cSubtext, tilde(fmt.Sprintf("%s-fix-%d", p.Checkout, p.Number))) + " " + fg(cOverlay, "(a new one tracking origin's)")
		}
		out = append(out, "", "  "+bold("Options"),
			option(fieldWorktree, f.fix, "fix it", "(commit on its branch instead of reviewing: the review comments, or your context)"),
			"", "  "+bold("Checkout"), checkout)
	} else {
		out = append(out, "", "  "+bold("Options"))
		if !m.noRepoPicked() {
			out = append(out, option(fieldWorktree, f.worktree, "git worktree", "(isolated checkout, parallel-safe)"))
		}
		out = append(out, option(fieldPoteto, f.poteto, "poteto-mode", "(pstack playbooks and subagents: slower, more tokens)"), "")
		choices := m.repoChoices()
		f.repo = max(0, min(f.repo, len(choices)-1))
		filter := fg(cOverlay, "type to filter")
		if f.repoQuery != "" {
			filter = fg(cMauve, "/"+f.repoQuery)
		}
		out = append(out, label(fieldRepo, bold("Repo")+" "+filter))
		const rows = 6
		start := max(0, min(f.repo-2, len(choices)-rows))
		for n := start; n < min(len(choices), start+rows); n++ {
			on := n == f.repo
			name, note := tilde(choices[n]), ""
			if choices[n] == "" {
				name, note = noRepoChoice, " "+fg(cOverlay, "(a scratch directory, for a question or work outside the repos)")
			}
			if on {
				name = bold(name)
			} else {
				name = fg(cSubtext, name)
			}
			out = append(out, "    "+radio(on)+" "+name+note)
		}
		if len(choices) == 0 {
			out = append(out, fg(cRed, "    no repo matches"))
		}
	}
	if f.task {
		out = append(out, "", label(fieldContext, bold("Task")+" "+fg(cOverlay, "(its first line names it)")))
	} else {
		out = append(out, "", label(fieldContext, bold("Extra context")+" "+fg(cOverlay, "(optional)")))
	}
	if f.context != "" || f.field == fieldContext {
		text := f.context
		if f.field == fieldContext {
			text = cursorText(text, f.contextBack)
		}
		var lines []string
		for _, para := range strings.Split(text, "\n") {
			lines = append(lines, wrap(para, width-4)...)
		}
		// Keep the end, where the cursor is, in view when the text outgrows the screen.
		if room := max(2, h-len(out)); len(lines) > room {
			lines = append([]string{fg(cOverlay, fmt.Sprintf("… %d more lines", len(lines)-room+1))}, lines[len(lines)-room+1:]...)
		}
		for _, l := range lines {
			out = append(out, "    "+l)
		}
	} else if f.task {
		out = append(out, "    "+fg(cOverlay, "What to do: a change, a fix, a question to answer…"))
	} else if isPr && f.fix {
		out = append(out, "    "+fg(cOverlay, "What to fix; leave empty to address the unresolved review comments"))
	} else if isPr {
		out = append(out, "    "+fg(cOverlay, "What to focus on: risky areas, things you already know, questions to answer…"))
	} else {
		out = append(out, "    "+fg(cOverlay, "Anything the ticket doesn't say: approach, files to look at, constraints…"))
	}

	return tall(out, h)
}
