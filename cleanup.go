package main

// Cleaning up: the dispatches whose work is over, which ^x lists and foreman cleanup removes, each
// with its worktree, its session, its report and its evidence.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
)

// A cleanupCandidate is a dispatch whose ticket is done, whose PR is closed, or a task whose
// agent's session is closed.
type cleanupCandidate struct {
	Key     string
	Dir     string
	Repo    string // the main checkout that owns the worktree
	Main    bool   // dispatched without a worktree: Dir is the main checkout, which stays
	Scratch bool   // a task with no repo: Dir is its scratch directory, removed whatever it holds
	Reason  string // "done", "merged", "closed", "session closed"
	Dirty   bool   // uncommitted changes: git refuses to remove it
	Agent   string // the agent's reported state, if its session is still open
	Session string // the agent's Rex session label
	Kept    string // why autoCleanup left its worktree when its PR ended
}

type cleanupView struct {
	items  []cleanupCandidate
	picked map[int]bool
	cursor int
	busy   bool
}

// findCleanup checks every dispatch. Those whose directory is gone are discarded on the way: the
// worktree was removed by hand, and nothing lists their report any more.
func (m *model) findCleanup() tea.Cmd {
	jira, state, agents := m.jira, m.state, m.agents
	m.say("Checking dispatched worktrees…", cSubtext)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), jiraTimeout)
		defer cancel()
		return cleanupCandidates(ctx, jira, state, agents)
	}
}

