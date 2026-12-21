package core

// What the queue lists: an item for each dispatched agent and each open PR of mine, in the group
// that says what it waits on.

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/tui"
)

type ItemKind int

const (
	AgentItem ItemKind = iota
	PrItem
)

// A Group is where an item sits in the list, most urgent first.
type Group int

const (
	NeedsYou Group = iota // an agent that asks something or failed, a PR of mine that's blocked
	ToReview              // a finished agent's report I haven't marked reviewed, an approved PR of mine
	Working               // an agent still working
	Waiting               // a PR of mine that waits on someone else: reviewers, CI, the PR under it
	Idle                  // an agent with an open session and nothing new for me
	Closed                // an agent whose session is closed
)

// A QueueItem is one dispatched agent, or one of my open PRs.
type QueueItem struct {
	Kind    ItemKind
	Group   Group
	Key     string
	Title   string
	Agent   string     // the agent's reported state, "" when its session is closed
	Doing   string     // what the agent says it is doing, when it reports that
	Session string     // the open session's ID, else the recorded one
	Block   string     // the agent's pane in that session, "" when it is closed
	Waits   string     // what a blocked agent says it waits for: permission, question or auth
	Ports   []rex.Port // what the programs in its session listen on
	Dir     string     // the worktree, on Host when it has one
	Host    string     // the agent host it runs on, "" for this machine
	Repo    string     // the repo it works in, by its main checkout's directory name; "" for none
	Report  string     // report.md's path, "" when the agent wrote none
	When    time.Time
	Shots   int // images and terminal captures
	Videos  int
	Pr      *github.Pr
	// InPr is the open PR of mine whose head is the commit the agent's worktree is on: its work is
	// there to review, so its report no longer waits on me.
	InPr string
	// Kept is why its worktree stayed when its PR ended (Dispatched.Kept).
	Kept string
	// News is what someone else did on a PR that I haven't marked seen, which lifts it to review.
	News string
	// Wait is what a PR waits on, in a few words, and On the PR of mine it is stacked on, "" for
	// none. Under marks a PR listed right under that one's stack, where its row drops what its
	// title repeats of the title above. Order is its place among my PRs, stacks kept together.
	Wait  string
	On    string
	Under string
	Order int
	// Oracles are the checks the agent recorded with foreman oracle, as each stands.
	Oracles []Oracle
	// Sig is what the item showed; marking it reviewed holds until this changes.
	Sig string
	// Fold marks the row that stands for the closed agents while they are folded, and counts them.
	Fold int
}

// on puts the item on its open session: the agent's state, its pane, what it says it is doing or
// waits for, and the ports the session listens on.
func (it *QueueItem) on(s rex.Session) {
	it.Agent, it.Session, it.Block, it.Doing, it.Waits, it.Ports = s.State, s.ID, s.Block, s.Msg, s.Kind, s.Ports
}

// DismissKey is the item's key in State.Dismissed. A review agent and its PR share a key, so the
// PR's is prefixed: marking one reviewed mustn't overwrite the other's mark.
func (it QueueItem) DismissKey() string {
	if it.Kind == PrItem {
		return PrDismissKey(it.Key)
	}
	return it.Key
}

func PrDismissKey(key string) string { return "pr:" + key }

// reviewKey is whether key is a review's: a PR's, which a fix's holds too.
func reviewKey(key string) bool { return strings.Contains(key, "#") && !state.IsFix(key) }

func (it QueueItem) Review() bool { return reviewKey(it.Key) }

func (it QueueItem) Working() bool { return it.Group == Working }

// Pending is whether the item waits on me: it asks something or has a report to read.
func (it QueueItem) Pending() bool { return it.Group == NeedsYou || it.Group == ToReview }

// Urgent is whether the item is blocked on me rather than done: an agent that asks or failed.
func (it QueueItem) Urgent() bool {
	if it.Kind == PrItem {
		return it.Group == NeedsYou
	}
	return it.Agent == "blocked" || it.Agent == "error"
}

// queuedPr is whether the PR waits on me: mine and blocked, or mine and approved (the board files
// an approved PR whose CI isn't running under Done).
func queuedPr(p github.Pr) bool {
	return p.Mine && (p.Category == "Blocked" || p.Category == "Done")
}

// A stacked is one of my PRs' place among them: stacks together, each PR after the one it is
// stacked on.
type stacked struct {
	Order  int
	Parent *github.Pr // the PR of mine whose branch it merges into, nil when its base is no PR of mine
}

