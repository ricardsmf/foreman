package queue

// What the queue lists: an item for each dispatched agent, each open PR of mine and each that asks
// for my review, in the group that says what it waits on.

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"foreman/internal/evidence"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/place"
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
	Owed                  // someone else's PR that asks for my review
	Working               // an agent still working
	Waiting               // a PR of mine that waits on someone else: reviewers, CI, the PR under it
	Idle                  // an agent with an open session and nothing new for me
	Closed                // an agent whose session is closed
)

// A QueueItem is one dispatched agent, or an open PR, mine or one that asks for my review.
type Item struct {
	Kind    ItemKind
	Group   Group
	Key     string
	Title   string
	Agent   string     // the agent's reported state, "" when its session is closed, or Unreachable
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
	// Stage is how far its change has come, and Next what brings it further, "" to do for nothing.
	Stage Stage
	Next  Step
	// OnPr is the open PR of mine on the agent's branch, and InPr that PR's key while it holds the
	// agent's work: that is there to review, so its report no longer waits on me.
	OnPr *github.Pr
	InPr string
	// Kept is why its worktree stayed when its PR ended (Dispatched.Kept).
	Kept string
	// Drafted is the page of the pending review its agent left on the PR, "" for none.
	Drafted string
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
	Oracles []evidence.Oracle
	// Asks is what its report asks me, "" for nothing.
	Asks string
	// Sig is what the item showed; marking it reviewed holds until it shows something else.
	Sig string
}

// Unreachable stands for the state of an agent whose host doesn't answer: it may still be running there.
const Unreachable = "unreachable"

// stopped starts the Sig of an agent that asks or failed.
const stopped = "stopped "

// on puts the item on its open session: the agent's state, its pane, what it says it is doing or
// waits for, and the ports the session listens on.
func (it *Item) on(s rex.Session) {
	it.Agent, it.Session, it.Block, it.Doing, it.Waits, it.Ports = s.State, s.ID, s.Block, s.Msg, s.Kind, s.Ports
}

// DismissKey is the item's key in State.Dismissed. A review agent and its PR share a key, so the
// PR's is prefixed: marking one reviewed mustn't overwrite the other's mark.
func (it Item) DismissKey() string {
	if it.Kind == PrItem {
		return PrDismissKey(it.Key)
	}
	return it.Key
}

func PrDismissKey(key string) string { return "pr:" + key }

func (it Item) Review() bool { return state.IsReview(it.Key) }

// Pending is whether the item waits on me: it asks something, has a report to read or asks for my
// review.
func (it Item) Pending() bool {
	return it.Group == NeedsYou || it.Group == ToReview || it.Group == Owed
}