// cleanupCandidates checks every dispatch against Jira, GitHub and its session. agents maps Rex
// session IDs to their reported states.
func cleanupCandidates(ctx context.Context, jira *Jira, state State, agents map[string]string) cleanupMsg {
	var gone, failed []string
	var out []cleanupCandidate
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
		if !exists(dir) {
			gone = append(gone, key)
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			c, ok, err := checkCleanup(ctx, jira, key, dir, d.PrEnded, agents[d.Session] != "")
			if err != nil {
				mu.Lock()
				failed = append(failed, key+": "+firstLine(err.Error()))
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
	reasons := map[string]string{}
	for _, key := range gone {
		reasons[key] = "worktree gone"
	}
	discard(reasons, byForeman)
	slices.SortFunc(out, func(a, b cleanupCandidate) int { return strings.Compare(a.Dir, b.Dir) })
	slices.Sort(failed)
	return cleanupMsg{out, failed, ctx.Err()}
}

// defaultPicked is whether cleanup ticks the candidate unasked: a running agent may still be
// writing there, git refuses a worktree with changes anyway, and one autoCleanup kept is mine to
// look at first.
func defaultPicked(c cleanupCandidate) bool { return !c.Dirty && !agentActive(c.Agent) && c.Kept == "" }

const cleanupWorkers = 8

// discard forgets the dispatches and removes their reports and evidence, logging each as cleaned
// up by by, for the reason reasons gives by its key.
func discard(reasons map[string]string, by string) {
	if len(reasons) == 0 {
		return
	}
	keys := slices.Sorted(maps.Keys(reasons))
	was := map[string]Dispatched{}
	_, err := updateState(func(s *State) {
		for _, k := range keys {
			was[k] = s.Dispatched[k]
		}
		forget(s, keys)
	})
	var events []logEntry
	for _, k := range keys {
		_ = os.RemoveAll(evidenceDir(k))
		if err == nil {
			events = append(events, logEntry{Key: k, Dispatch: was[k].ID, By: by, Kind: kindCleanedUp, Text: reasons[k]})
		}
	}
	_ = writeEvents(events...)
}

// forget drops keys from the state with their dismissals.
func forget(s *State, keys []string) {
	for _, k := range keys {
		delete(s.Dispatched, k)
		delete(s.Dismissed, k)
	}
}

// checkCleanup is the worktree as a candidate, when its ticket is done, its PR closed, or, for a
// task, its agent's session closed. prEnded is how the PR a ticket's or a task's agent opened
// ended, "" while it is open or there is none: that makes it a candidate too. An error means it
// couldn't tell: a failed Jira or GitHub call mustn't read as "still open".
func checkCleanup(ctx context.Context, jira *Jira, key, dir, prEnded string, sessionOpen bool) (cleanupCandidate, bool, error) {
	c := cleanupCandidate{Key: key, Dir: dir}
	if prEnded != "" && !noRepoTask(key) {
		c.Reason = prEnded
	} else if isTask(key) {
		// Nothing outside says a task is done; closing its session is how I say so.
		if sessionOpen {
			return c, false, nil
		}
		c.Reason = "session closed"
		if noRepoTask(key) {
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
	if c.Repo, c.Main, err = owner(dir); err != nil {
		return c, false, err
	}
	// A dispatch without a worktree ran in the main checkout, which stays whatever it holds.
	if c.Main {
		return c, true, nil
	}
	dirty, err := sh("", "git", "-C", dir, "status", "--porcelain")
	c.Dirty = err != nil || strings.TrimSpace(dirty) != ""
	return c, true, nil
}

// finished is why a ticket's or a PR's dispatch is over: its ticket is "done", its PR "merged" or
// "closed". "" while it is open.
func finished(ctx context.Context, jira *Jira, key, dir string) (string, error) {
	if _, num, isPr := strings.Cut(key, "#"); isPr {
		// gh finds the GitHub repo from the worktree's remote.
		state, err := sh(dir, "gh", "pr", "view", num, "--json", "state", "-q", ".state")
		if err != nil {
			return "", err
		}
		if state = strings.TrimSpace(state); state == "MERGED" || state == "CLOSED" {
			noteEnded(key, strings.ToLower(state))
			return strings.ToLower(state), nil
		}
		return "", nil
	}
	category, err := jira.category(ctx, key)
	if err != nil || category != "Done" {
		return "", err
	}
	noteEnded(key, "done")
	return "done", nil
}

// dropFinished drops from the queue the closed agents with nothing left to read whose ticket is
// Done or whose PR is merged or closed, as K twice does: the worktree stays for ^x. A task has
// nothing outside to say it's done, so it stays. One that can't be checked stays too.
func dropFinished(ctx context.Context, jira *Jira) []string {
	sessions, err := agentSessions()
	if err != nil {
		return nil
	}
	var keys []string
	for _, it := range queueItems(loadState(), sessions, nil) {
		// One whose worktree stayed shows why until that is dealt with.
		if it.Kind != agentItem || it.Group != closed || isTask(it.Key) || !exists(it.Dir) || it.Kept != "" {
			continue
		}
		if reason, err := finished(ctx, jira, it.Key, it.Dir); err == nil && reason != "" {
			keys = append(keys, it.Key)
		}
	}
	if len(keys) > 0 {
		_, _ = updateState(func(s *State) {
			for _, k := range keys {
				s.change(k, func(d *Dispatched) { d.Hidden = true })
			}
		})
	}
	slices.Sort(keys)
	return keys
}

// noteTicketsDone logs as done the dispatched tickets that are, whatever their agent's session
// shows: today's list of what got done reads it from the log. listed holds the category of each
// ticket the board loaded; Jira is asked for the others, which a search for open tickets leaves
// out once they are done.
func noteTicketsDone(ctx context.Context, jira *Jira, listed map[string]string) {
	for key, d := range loadState().Dispatched {
		if isTask(key) || strings.Contains(key, "#") || d.Ended == "done" {
			continue
		}
		category, ok := listed[key]
		if !ok {
			var err error
			if category, err = jira.category(ctx, key); err != nil {
				continue
			}
		}
		if category == "Done" {
			noteEnded(key, "done")
		}
	}
}

// dropFinished runs after the tickets load, when Jira is known to answer.
func (m *model) dropFinished() tea.Cmd {
	jira := m.jira
	listed := map[string]string{}
	for _, r := range m.issues {
		listed[r.Key] = r.Category
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), jiraTimeout)
		defer cancel()
		noteTicketsDone(ctx, jira, listed)
		keys := dropFinished(ctx, jira)
		if len(keys) == 0 {
			return nil
		}
		return statusMsg{text: "Dropped " + strings.Join(keys, ", ") + " from the queue: done, merged or closed. ^x cleans up the worktrees", color: cSubtext}
	}
}

func (m *model) openCleanup(msg cleanupMsg) {
	m.state = loadState()
	if msg.err != nil {
		m.say("Checking worktrees: "+msg.err.Error(), cRed)
		return
	}
	unchecked := ""
	if n := len(msg.failed); n > 0 {
		unchecked = fmt.Sprintf("Couldn't check %d of the dispatched worktrees: %s", n, msg.failed[0])
	}
	if len(msg.candidates) == 0 {
		if unchecked != "" {
			m.say(unchecked, cRed)
		} else {
			m.say("No worktrees to clean up: every dispatched ticket, PR and task is still open", cGreen)
		}
		return
	}
	v := &cleanupView{items: msg.candidates, picked: map[int]bool{}}
	for n, c := range v.items {
		v.picked[n] = defaultPicked(c)
	}
	m.cleanup = v
	m.say(unchecked, cRed)
}

func agentActive(state string) bool { return state == "working" || state == "blocked" }

func (m *model) removeWorktrees() tea.Cmd {
	v := m.cleanup
	var picked []cleanupCandidate
	for n, c := range v.items {
		if v.picked[n] {
			picked = append(picked, c)
		}
	}
	if len(picked) == 0 {
		return nil
	}
	v.busy = true
	return func() tea.Msg { return removeCandidates(picked) }
}

// removeCandidates removes the candidates' worktrees, without --force, closes their agents'
// sessions and forgets them with their reports.
func removeCandidates(picked []cleanupCandidate) cleanedMsg {
	var errs []string
	done := map[string]string{}
	removed, forgotten := 0, 0
	branches := map[string]string{}
	for _, c := range picked {
		switch {
		case c.Main:
			forgotten++
		case c.Scratch:
			if err := os.RemoveAll(c.Dir); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %s", tilde(c.Dir), firstLine(err.Error())))
				continue
			}
			removed++
		default:
			// A ticket may have several branches: the one its worktree is on is the one to go back to.
			branch := ""
			if isTicket(c.Key) {
				out, _ := sh("", "git", "-C", c.Dir, "branch", "--show-current")
				branch = strings.TrimSpace(out)
			}
			// Without --force git refuses a worktree with changes; the branch and its commits stay.
			if _, err := sh("", "git", "-C", c.Repo, "worktree", "remove", c.Dir); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %s", tilde(c.Dir), firstLine(err.Error())))
				continue
			}
			if branch != "" {
				branches[c.Key] = branch
			}
			removed++
		}
		done[c.Key] = c.Reason
		// Its agent's session has nothing left to work on. A failure to close it isn't one
		// worth reporting: the worktree, which was the point, is gone.
		if c.Session != "" && c.Agent != "" {
			_ = rex.kill(c.Session)
		}
	}
	discard(done, byMe)
	if len(branches) > 0 {
		_, _ = updateState(func(s *State) { maps.Copy(s.Branches, branches) })
	}
	return cleanedMsg{removed, forgotten, errs}
}

