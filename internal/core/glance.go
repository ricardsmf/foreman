package core

// What an agent's status line shows of the queue. Claude Code runs the status line's command on
// every turn and every few seconds, so the command reads two files and calls nothing: the state,
// for the dispatch its pane belongs to, and the glance, which the board keeps as its queue changes.

import (
	"cmp"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/shell"
)

// A Glance is the part of the queue a status line shows.
type Glance struct {
	// Pid is the foreman whose queue wrote it. Once that one is gone nothing keeps the file, and
	// it is read as no glance at all.
	Pid int `json:"pid"`
	// Needs and Review are the items under needs you and under review, by dismissKey.
	Needs  []string `json:"needs,omitempty"`
	Review []string `json:"review,omitempty"`
	// Prs maps a dispatch to the open PR of mine on the branch its worktree is on.
	Prs map[string]GlancePr `json:"prs,omitempty"`
}

type GlancePr struct {
	Key    string `json:"key"`
	Number int    `json:"number"`
	// Says is what the PR waits on, or what someone else last did on it.
	Says  string `json:"says"`
	Group Group  `json:"group"`
}

func GlanceFile() string { return filepath.Join(filepath.Dir(paths.StateFile), "glance.json") }

// GlanceOf is the glance of the queue's items, as the foreman pid writes it.
func GlanceOf(items []QueueItem, prs []github.Pr, pid int) Glance {
	g := Glance{Pid: pid, Prs: map[string]GlancePr{}}
	rows := map[string]QueueItem{}
	for _, it := range items {
		if it.Kind == PrItem {
			rows[it.Key] = it
		}
		switch it.Group {
		case NeedsYou:
			g.Needs = append(g.Needs, it.DismissKey())
		case ToReview:
			g.Review = append(g.Review, it.DismissKey())
		}
	}
	for _, it := range items {
		if it.Kind != AgentItem || it.Dir == "" {
			continue
		}
		if p, ok := prOn(prs, it.Dir); ok {
			row := rows[p.Key]
			g.Prs[it.Key] = GlancePr{Key: p.Key, Number: p.Number, Says: cmp.Or(strings.TrimPrefix(row.News, "new: "), row.Wait), Group: row.Group}
		}
	}
	return g
}

var (
	GlanceMu  sync.Mutex
	GlanceSeq atomic.Int64
)

// PidRuns is whether the process with that pid still runs.
var PidRuns = func(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// claudeSettings is what a dispatched Claude Code takes over my own settings: foreman's status
// line, run again every few seconds, since what waits elsewhere changes while the agent sits idle.
func claudeSettings() string {
	foreman := "'" + strings.ReplaceAll(shell.Which("foreman"), "'", `'\''`) + "'"
	b, _ := json.Marshal(map[string]any{"statusLine": map[string]any{
		"type": "command", "command": foreman + " statusline", "refreshInterval": statusLineEvery,
	}})
	return string(b)
}

// statusLineEvery is how often, in seconds, Claude Code runs the status line again by itself.
const statusLineEvery = 10