// Urgent is whether the item is blocked on me rather than done: an agent that asks or failed.
func (it Item) Urgent() bool {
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

// asksReview is whether the PR is someone else's that asks for my review now, a draft aside.
func asksReview(p github.Pr) bool { return p.Requested && !p.Mine && !p.Draft }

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

// QueueItems builds the list from the state file, the open Rex sessions and the open PRs: every
// dispatched agent, whatever its state, every open PR of mine, by what it waits on, and those that
// ask for my review. Within a group, by repo, then newest report first, and my PRs by ticket and
// stack.
func Items(s state.State, sessions []rex.Session, prs []github.Pr) []Item {
	var items []Item
	stacks := StackOrder(prs)
	reviewing := map[string]bool{}
	// By PR: whether every agent whose work it holds has finished, and the agent now fixing its CI.
	finished, fixing := map[string]bool{}, map[string]string{}
	for key, d := range s.Dispatched {
		it := Item{Kind: AgentItem, Key: key, Title: d.Title, Session: d.Session, Dir: d.Dir, Kept: d.Kept, Drafted: d.Drafted, Host: d.Host}
		if rs, ok := rex.FindSession(rex.SessionsOn(sessions, d.Host), key, d.Session); ok {
			it.on(rs)
		} else if d.Hidden {
			continue
		} else if d.Session != "" && rex.Unreachable(d.Host) {
			it.Agent = Unreachable
		}
		ev := state.EvidenceDir(key)
		if st, err := os.Stat(filepath.Join(ev, "report.md")); err == nil {
			it.Report, it.When = filepath.Join(ev, "report.md"), st.ModTime()
		}
		media, captures := evidence.Evidence(ev)
		for _, p := range media {
			if slices.Contains(evidence.VideoExt, strings.ToLower(filepath.Ext(p))) {
				it.Videos++
			} else {
				it.Shots++
			}
		}
		it.Shots += len(captures)
		headline, asks := evidence.Outcome(it.Report)
		it.Asks = asks
		// Not the state itself: closing a finished agent's session shouldn't bring its report back. Nor
		// the report's time, which every rewrite moves, but for an agent stopped on a prompt: what its
		// pane asks isn't in the report, so what the agent says of it counts too.
		it.Sig = evidence.OutcomeSig(headline, asks)
		if it.Urgent() {
			it.Sig = fmt.Sprintf(stopped+"%d %s %s %q", it.When.Unix(), it.Agent, it.Waits, it.Doing)
		}
		repo, _, head := place.Of(d).Work(key, d)
		it.Oracles = evidence.ReadOracles(key, repo, head)
		reviewed := evidence.Told(s.Dismissed[key], it.Sig)
		if it.Stage, it.OnPr = StageOf(key, d, it.Oracles, prs); it.Stage.inPr() && it.OnPr != nil {
			it.InPr = it.OnPr.Key
		}
		if it.OnPr != nil {
			it.Next = nextOf(it, stacks[it.OnPr.Key].Parent).of(it.OnPr.Key)
		} else {
			it.Next = nextOf(it, nil).of("")
		}
		if it.Next.Do == StepBuild {
			it.Next = it.Next.of(it.Sig)
		}
		switch {
		case it.Urgent() && !reviewed:
			it.Group = NeedsYou
		case it.Agent == "working":
			it.Group = Working
		// What it asks waits on me wherever its work is.
		case it.Report != "" && !reviewed && (it.InPr == "" || it.Asks != ""):
			it.Group = ToReview
		case it.Agent != "":
			it.Group = Idle
		default:
			it.Group = Closed
		}
		if it.InPr != "" {
			before, more := finished[it.InPr]
			finished[it.InPr] = (before || !more) && it.Report != "" && it.Asks == "" && !it.Urgent() && it.Agent != "working"
		}
		if it.OnPr != nil && it.OnPr.CI == "failed" && it.OnPr.Head == d.CIAsked && it.Agent == "working" {
			fixing[it.OnPr.Key] = key
		}
		reviewing[key] = it.Review() && (it.Group == Working || it.Pending())
		items = append(items, it)
	}
	for _, p := range prs {
		if asksReview(p) {
			it := Item{Kind: PrItem, Group: Owed, Key: p.Key, Title: p.Summary, Pr: &p, When: p.Since,
				Wait: p.Assignee + " asks", Sig: "asked " + p.Since.UTC().Format(time.RFC3339)}
			// A review drafted before I was asked again was for what the PR was then.
			if d := s.Dispatched[p.Key]; d.Drafted != "" && !p.Since.After(d.DraftedAt) {
				it.Drafted, it.Wait = d.Drafted, "draft to submit"
			}
			// Its agent's row stands for it while that one works or has something for me. Marked, it is
			// left out until my review is asked for again: it isn't mine to follow.
			if !reviewing[p.Key] && s.Dismissed[it.DismissKey()] != it.Sig {
				items = append(items, it)
			}
			continue
		}
		if !p.Mine {
			continue
		}
		st := stacks[p.Key]
		it := Item{Kind: PrItem, Key: p.Key, Title: p.Summary, Pr: &p, When: p.Since, Order: st.Order}
		it.Group, it.Wait = PrWait(p, st.Parent)
		it.Next = prNext(p, st.Parent).of("")
		if it.Stage = InReview; p.Draft {
			it.Stage = PrDraft
		}
		// Its agent's report doesn't wait on me once its work is in a PR, so the draft it opened does.
		ready := it.Next.Do == StepReady && finished[p.Key]
		if ready {
			it.Wait = "draft to mark ready"
		}
		if fixing[p.Key] != "" {
			it.Group, it.Next = Waiting, Step{}
			it.Wait += ", " + fixing[p.Key] + " is on it"
		}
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
			it.Group, it.News = ToReview, p.News
		case it.Group == Waiting && ready:
			it.Group = ToReview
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
	slices.SortFunc(items, func(a, b Item) int {
		if d := int(a.Group) - int(b.Group); d != 0 {
			return d
		}
		// Who has waited longest for my review comes first, whatever the repo.
		if a.Group == Owed {
			return cmp.Or(a.When.Compare(b.When), strings.Compare(a.Key, b.Key))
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

// PassedStops are the agents at work again after a stop I marked reviewed. That mark was for what they
// asked then: kept, it would hide the same kind of prompt the next time.
func PassedStops(s state.State, items []Item) []string {
	var out []string
	for _, it := range items {
		if it.Kind == AgentItem && it.Agent == "working" && strings.HasPrefix(s.Dismissed[it.Key], stopped) {
			out = append(out, it.Key)
		}
	}
	return out
}

// StaleDismissals are the dismissed keys that can't show again: neither a dispatched ticket or
// review nor one of my PRs still blocked on me, approved, a draft or with news, nor one that asks for my review. Without pruning, every PR I ever dismissed stays
// in the state file. Called only after a successful PR load, so a failed one prunes nothing.
func StaleDismissals(s state.State, prs []github.Pr) []string {
	var out []string
	for key := range s.Dismissed {
		if pr, ok := strings.CutPrefix(key, "pr:"); ok {
			if slices.ContainsFunc(prs, func(p github.Pr) bool {
				return p.Key == pr && (queuedPr(p) || p.Mine && p.Draft || p.News != "" || asksReview(p))
			}) {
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
func ItemLabel(it Item) (string, string) {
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

func itemState(it Item) (string, string) {
	if it.Kind == PrItem {
		what := cmp.Or(it.Wait, it.Pr.Status)
		if it.News != "" {
			what = "new: " + it.News
		}
		switch it.Group {
		case NeedsYou:
			return tui.Fg(tui.Red, "✗"), tui.Fg(tui.Red, what)
		case ToReview:
			return tui.Fg(tui.Green, "✓"), tui.Fg(tui.Green, what)
		}
		return tui.Fg(tui.Overlay, "○"), tui.Fg(tui.Overlay, what)
	}
	what := "done"
	switch it.Stage {
	case Built, Checked:
		what = it.Stage.String()
	case ToScope:
		what = "scope to approve"
	}
	if it.Review() {
		what = "reviewed"
	}
	if it.Drafted != "" {
		what = "review drafted"
	}
	if it.Report == "" {
		what = "no report"
	}
	// Its work is in a PR of mine, which the queue lists: the row says which.
	if _, n, ok := strings.Cut(it.InPr, "#"); ok {
		what = "in #" + n
	}
	if it.Asks != "" {
		what = "has a question"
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