// StackOrder places my PRs: a ticket's together, a stack from its bottom up.
func StackOrder(prs []github.Pr) map[string]stacked {
	var mine []github.Pr
	for _, p := range prs {
		if p.Mine {
			mine = append(mine, p)
		}
	}
	slices.SortFunc(mine, func(a, b github.Pr) int {
		return cmp.Or(strings.Compare(github.JiraKey(a, nil), github.JiraKey(b, nil)), a.Number-b.Number, strings.Compare(a.Key, b.Key))
	})
	parents := map[string]*github.Pr{}
	for n, p := range mine {
		for m, o := range mine {
			if n != m && p.Base != "" && o.Branch == p.Base && o.Repo == p.Repo {
				parents[p.Key] = &mine[m]
				break
			}
		}
	}
	out := map[string]stacked{}
	var place func(p github.Pr)
	place = func(p github.Pr) {
		if _, done := out[p.Key]; done {
			return
		}
		out[p.Key] = stacked{len(out), parents[p.Key]}
		for _, c := range mine {
			if on := parents[c.Key]; on != nil && on.Key == p.Key {
				place(c)
			}
		}
	}
	for _, p := range mine {
		if parents[p.Key] == nil {
			place(p)
		}
	}
	// Branches that merge into each other have no bottom: listed as they come.
	for _, p := range mine {
		place(p)
	}
	return out
}

// PrWait is where my PR sits in the queue and what it waits on, in the few words its row has:
// me, under needs you or review, or someone else, under waiting. on is the PR it is stacked on.
func PrWait(p github.Pr, on *github.Pr) (Group, string) {
	switch {
	case p.CI == "failed":
		return NeedsYou, "✗ " + Listed(p.Failing, 1)
	case p.Draft:
		return Waiting, "draft"
	case p.Conflict:
		return NeedsYou, "conflicts with " + p.Base
	case p.Review == "changes":
		return NeedsYou, "changes requested"
	case p.Review == "approved" && p.CI == "running":
		return Waiting, "approved, CI running"
	case p.Review == "approved" && on != nil:
		return Waiting, fmt.Sprintf("approved, after #%d", on.Number)
	case p.Review == "approved":
		return ToReview, "ready to merge"
	case p.Threads == 1:
		return NeedsYou, "1 thread to answer"
	case p.Threads > 1:
		return NeedsYou, fmt.Sprintf("%d threads to answer", p.Threads)
	case p.CI == "running":
		return Waiting, "CI running"
	case p.Needs != "":
		// A status says which rule asks for the reviews, then what is missing, and on which commit:
		// the row has room for what is missing.
		_, needs, ok := cutLast(p.Needs, ": ")
		if !ok {
			needs = p.Needs
		}
		return Waiting, onCommit.ReplaceAllString(needs, "")
	case len(p.Reviewers) == 0:
		return Waiting, "no reviewer asked"
	}
	return Waiting, "with " + Listed(p.Reviewers, 1)
}

// onCommit is a status naming the commit it speaks of, which the PR's row has no use for.
var onCommit = regexp.MustCompile(` on [0-9a-f]{7,40}\b`)

// PrHolding is the open PR of mine that holds the dispatch's work: its branch is the one the agent
// works on, in the same repo, and its head the commit the agent has reached, so nothing of it is
// still unpushed. Where those are is the dispatch's place's to say.
func PrHolding(prs []github.Pr, key string, d state.Dispatched) string {
	repo, branch, head := PlaceOf(d).Work(key, d)
	if p, ok := prOnBranch(prs, repo, branch); ok && head != "" && p.Head == head {
		return p.Key
	}
	return ""
}

// prOn is the open PR of mine on the branch checked out in dir, in the same repo.
func prOn(prs []github.Pr, dir string) (github.Pr, bool) {
	branch, _ := git.WorktreeHead(dir)
	return prOnBranch(prs, git.MainCheckout(dir), branch)
}

// prOnBranch is the open PR of mine on branch in the repo whose main checkout is repo.
func prOnBranch(prs []github.Pr, repo, branch string) (github.Pr, bool) {
	if branch == "" || repo == "" {
		return github.Pr{}, false
	}
	for _, p := range prs {
		if p.Mine && p.Branch == branch && p.Checkout != "" && (filepath.Clean(p.Checkout) == repo || paths.SamePath(p.Checkout, repo)) {
			return p, true
		}
	}
	return github.Pr{}, false
}