func (m *model) cleanupInput(msg tea.KeyPressMsg) tea.Cmd {
	v := m.cleanup
	if v.busy {
		return nil
	}
	switch msg.String() {
	case "esc":
		m.cleanup = nil
	case "ctrl+c":
		return tea.Quit
	case "up", "ctrl+p":
		v.cursor = max(0, v.cursor-1)
	case "down", "ctrl+n":
		v.cursor = min(len(v.items)-1, v.cursor+1)
	case "space":
		v.picked[v.cursor] = !v.picked[v.cursor]
	case "a":
		all := true
		for n := range v.items {
			all = all && v.picked[n]
		}
		for n := range v.items {
			v.picked[n] = !all
		}
	case "enter":
		return m.removeWorktrees()
	}
	return nil
}

func (m *model) renderCleanup(width, h int) []string {
	v := m.cleanup
	out := []string{m.header("clean up worktrees"), "",
		bold("Dispatches whose ticket is done, PR is closed, or task's session is closed"),
		fg(cSurface, strings.Repeat("─", width))}
	for n, c := range v.items {
		mark := " "
		if n == v.cursor {
			mark = fg(cMauve, "▌")
		}
		box := fg(cOverlay, "[ ]")
		if v.picked[n] {
			box = fg(cGreen, "[x]")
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
			notes = append(notes, fg(cRed, "uncommitted changes"))
		}
		if c.Kept != "" {
			notes = append(notes, fg(cYellow, "kept: "+c.Kept))
		}
		if c.Agent != "" {
			color := cOverlay
			if agentActive(c.Agent) {
				color = cYellow
			}
			notes = append(notes, fg(color, "agent "+c.Agent))
		}
		name := tilde(c.Dir)
		if n == v.cursor {
			name = bold(name)
		}
		line := mark + box + " " + fit(name, max(10, width/2)) + "  " + fg(cSubtext, c.Key) + "  " + fg(cOverlay, strings.Join(notes, " · "))
		if n == v.cursor {
			line = selected(line, width)
		}
		out = append(out, line)
	}
	return tall(out, h)
}

