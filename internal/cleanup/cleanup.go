package cleanup

// Cleaning up: the dispatches whose work is over, which ^x lists and foreman cleanup removes, each
// with its worktree, its session, its report and its evidence.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"foreman/internal/eventlog"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// A CleanupCandidate is a dispatch whose ticket is done, whose PR is closed, or a task whose
// agent's session is closed.
type Candidate struct {
	Key     string
	Dir     string
	Repo    string // the main checkout that owns the worktree
	Main    bool   // dispatched without a worktree: Dir is the main checkout, which stays
	Scratch bool   // a task with no repo: Dir is its scratch directory, removed whatever it holds
	Gone    bool   // Dir isn't there any more, so only the dispatch is left to forget
	Reason  string // "done", "merged", "closed", "session closed", "worktree gone"
	Dirty   bool   // uncommitted changes: git refuses to remove it
	Agent   string // the agent's reported state, if its session is still open
	Session string // the agent's Rex session label
	Kept    string // why AutoCleanup left its worktree when its PR ended
	Shared  string // another dispatch in the same worktree that isn't ready to go
}

type View struct {
	Items  []Candidate
	Picked map[int]bool
	Cursor int
	Busy   bool
}

// CleanupCandidates checks every dispatch against Jira, GitHub and its session. agents maps Rex
// session IDs to their reported states. It changes nothing.
func Candidates(ctx context.Context, jira *jira.Jira, state state.State, agents map[string]string) Msg {
	var failed []string
	var out []Candidate
	var mu sync.Mutex
	var wg sync.WaitGroup
	// Each check is a Jira or GitHub call plus a few git commands; a long-lived board can have
	// dozens, and all at once trip rate limits.
	slots := make(chan struct{}, cleanupWorkers)
	for key, d := range state.Dispatched {
		dir := d.Dir
		if d.Host != "" {
			// Its worktree is on the host: foreman cleanup KEY removes it there.
			continue
		}
		if !paths.Exists(dir) {
			c := Candidate{Key: key, Dir: dir, Gone: true, Reason: "worktree gone", Session: d.Session, Agent: agents[d.Session]}
			mu.Lock()
			out = append(out, c)
			mu.Unlock()
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			c, ok, err := Check(ctx, jira, key, d, agents[d.Session] != "")
			if err != nil {
				mu.Lock()
				failed = append(failed, key+": "+shell.FirstLine(err.Error()))
				mu.Unlock()
			}
			if !ok {
				return
			}
			c.Session, c.Kept = d.Session, d.Kept
			if s := agents[c.Session]; s != "" {
				c.Agent = s
			}
			mu.Lock()
			out = append(out, c)
			mu.Unlock()
		})
	}
	wg.Wait()
	noteShared(out, state)
	slices.SortFunc(out, func(a, b Candidate) int {
		return cmp.Or(strings.Compare(a.Dir, b.Dir), strings.Compare(a.Key, b.Key))
	})
	slices.Sort(failed)
	return Msg{out, failed, ctx.Err()}
}

// noteShared marks the candidates whose worktree another dispatch still needs, as a ticket's that a fix
// works in: they go together or not at all.
func noteShared(out []Candidate, s state.State) {
	ready := map[string]bool{}
	for _, c := range out {
		ready[c.Key] = DefaultPicked(c)
	}
	keys := slices.Sorted(maps.Keys(s.Dispatched))
	for n := range out {
		c := &out[n]
		if c.Main || c.Gone {
			continue
		}
		for _, k := range keys {
			if d := s.Dispatched[k]; k != c.Key && d.Host == "" && d.Dir == c.Dir && !ready[k] {
				c.Shared = k
				break
			}
		}
	}
}

// DefaultPicked is whether cleanup ticks the candidate unasked: a running agent, its own or
// another dispatch's, may still be writing there, git refuses a worktree with changes anyway, and
// one AutoCleanup kept is mine to look at first.
func DefaultPicked(c Candidate) bool {
	return !c.Dirty && !AgentActive(c.Agent) && c.Kept == "" && c.Shared == ""
}

const cleanupWorkers = 8