// cutLast cuts s around the last sep.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// Listed is the first n of names, and how many more there are.
func Listed(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s +%d", strings.Join(names[:n], ", "), len(names)-n)
}

// SharedLead is how much of title repeats above's start, cut back to a word's start: a stack's
// titles differ in their ends. Under 12 bytes isn't worth dropping.
func SharedLead(above, title string) int {
	n := 0
	for n < len(above) && n < len(title) && above[n] == title[n] {
		n++
	}
	for n > 0 && n < len(title) && (!utf8.RuneStart(title[n]) || title[n-1] != ' ') {
		n--
	}
	if n < 12 || n >= len(title) {
		return 0
	}
	return n
}

// QueueItems builds the list from the state file, the open Rex sessions and my PRs: every
// dispatched agent, whatever its state, and every open PR of mine, by what it waits on. Within a
// group, by repo, then newest report first, and my PRs by ticket and stack.
func QueueItems(s state.State, sessions []rex.Session, prs []github.Pr) []QueueItem {
	var items []QueueItem
	for key, d := range s.Dispatched {
		it := QueueItem{Kind: AgentItem, Key: key, Title: d.Title, Session: d.Session, Dir: d.Dir, Kept: d.Kept, Host: d.Host}
		if rs, ok := rex.FindSession(rex.SessionsOn(sessions, d.Host), key, d.Session); ok {
			it.on(rs)
		} else if d.Hidden {
			continue
		}
		ev := state.EvidenceDir(key)
		if st, err := os.Stat(filepath.Join(ev, "report.md")); err == nil {
			it.Report, it.When = filepath.Join(ev, "report.md"), st.ModTime()
		}
		media, captures := Evidence(ev)
		for _, p := range media {
			if slices.Contains(videoExt, strings.ToLower(filepath.Ext(p))) {
				it.Videos++
			} else {
				it.Shots++
			}
		}
		it.Shots += len(captures)
		// Not the state itself: closing a finished agent's session shouldn't bring its report back.
		it.Sig = fmt.Sprintf("%t %d", it.Urgent(), it.When.Unix())
		it.Oracles = ReadOracles(key)
		reviewed := s.Dismissed[key] == it.Sig
		if !it.Review() {
			it.InPr = PrHolding(prs, key, d)
		}
		switch {
		case it.Urgent() && !reviewed:
			it.Group = NeedsYou
		case it.Agent == "working":
			it.Group = Working
		case it.Report != "" && !reviewed && it.InPr == "":
			it.Group = ToReview
		case it.Agent != "":
			it.Group = Idle
		default:
			it.Group = Closed
		}
		items = append(items, it)
	}
	stacks := StackOrder(prs)
	for _, p := range prs {
		if !p.Mine {
			continue
		}
		st := stacks[p.Key]
		it := QueueItem{Kind: PrItem, Key: p.Key, Title: p.Summary, Pr: &p, When: p.Since, Order: st.Order}
		it.Group, it.Wait = PrWait(p, st.Parent)
		if st.Parent != nil {
			it.On = st.Parent.Key
		}
		it.Sig = p.Status + " " + it.Wait
		if p.News != "" {
			it.Sig += " " + p.NewsAt.UTC().Format(time.RFC3339)
		}
		switch reviewed := s.Dismissed[PrDismissKey(p.Key)] == it.Sig; {
		// Marked reviewed, it waits with the rest until what it waits on changes or someone writes on it.
		case reviewed:
			it.Group = Waiting
		// What someone did on a PR that waits on others is mine to read.
		case it.Group == Waiting && p.News != "":
			it.Group, it.News = ToReview, "new: "+p.News
		}
		items = append(items, it)
	}
	// Within a group, a repo's items together, the repo with the newest item first.
	type run struct {
		g    Group
		repo string
	}
	newest := map[run]time.Time{}
	for i := range items {
		it := &items[i]
		it.Repo = git.RepoOf(it.Key, it.Dir)
		if r := (run{it.Group, it.Repo}); it.When.After(newest[r]) {
			newest[r] = it.When
		}
	}
	slices.SortFunc(items, func(a, b QueueItem) int {
		if d := int(a.Group) - int(b.Group); d != 0 {
			return d
		}
		if d := newest[run{b.Group, b.Repo}].Compare(newest[run{a.Group, a.Repo}]); d != 0 {
			return d
		}
		if d := strings.Compare(a.Repo, b.Repo); d != 0 {
			return d
		}
		// Agents that ask before my PRs.
		if d := int(a.Kind) - int(b.Kind); d != 0 {
			return d
		}
		if d := a.Order - b.Order; d != 0 {
			return d
		}
		if d := b.When.Compare(a.When); d != 0 {
			return d
		}
		return strings.Compare(a.Key, b.Key)
	})
	// A PR right under its stack's rows says only what its title adds to the one it is stacked on.
	for n := range items {
		it := &items[n]
		if it.On == "" || n == 0 {
			continue
		}
		for m := n - 1; m >= 0 && items[m].Kind == PrItem && items[m].Group == it.Group && items[m].Repo == it.Repo; m-- {
			if items[m].Key == it.On {
				it.Under = items[m].Title
				break
			}
		}
	}
	return items
}

