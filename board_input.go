package main

// The board's keys.

import (
	"slices"

	tea "charm.land/bubbletea/v2"
)

func (m *model) boardInput(msg tea.KeyPressMsg) tea.Cmd {
	current, ok := m.current()
	move := func(to int) { m.cursor, m.detailScroll = max(0, to), 0 }
	text := msg.Key().Text
	switch k := msg.String(); {
	case k == "esc" && m.reading > 0:
		m.reading, m.detailScroll = 0, 0
	case k == "esc":
		if m.query == "" {
			return tea.Quit
		}
		m.query, m.queryBack = "", 0
	// → reads the row where the filter's cursor has nowhere to go, and ← goes back.
	case k == "right" && m.queryBack == 0 && ok:
		m.reading, m.detailScroll = min(readAll, m.reading+1), 0
	case k == "left" && m.reading > 0:
		m.reading, m.detailScroll = m.reading-1, 0
	case k == "ctrl+c":
		return tea.Quit
	case k == "up" || k == "ctrl+p":
		move(m.cursor - 1)
	case k == "down" || k == "ctrl+n":
		move(m.cursor + 1)
	case k == "pgup":
		move(m.cursor - 10)
	case k == "pgdown":
		move(m.cursor + 10)
	case (k == "ctrl+u" || k == "ctrl+d") && m.reading != readAll:
		m.reading, m.detailScroll = readAll, 0
	case k == "ctrl+u":
		m.detailScroll -= 10
	case k == "ctrl+d":
		m.detailScroll += 10
	case k == "tab":
		m.reading = 0
		m.view = 1 - m.view
		m.assignee, m.query, m.queryBack = nil, "", 0
		move(0)
		m.saveView()
		if m.view == prs && !m.prsLoaded {
			return m.reload(prs) // the startup load failed
		}
	case k == "ctrl+o":
		if m.view == prs {
			m.prFilter = map[string]string{"all": "requested", "requested": "mine", "mine": "all"}[m.prFilter]
		} else {
			m.mine = !m.mine
		}
		m.assignee = nil
		move(0)
		m.saveView()
	case k == "ctrl+a":
		list := append([]*string{nil}, ptrs(m.assignees())...)
		at := slices.IndexFunc(list, func(s *string) bool {
			return (s == nil && m.assignee == nil) || (s != nil && m.assignee != nil && *s == *m.assignee)
		})
		m.assignee = list[(at+1)%len(list)]
		m.mine = false
		move(0)
	case k == "ctrl+b":
		if ok {
			url := site + "/browse/" + current.Key
			if current.Pr != nil {
				url = current.Pr.URL
			}
			return func() tea.Msg {
				if err := browse(url); err != nil {
					return statusMsg{"Opening " + url + ": " + firstLine(err.Error()), cRed, false}
				}
				return nil
			}
		}
	case k == "ctrl+r":
		return m.reload(m.view)
	case k == "ctrl+s":
		if !ok {
			break
		}
		session := m.state.Dispatched[m.agentKey(current.Key)].Session
		if session == "" || m.agents[session] == "" {
			m.say("No open agent session for "+current.Key, cOverlay)
			break
		}
		return func() tea.Msg {
			if err := rex.show(session); err != nil {
				return statusMsg{"Switching to " + current.Key + "'s session: " + err.Error(), cRed, false}
			}
			return nil
		}
	case k == "ctrl+x":
		return m.findCleanup()
	case k == "ctrl+w":
		return m.openPicker(pickStatus)
	case k == "ctrl+y":
		return m.openPicker(pickAssignee)
	case k == "ctrl+t":
		m.openTaskForm()
	case k == "enter":
		if ok {
			m.openForm(current)
		}
	case text == "?" && m.query == "":
		m.help = true
	default:
		// The filter is a text field for every key the board doesn't use itself.
		if query, back, ok := editText(m.query, m.queryBack, msg); ok {
			if query != m.query {
				move(0)
			}
			m.query, m.queryBack = query, back
		}
	}
	return nil
}

// saveView records the view and the filter for the board's next start.
func (m *model) saveView() {
	view := &BoardView{Prs: m.view == prs, Mine: m.mine, PrFilter: m.prFilter}
	m.state, _ = updateState(func(s *State) { s.Board = view })
}

func ptrs(ss []string) []*string {
	out := make([]*string, len(ss))
	for n := range ss {
		out[n] = &ss[n]
	}
	return out
}

func dropLast(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}