// discard forgets the dispatches and removes their reports and evidence, logging each as cleaned
// up by by, for the reason reasons gives by its key.
func discard(reasons map[string]string, by string) {
	if len(reasons) == 0 {
		return
	}
	keys := slices.Sorted(maps.Keys(reasons))
	was := map[string]state.Dispatched{}
	_, err := state.Update(func(s *state.State) {
		for _, k := range keys {
			was[k] = s.Dispatched[k]
		}
		forget(s, keys)
	})
	var events []eventlog.Entry
	for _, k := range keys {
		_ = os.RemoveAll(state.EvidenceDir(k))
		if err == nil {
			events = append(events, eventlog.Entry{Key: k, Dispatch: was[k].ID, By: by, Kind: eventlog.KindCleanedUp, Text: reasons[k]})
		}
	}
	_ = eventlog.Write(events...)
}

// forget drops keys from the state with their dismissals.
func forget(s *state.State, keys []string) {
	for _, k := range keys {
		delete(s.Dispatched, k)
		delete(s.Dismissed, k)
	}
}

// Check is the worktree as a candidate, when its ticket is done, its PR closed, or, for a
// task, its agent's session closed. A dispatch whose change is over by its stage is one too. An
// error means it couldn't tell: a failed Jira or GitHub call mustn't read as "still open".
func Check(ctx context.Context, jira *jira.Jira, key string, d state.Dispatched, sessionOpen bool) (Candidate, bool, error) {
	dir := d.Dir
	c := Candidate{Key: key, Dir: dir}
	// A ticket logged as done may have been opened again, so Jira is asked.
	if stage, _ := queue.StageOf(key, d, nil, nil); stage.Over() && d.PrEnded != "" && !state.NoRepoTask(key) {
		c.Reason = d.PrEnded
		if stage == queue.OnMain {
			c.Reason = stage.String()
		}
	} else if state.IsTask(key) {
		// Nothing outside says a task is done; closing its session is how I say so.
		if sessionOpen {
			return c, false, nil
		}
		c.Reason = "session closed"
		if state.NoRepoTask(key) {
			c.Scratch = true
			return c, true, nil
		}
	} else {
		reason, err := finished(ctx, jira, key, dir)
		if err != nil || reason == "" {
			return c, false, err
		}
		c.Reason = reason
	}
	var err error
	if c.Repo, c.Main, err = git.Owner(dir); err != nil {
		return c, false, err
	}
	// A dispatch without a worktree ran in the main checkout, which stays whatever it holds.
	if c.Main {
		return c, true, nil
	}
	dirty, err := shell.Run("", "git", "-C", dir, "status", "--porcelain")
	c.Dirty = err != nil || strings.TrimSpace(dirty) != ""
	return c, true, nil
}

// finished is why a ticket's or a PR's dispatch is over: its ticket is "done", its PR "merged" or
// "closed". "" while it is open.
func finished(ctx context.Context, jira *jira.Jira, key, dir string) (string, error) {
	if _, num, isPr := strings.Cut(key, "#"); isPr {
		// gh finds the GitHub repo from the worktree's remote.
		state, err := shell.Run(dir, "gh", "pr", "view", num, "--json", "state", "-q", ".state")
		if err != nil {
			return "", err
		}
		if state = strings.TrimSpace(state); state == "MERGED" || state == "CLOSED" {
			eventlog.NoteEnded(key, strings.ToLower(state))
			return strings.ToLower(state), nil
		}
		return "", nil
	}
	category, err := jira.Category(ctx, key)
	if err != nil || category != "Done" {
		return "", err
	}
	eventlog.NoteEnded(key, "done")
	return "done", nil
}

// DropFinished drops from the queue the closed agents with nothing left to read whose ticket is
// Done or whose PR is merged or closed, as K twice does: the worktree stays for ^x. A task has
// nothing outside to say it's done, so it stays. One that can't be checked stays too.
func DropFinished(ctx context.Context, jira *jira.Jira) []string {
	sessions, err := rex.AgentSessions()
	if err != nil {
		return nil
	}
	var keys []string
	for _, it := range queue.Items(state.Load(), sessions, nil) {
		// One whose worktree stayed shows why until that is dealt with.
		if it.Kind != queue.AgentItem || it.Group != queue.Closed || state.IsTask(it.Key) || !paths.Exists(it.Dir) || it.Kept != "" {
			continue
		}
		if reason, err := finished(ctx, jira, it.Key, it.Dir); err == nil && reason != "" {
			keys = append(keys, it.Key)
		}
	}
	if len(keys) > 0 {
		_, _ = state.Update(func(s *state.State) {
			for _, k := range keys {
				s.Change(k, func(d *state.Dispatched) { d.Hidden = true })
			}
		})
	}
	slices.Sort(keys)
	return keys
}

