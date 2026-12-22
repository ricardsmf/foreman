package queue

// What an agent's status line shows of the queue. Claude Code runs the status line's command on
// every turn and every few seconds, so the command reads two files and calls nothing: the state,
// for the dispatch its pane belongs to, and the glance, which the board keeps as its queue changes.

import (
	"cmp"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/paths"
)

// A Glance is the part of the queue a status line shows.
type Glance struct {
	// Pid is the foreman whose queue wrote it, or At when the block's upkeep did, which has no
	// process that stays. Once that one is gone, or At is older than GlanceKept, nothing keeps the
	// file, and it is read as no glance at all.
	Pid int       `json:"pid,omitempty"`
	At  time.Time `json:"at,omitzero"`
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

// GlanceKept is how long a glance with no process behind it is believed: many polls of the block.
const GlanceKept = 2 * time.Minute

// Kept is whether something still keeps the glance.
func (g Glance) Kept(now time.Time) bool {
	return g.Pid != 0 && PidRuns(g.Pid) || now.Sub(g.At) < GlanceKept
}

func GlanceFile() string { return filepath.Join(filepath.Dir(paths.StateFile), "glance.json") }

// GlanceOf is the glance of the queue's items, as the foreman pid writes it.
func GlanceOf(items []Item, prs []github.Pr, pid int) Glance {
	g := Glance{Pid: pid, Prs: map[string]GlancePr{}}
	rows := map[string]Item{}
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
		if p, ok := eventlog.PrOn(prs, it.Dir); ok {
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