// SessionFixes are the keys whose open session, found by its label, is no longer the one
// recorded. Recording its ID lets the board find it too.
func SessionFixes(s state.State, sessions []rex.Session) map[string]string {
	fixes := map[string]string{}
	for key, d := range s.Dispatched {
		if rs, ok := rex.FindSession(sessions, key, d.Session); ok && rs.ID != d.Session {
			fixes[key] = rs.ID
		}
	}
	return fixes
}

// StaleDismissals are the dismissed keys that can't show again: neither a dispatched ticket or
// review nor one of my PRs still blocked on me or approved. Without pruning, every PR I ever dismissed stays
// in the state file. Called only after a successful PR load, so a failed one prunes nothing.
func StaleDismissals(s state.State, prs []github.Pr) []string {
	var out []string
	for key := range s.Dismissed {
		if pr, ok := strings.CutPrefix(key, "pr:"); ok {
			if slices.ContainsFunc(prs, func(p github.Pr) bool { return p.Key == pr && queuedPr(p) }) {
				continue
			}
		} else if _, ok := s.Dispatched[key]; ok {
			continue
		}
		out = append(out, key)
	}
	return out
}

// ItemLabel is the item's coloured mark and its state, with the agent host it runs on.
func ItemLabel(it QueueItem) (string, string) {
	mark, what := itemState(it)
	switch {
	case it.Host == "":
	case rex.Unreachable(it.Host):
		what += tui.Fg(tui.Red, " · "+it.Host+" unreachable")
	default:
		what += tui.Fg(tui.Overlay, " · "+it.Host)
	}
	return mark, what
}

func itemState(it QueueItem) (string, string) {
	if it.Kind == PrItem {
		what := cmp.Or(it.News, it.Wait, it.Pr.Status)
		switch it.Group {
		case NeedsYou:
			return tui.Fg(tui.Red, "✗"), tui.Fg(tui.Red, what)
		case ToReview:
			return tui.Fg(tui.Green, "✓"), tui.Fg(tui.Green, what)
		}
		return tui.Fg(tui.Overlay, "○"), tui.Fg(tui.Overlay, what)
	}
	what := "done"
	if it.Review() {
		what = "reviewed"
	}
	if it.Report == "" {
		what = "no report"
	}
	// Its work is in a PR of mine, which the queue lists: the row says which.
	if _, n, ok := strings.Cut(it.InPr, "#"); ok {
		what = "in #" + n
	}
	// Its PR is over, but its worktree stayed: the row says why, as ^x does.
	if it.Kept != "" {
		what = "worktree kept: " + it.Kept
	}
	switch {
	case it.Agent == "working":
		return tui.Fg(tui.Yellow, "●"), tui.Fg(tui.Yellow, "working")
	case it.Agent == "blocked" && it.Waits == "auth":
		return tui.Fg(tui.Red, "●"), tui.Fg(tui.Red, "needs a sign-in")
	case it.Agent == "blocked":
		return tui.Fg(tui.Red, "●"), tui.Fg(tui.Red, "asks you")
	case it.Agent == "error":
		return tui.Fg(tui.Red, "●"), tui.Fg(tui.Red, "failed")
	case it.Group == ToReview && it.Agent == "":
		return tui.Fg(tui.Green, "✓"), tui.Fg(tui.Green, what) + tui.Fg(tui.Overlay, " (closed)")
	case it.Group == ToReview:
		return tui.Fg(tui.Green, "✓"), tui.Fg(tui.Green, what)
	case it.Group == Idle:
		return tui.Fg(tui.Green, "○"), tui.Fg(tui.Overlay, what)
	}
	return tui.Fg(tui.Overlay, "◇"), tui.Fg(tui.Overlay, what)
}