// NoteTicketsDone logs as done the dispatched tickets that are, whatever their agent's session
// shows: today's list of what got done reads it from the log. listed holds the category of each
// ticket the board loaded; Jira is asked for the others, which a search for open tickets leaves
// out once they are done.
func NoteTicketsDone(ctx context.Context, jira *jira.Jira, listed map[string]string) {
	for key, d := range state.Load().Dispatched {
		if state.IsTask(key) || strings.Contains(key, "#") || d.Ended == "done" {
			continue
		}
		category, ok := listed[key]
		if !ok {
			var err error
			if category, err = jira.Category(ctx, key); err != nil {
				continue
			}
		}
		if category == "Done" {
			eventlog.NoteEnded(key, "done")
		}
	}
}

func AgentActive(state string) bool { return state == "working" || state == "blocked" }

// RemoveCandidates removes the candidates' worktrees, without --force, closes their agents'
// sessions and forgets them with their reports.
func RemoveCandidates(picked []Candidate) CleanedMsg {
	var errs []string
	done := map[string]string{}
	removed, forgotten := 0, 0
	branches := map[string]string{}
	went := map[string]string{} // the branch of each worktree removed, by its directory
	for _, c := range picked {
		switch {
		case c.Main || c.Gone:
			forgotten++
		case c.Scratch:
			if err := os.RemoveAll(c.Dir); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %s", paths.Tilde(c.Dir), shell.FirstLine(err.Error())))
				continue
			}
			removed++
		default:
			branch, gone := went[c.Dir]
			if !gone {
				out, _ := shell.Run("", "git", "-C", c.Dir, "branch", "--show-current")
				branch = strings.TrimSpace(out)
				// Without --force git refuses a worktree with changes; the branch and its commits stay.
				if _, err := shell.Run("", "git", "-C", c.Repo, "worktree", "remove", c.Dir); err != nil {
					errs = append(errs, fmt.Sprintf("%s: %s", paths.Tilde(c.Dir), shell.FirstLine(err.Error())))
					continue
				}
				went[c.Dir] = branch
				removed++
			}
			// A ticket may have several branches: the one its worktree is on is the one to go back to.
			if state.IsTicket(c.Key) && branch != "" {
				branches[c.Key] = branch
			}
		}
		done[c.Key] = c.Reason
		// Its agent's session has nothing left to work on. A failure to close it isn't one
		// worth reporting: the worktree, which was the point, is gone.
		if c.Session != "" && c.Agent != "" {
			_ = rex.Client.Kill(c.Session)
		}
	}
	discard(done, eventlog.ByMe)
	if len(branches) > 0 {
		_, _ = state.Update(func(s *state.State) { maps.Copy(s.Branches, branches) })
	}
	return CleanedMsg{removed, forgotten, errs}
}

func IndexKey(cs []Candidate, key string) int {
	for n, c := range cs {
		if strings.EqualFold(c.Key, key) {
			return n
		}
	}
	return -1
}

type Msg struct {
	Candidates []Candidate
	Failed     []string // "KEY: why" for each worktree whose ticket or PR couldn't be checked
	Err        error
}

type CleanedMsg struct {
	Removed, Forgotten int // worktrees removed, dispatches without one forgotten
	Errs               []string
}

// CleanupOnHosts removes the worktrees of the dispatches keys name on an agent host, which cleanup
// never picks itself, and returns the other keys, and whether keys named only those.
func OnHosts(keys []string, dryRun bool, out io.Writer) (rest []string, onlyHosts bool, err error) {
	s := state.Load()
	done := map[string]string{}
	var errs []string
	for _, k := range keys {
		key, d, ok := "", state.Dispatched{}, false
		for have, dd := range s.Dispatched {
			if strings.EqualFold(have, k) && dd.Host != "" {
				key, d, ok = have, dd, true
			}
		}
		if !ok {
			rest = append(rest, k)
			continue
		}
		fmt.Fprintf(out, "✓ %s  %s on %s\n", key, d.Dir, d.Host)
		if dryRun {
			continue
		}
		if err := place.RemoveOnHost(key, d); err != nil {
			errs = append(errs, key+": "+shell.FirstLine(err.Error()))
			continue
		}
		done[key] = "removed on " + d.Host
	}
	discard(done, eventlog.ByMe)
	if len(done) > 0 {
		fmt.Fprintf(out, "Removed %d worktrees on agent hosts; their work is in refs/foreman/ here\n", len(done))
	}
	if len(errs) > 0 {
		return nil, true, errors.New(strings.Join(errs, "; "))
	}
	return rest, len(keys) > 0 && len(rest) == 0, nil
}
