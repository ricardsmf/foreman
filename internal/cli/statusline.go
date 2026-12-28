package cli

// foreman statusline: the queue's glance in an agent's status line, from the state and the glance
// file alone.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"foreman/internal/queue"
	"foreman/internal/state"
	"foreman/internal/tui"
)

// RunStatusline is `foreman statusline`, the command of a dispatched Claude Code's status line.
// stdin is what Claude Code hands such a command: JSON that names the directory it started in.
func RunStatusline(stdin io.Reader, out io.Writer) error {
	var in struct {
		Cwd       string `json:"cwd"`
		Workspace struct {
			ProjectDir string `json:"project_dir"`
			CurrentDir string `json:"current_dir"`
		} `json:"workspace"`
	}
	if b, err := io.ReadAll(stdin); err == nil {
		_ = json.Unmarshal(b, &in)
	}
	// Where it started, not where the agent has since moved to: the worktree is the dispatch's.
	dir := cmp.Or(in.Workspace.ProjectDir, in.Workspace.CurrentDir, in.Cwd)
	if dir == "" {
		dir, _ = os.Getwd()
	}
	// No dispatch is no error: the line then says only what waits on me.
	key, _ := askerKey(state.Load(), os.Getenv("REX_BLOCK"), dir)
	if line := statusLine(key, ReadGlance()); line != "" {
		fmt.Fprintln(out, line)
	}
	return nil
}

// ReadGlance is the glance an open block keeps, nil when none is open.
func ReadGlance() *queue.Glance {
	b, err := os.ReadFile(queue.GlanceFile())
	if err != nil {
		return nil
	}
	var g queue.Glance
	if json.Unmarshal(b, &g) != nil || !g.Kept(time.Now()) {
		return nil
	}
	return &g
}

// statusLine is the line: the dispatch, its stage while no PR holds its work, the PR on its branch with what that waits on, and how
// much else waits on me. Red and green mean what they do in the queue.
func statusLine(key string, g *queue.Glance) string {
	var parts []string
	if key != "" {
		parts = append(parts, key)
	}
	if g == nil {
		return strings.Join(parts, " · ")
	}
	own := []string{key}
	if stage := g.Stages[key]; stage != "" && key != "" {
		parts = append(parts, stage)
	}
	if p, ok := g.Prs[key]; ok && key != "" {
		own = append(own, queue.PrDismissKey(p.Key))
		text := fmt.Sprintf("#%d %s", p.Number, p.Says)
		switch p.Group {
		case queue.NeedsYou:
			text = tui.Fg(tui.Red, text)
		case queue.ToReview:
			text = tui.Fg(tui.Green, text)
		}
		parts = append(parts, text)
	}
	others := func(keys []string) int {
		n := 0
		for _, k := range keys {
			if !slices.Contains(own, k) {
				n++
			}
		}
		return n
	}
	var waits []string
	if n := others(g.Needs); n == 1 {
		waits = append(waits, tui.Fg(tui.Red, "1 needs you"))
	} else if n > 1 {
		waits = append(waits, tui.Fg(tui.Red, fmt.Sprintf("%d need you", n)))
	}
	if n := others(g.Review); n > 0 {
		waits = append(waits, tui.Fg(tui.Green, fmt.Sprintf("%d to review", n)))
	}
	if len(waits) > 0 {
		parts = append(parts, "elsewhere "+strings.Join(waits, ", "))
	}
	return strings.Join(parts, " · ")
}

// paneKey is the dispatch whose agent's recorded pane is block, "" for none.
func paneKey(s state.State, block string) string {
	if block == "" {
		return ""
	}
	for key, d := range s.Dispatched {
		if d.Session != "" && s.Panes[d.Session] == block {
			return key
		}
	}
	return ""
}

// askerKey is the dispatch whose agent runs in the pane block, which Rex names in REX_BLOCK, else
// the one whose directory holds cwd. By the pane first: a ticket's agent and the one fixing its PR
// may share a worktree.
func askerKey(s state.State, block, cwd string) (string, error) {
	if key := paneKey(s, block); key != "" {
		return key, nil
	}
	cwd = filepath.Clean(cwd)
	for key, d := range s.Dispatched {
		if cwd == d.Dir || strings.HasPrefix(cwd, d.Dir+string(filepath.Separator)) {
			return key, nil
		}
	}
	return "", errors.New("not a dispatched agent's session or worktree; pass --key")
}