func runCleanup(argv []string, out io.Writer) error {
	fs := newFlags("cleanup")
	dryRun := fs.Bool("dry-run", false, "")
	keys, err := parseFlags(fs, argv, -1)
	if err != nil {
		return err
	}
	keys, onlyHosts, err := cleanupOnHosts(keys, *dryRun, out)
	if err != nil || onlyHosts {
		return err
	}
	states, err := agentStates()
	if err != nil {
		return fmt.Errorf("listing Rex sessions: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), jiraTimeout)
	defer cancel()
	jira := &Jira{log: func(l string) { fmt.Fprintln(os.Stderr, l) }}
	defer jira.close()
	found := cleanupCandidates(ctx, jira, loadState(), states)
	if found.err != nil {
		return found.err
	}
	for _, f := range found.failed {
		fmt.Fprintln(os.Stderr, "couldn't check "+f)
	}
	picked, err := pickCandidates(found.candidates, keys)
	if err != nil {
		return err
	}
	for _, c := range found.candidates {
		mark := "  "
		if containsKey(picked, c.Key) {
			mark = "✓ "
		}
		fmt.Fprintf(out, "%s%s  %s  %s\n", mark, c.Key, tilde(c.Dir), strings.Join(candidateNotes(c), " · "))
	}
	if len(found.candidates) == 0 {
		fmt.Fprintln(out, "Nothing to clean up: every dispatched ticket, PR and task is still open")
	}
	if *dryRun || len(picked) == 0 {
		return nil
	}
	done := removeCandidates(picked)
	fmt.Fprintf(out, "Removed %d worktrees, forgot %d dispatches without one\n", done.removed, done.forgotten)
	if len(done.errs) > 0 {
		return errors.New(strings.Join(done.errs, "; "))
	}
	return nil
}

// pickCandidates is the candidates named by keys, or with none named, those ^x ticks unasked.
func pickCandidates(all []cleanupCandidate, keys []string) ([]cleanupCandidate, error) {
	var picked []cleanupCandidate
	if len(keys) == 0 {
		for _, c := range all {
			if defaultPicked(c) {
				picked = append(picked, c)
			}
		}
		return picked, nil
	}
	for _, k := range keys {
		n := indexKey(all, k)
		if n < 0 {
			return nil, fmt.Errorf("%s isn't ready to clean up: its ticket is open, its PR open or its session running", k)
		}
		picked = append(picked, all[n])
	}
	return picked, nil
}

func indexKey(cs []cleanupCandidate, key string) int {
	for n, c := range cs {
		if strings.EqualFold(c.Key, key) {
			return n
		}
	}
	return -1
}

func containsKey(cs []cleanupCandidate, key string) bool { return indexKey(cs, key) >= 0 }

func candidateNotes(c cleanupCandidate) []string {
	notes := []string{c.Reason}
	if c.Main {
		notes = append(notes, "checkout stays")
	}
	if c.Dirty {
		notes = append(notes, "uncommitted changes")
	}
	if c.Kept != "" {
		notes = append(notes, "kept: "+c.Kept)
	}
	if c.Agent != "" {
		notes = append(notes, "agent "+c.Agent)
	}
	return notes
}
