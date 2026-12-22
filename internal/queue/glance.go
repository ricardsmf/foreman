package queue

// What an agent's status line shows of the queue. Claude Code runs the status line's command on
// every turn and every few seconds, so the command reads two files and calls nothing: the state,
// for the dispatch its pane belongs to, and the glance, which the block's upkeep keeps.

import (
	"cmp"
	"path/filepath"
	"strings"
	"time"

	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/paths"
)

// A Glance is the part of the queue a status line shows.
type Glance struct {
	// At is when it was written. One older than GlanceKept is read as no glance at all: nothing keeps
	// it any more.
	At time.Time `json:"at,omitzero"`
	// Needs and Review are the items under needs you and under review, by dismissKey.
	Needs  []string `json:"needs,omitempty"`
	Review []string `json:"review,omitempty"`
	// Prs maps a dispatch to the open PR of mine on the branch its worktree is on.
	Prs map[string]GlancePr `json:"prs,omitempty"`
	// Stages maps a dispatch to how far its change has come, while no PR holds it.
	Stages map[string]string `json:"stages,omitempty"`
}

type GlancePr struct {
	Key    string `json:"key"`
	Number int    `json:"number"`
	// Says is what the PR waits on, or what someone else last did on it.
	Says  string `json:"says"`
	Group Group  `json:"group"`
}

// GlanceKept is how long a glance is believed: many polls of the block.
const GlanceKept = 2 * time.Minute

// Kept is whether something still keeps the glance.
func (g Glance) Kept(now time.Time) bool { return now.Sub(g.At) < GlanceKept }

func GlanceFile() string { return filepath.Join(filepath.Dir(paths.StateFile), "glance.json") }

// GlanceOf is the glance of the queue's items.
func GlanceOf(items []Item, prs []github.Pr) Glance {
	g := Glance{Prs: map[string]GlancePr{}, Stages: map[string]string{}}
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
		if it.Stage != NoStage && !it.Stage.inPr() {
			g.Stages[it.Key] = it.Stage.String()
		}
		if p, ok := eventlog.PrOn(prs, it.Dir); ok {
			row := rows[p.Key]
			g.Prs[it.Key] = GlancePr{Key: p.Key, Number: p.Number, Says: cmp.Or(strings.TrimPrefix(row.News, "new: "), row.Wait), Group: row.Group}
		}
	}
	return g
}
