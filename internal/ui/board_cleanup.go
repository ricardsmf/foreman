package ui

// The board's cleanup list (^x): the dispatches whose work is over, picked and removed from the board.
// Package cleanup finds and removes them.

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/cleanup"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/state"
	"foreman/internal/tui"
)

// cleanup.DropFinished runs after the tickets load, when Jira is known to answer.
func (m *Board) dropFinished() tea.Cmd {
	jc := m.Jira
	listed := map[string]string{}
	for _, r := range m.issues {
		listed[r.Key] = r.Category
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
		defer cancel()
		cleanup.NoteTicketsDone(ctx, jc, listed)
		keys := cleanup.DropFinished(ctx, jc)
		if len(keys) == 0 {
			return nil
		}
		return StatusMsg{text: "Dropped " + strings.Join(keys, ", ") + " from the queue: done, merged or closed. ^x cleans up the worktrees", color: tui.Subtext}
	}
}

func (m *Board) openCleanup(msg cleanup.Msg) {
	m.State = state.Load()
	if msg.Err != nil {
		m.say("Checking worktrees: "+msg.Err.Error(), tui.Red)
		return
	}
	unchecked := ""
	if n := len(msg.Failed); n > 0 {
		unchecked = fmt.Sprintf("Couldn't check %d of the dispatched worktrees: %s", n, msg.Failed[0])
	}
	if len(msg.Candidates) == 0 {
		if unchecked != "" {
			m.say(unchecked, tui.Red)
		} else {
			m.say("No worktrees to clean up: every dispatched ticket, PR and task is still open", tui.Green)
		}
		return
	}
	v := &cleanup.View{Items: msg.Candidates, Picked: map[int]bool{}}
	for n, c := range v.Items {
		v.Picked[n] = cleanup.DefaultPicked(c)
	}
	m.cleanup = v
	m.say(unchecked, tui.Red)
}

func (m *Board) cleanupInput(msg tea.KeyPressMsg) tea.Cmd {
	v := m.cleanup
	if v.Busy {
		return nil
	}
	switch msg.String() {
	case "esc":
		m.cleanup = nil
	case "ctrl+c":
		return tea.Quit
	case "up", "ctrl+p":
		v.Cursor = max(0, v.Cursor-1)
	case "down", "ctrl+n":
		v.Cursor = min(len(v.Items)-1, v.Cursor+1)
	case "space":
		v.Picked[v.Cursor] = !v.Picked[v.Cursor]
	case "a":
		all := true
		for n := range v.Items {
			all = all && v.Picked[n]
		}
		for n := range v.Items {
			v.Picked[n] = !all
		}
	case "enter":
		return m.removeWorktrees()
	}
	return nil
}

// findCleanup checks every dispatch. Those whose directory is gone are discarded on the way: the
// worktree was removed by hand, and nothing lists their report any more.
func (m *Board) findCleanup() tea.Cmd {
	jc, state, agents := m.Jira, m.State, m.Agents
	m.say("Checking dispatched worktrees…", tui.Subtext)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
		defer cancel()
		return cleanup.Candidates(ctx, jc, state, agents)
	}
}

func (m *Board) renderCleanup(width, h int) []string {
	v := m.cleanup
	out := []string{m.header("clean up worktrees"), "",
		tui.Bold("Dispatches whose ticket is done, PR is closed, or task's session is closed"),
		tui.Fg(tui.Surface, strings.Repeat("─", width))}
	for n, c := range v.Items {
		mark := " "
		if n == v.Cursor {
			mark = tui.Fg(tui.Mauve, "▌")
		}
		box := tui.Fg(tui.Overlay, "[ ]")
		if v.Picked[n] {
			box = tui.Fg(tui.Green, "[x]")
		}
		var notes []string
		notes = append(notes, c.Reason)
		if c.Main {
			notes = append(notes, "checkout stays")
		}
		if c.Scratch {
			notes = append(notes, "no repo: its scratch directory")
		}
		if c.Dirty {
			notes = append(notes, tui.Fg(tui.Red, "uncommitted changes"))
		}
		if c.Kept != "" {
			notes = append(notes, tui.Fg(tui.Yellow, "kept: "+c.Kept))
		}
		if c.Agent != "" {
			color := tui.Overlay
			if cleanup.AgentActive(c.Agent) {
				color = tui.Yellow
			}
			notes = append(notes, tui.Fg(color, "agent "+c.Agent))
		}
		name := paths.Tilde(c.Dir)
		if n == v.Cursor {
			name = tui.Bold(name)
		}
		line := mark + box + " " + tui.Fit(name, max(10, width/2)) + "  " + tui.Fg(tui.Subtext, c.Key) + "  " + tui.Fg(tui.Overlay, strings.Join(notes, " · "))
		if n == v.Cursor {
			line = tui.Selected(line, width)
		}
		out = append(out, line)
	}
	return tui.Tall(out, h)
}

func (m *Board) removeWorktrees() tea.Cmd {
	v := m.cleanup
	var picked []cleanup.Candidate
	for n, c := range v.Items {
		if v.Picked[n] {
			picked = append(picked, c)
		}
	}
	if len(picked) == 0 {
		return nil
	}
	v.Busy = true
	return func() tea.Msg { return cleanup.RemoveCandidates(picked) }
}
