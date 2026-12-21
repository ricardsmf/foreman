package main

// The full list of keys, which ? opens over either side.

import (
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// A helpKey is a line of the key list: a key and what it does, or with no key, a heading.
type helpKey struct{ key, what string }

var boardHelp = []helpKey{
	{"", "The list"},
	{"↑↓  ^p ^n", "pick a row; pgup and pgdn move ten"},
	{"type, paste", "filter: every word must match"},
	{"esc", "close the reading pane, clear the filter, then quit"},
	{"tab", "tickets or open PRs"},
	{"^o", "mine (PRs: review requested, mine, everyone)"},
	{"^a", "cycle the assignee (PRs: the author)"},
	{"→", "read the row: its brief, then its whole text (where the filter has nothing to the cursor's right)"},
	{"←", "back from the whole text to the brief, then to the list"},
	{"^u  ^d", "scroll the description's whole text"},
	{"^r", "reload"},
	{"", "The row"},
	{"enter", "dispatch an agent on it (PRs: a review, or a fix)"},
	{"^s", "go to its agent's Rex session"},
	{"^b", "open it in a browser beside the board"},
	{"^w", "set the ticket's status"},
	{"^y", "set the ticket's assignee"},
	{"", "Anywhere"},
	{"^t", "a task: work with no ticket or PR"},
	{"^x", "clean up the worktrees of finished work"},
	{"?", "this list, while the filter is empty"},
	{"^l", "the queue"},
	{"^z", "the board alone, or beside the queue"},
	{"", "Marks"},
	{"◆", "dispatched: red waiting for you or failed, yellow working, grey idle or done"},
	{"◇", "dispatched, its session closed"},
}

var queueHelp = []helpKey{
	{"", "The list"},
	{"↑↓  j k", "pick a row"},
	{"space  →", "read the row: its brief, then its whole text, which space scrolls"},
	{"←  esc", "back to the brief; close the reading pane"},
	{"^u  ^d", "scroll the whole text"},
	{"c", "show or fold the closed agents"},
	{"^r", "reload"},
	{"tab", "the next view: the queue, today, the stats"},
	{"q", "close the queue: the board alone (^z brings it back beside it)"},
	{"^l", "the board"},
	{"^z", "the queue alone, or beside the board"},
	{"", "The row"},
	{"enter", "go to the agent's session; resume a closed agent"},
	{"f", "type a reply into the agent's pane"},
	{"y  n", "on an agent that waits on a prompt: press enter, or esc, in its pane"},
	{"x", "mark reviewed: it moves up again with something new"},
	{"d", "the worktree's diff"},
	{"r", "review that diff in codiff beside the agent; m there sends it your comments"},
	{"m", "on a PR that conflicts: have its agent merge the base in, or open the form for a fix that does"},
	{"t", "on a PR with review threads to answer: have its agent address them, or open the form for a fix that does"},
	{"v", "show the evidence in a browser beside the board"},
	{"p", "open a port the agent's session listens on in a browser beside the board; again for the next"},
	{"o", "open the ticket or PR in a browser beside the board"},
	{"O", "open the ticket or PR in the system browser"},
	{"K K", "close the agent's session, or drop a closed agent from the queue"},
	{"?", "this list"},
	{"", "Today"},
	{"enter", "go to the agent's session; on a ticket up next, the board's dispatch form"},
	{"o  O", "open the ticket or PR beside the board, or in the system browser"},
	{"", "Stats"},
	{"←→  h l", "count today, the last 7 days or the last 30"},
	{"g", "a row per dispatch, or per repo"},
}

// renderHelp is the full list of keys, which the footer has no room for, scrolled to *scroll.
func renderHelp(title string, keys []helpKey, width, h int, scroll *int) []string {
	var out []string
	keyW := 0
	for _, k := range keys {
		keyW = max(keyW, ansi.StringWidth(k.key))
	}
	for _, k := range keys {
		if k.key == "" {
			out = append(out, "", fg(cSubtext, k.what))
			continue
		}
		for n, l := range wrap(k.what, width-keyW-4) {
			key := ""
			if n == 0 {
				key = k.key
			}
			out = append(out, "  "+fg(cSubtext, fit(key, keyW))+"  "+fg(cOverlay, l))
		}
	}
	rows := max(0, h-2)
	shown := window(out[1:], scroll, rows)
	head := []string{bold(title) + fg(cOverlay, "  keys"), divider(width, *scroll, rows, len(out)-1)}
	return append(head, shown...)
}

// helpInput scrolls the list of keys, and says whether it stays up: any other key closes it.
func helpInput(msg tea.KeyPressMsg, scroll *int) bool {
	switch msg.String() {
	case "up", "k", "ctrl+p":
		*scroll--
	case "down", "j", "ctrl+n":
		*scroll++
	case "pgup", "ctrl+u":
		*scroll -= 10
	case "pgdown", "ctrl+d", "space":
		*scroll += 10
	default:
		*scroll = 0
		return false
	}
	return true
}
