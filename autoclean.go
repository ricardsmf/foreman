package main

// Once the queue finds a dispatch's PR merged or closed, it removes the PR's worktree by itself, as
// ^x would, when nothing there can be lost. Otherwise the worktree stays, and the dispatch says why
// (Dispatched.Kept) in its queue row, in ^x and in foreman cleanup.

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// prOutcome is a PR as GitHub has it now: "OPEN", "MERGED" or "CLOSED", with its head.
type prOutcome struct {
	State  string `json:"state"`
	Head   string `json:"headRefOid"`
	Branch string `json:"headRefName"`
}

// prFinal asks GitHub how the PR numbered num, in the repo dir is a checkout of, stands.
var prFinal = func(dir, num string) (prOutcome, error) {
	var o prOutcome
	out, err := sh(dir, "gh", "pr", "view", num, "--json", "state,headRefOid,headRefName")
	if err != nil {
		return o, err
	}
	return o, json.Unmarshal([]byte(out), &o)
}

// prOfDispatch is the PR a dispatch is about: a fix's or a review's, by its key, else the one a
// ticket's or a task's agent opened, once the queue has seen it. "" for none.
func prOfDispatch(key string, d Dispatched) string {
	if isFix(key) {
		return strings.TrimPrefix(key, fixPrefix)
	}
	if reviewKey(key) {
		return key
	}
	return d.Pr
}

// worktreeFacts is what decides whether a finished PR's worktree goes by itself.
type worktreeFacts struct {
	PrState   string // GitHub's: "OPEN", "MERGED" or "CLOSED"
	PrBranch  string // the PR's head branch
	Review    bool   // a review's worktree, which sits detached at the PR's head
	Main      bool   // the main checkout, where a dispatch without a worktree ran
	Foreign   bool   // a worktree foreman didn't make: a fix may reuse one made by hand
	Branch    string // the branch checked out, "" when detached
	Changed   bool   // uncommitted changes to tracked files
	Untracked bool   // untracked files git doesn't ignore
	Unpushed  bool   // commits that neither origin nor the PR's head has
	Running   string // the state of an agent still working or waiting in it, "" for none
	Unknown   string // what couldn't be checked
}

// autoVerdict is whether the worktree goes, and when its PR is over but it stays, why. An open PR's
// worktree stays without a why.
func autoVerdict(f worktreeFacts) (remove bool, why string) {
	if f.PrState != "MERGED" && f.PrState != "CLOSED" {
		return false, ""
	}
	if f.Unknown != "" {
		return false, "couldn't check: " + f.Unknown
	}
	var whys []string
	add := func(ok bool, why string) {
		if ok {
			whys = append(whys, why)
		}
	}
	add(f.Main, "the main checkout")
	add(f.Foreign, "not a worktree foreman made")
	add(f.Running != "", "agent "+f.Running)
	switch {
	case f.Main || f.Review && f.Branch == "" || !f.Review && f.Branch == f.PrBranch:
	case f.Review:
		whys = append(whys, "on "+f.Branch+", not the PR's head")
	case f.Branch == "":
		whys = append(whys, "detached, not on "+f.PrBranch)
	default:
		whys = append(whys, "on "+f.Branch+", not "+f.PrBranch)
	}
	add(f.Changed, "uncommitted changes")
	add(f.Untracked, "untracked files")
	add(f.Unpushed, "commits origin doesn't have")
	return len(whys) == 0, strings.Join(whys, ", ")
}

// foremanName is the part of a worktree's name foreman adds to its repo's: a ticket's key
// (`fld-1786`), `pr-<n>`, `fix-<n>` or `task-<n>`.
var foremanName = regexp.MustCompile(`^[a-z][a-z0-9_]*-[0-9]+$`)

// foremanWorktree is whether dir is a worktree of repo by a name foreman gives one.
func foremanWorktree(repo, dir string) bool {
	// git gives the main checkout with symlinks resolved (/private/var for /var on macOS).
	if r, err := filepath.EvalSymlinks(repo); err == nil {
		repo = r
	}
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	rest, ok := strings.CutPrefix(dir, repo+"-")
	return ok && foremanName.MatchString(rest)
}

// worktreeState reads what autoVerdict needs from the worktree in dir, for a PR that ended at
// o. repo is its main checkout.
func worktreeState(dir string, o prOutcome) (f worktreeFacts, repo string) {
	f = worktreeFacts{PrState: o.State, PrBranch: o.Branch}
	repo, main, err := owner(dir)
	if err != nil {
		f.Unknown = firstLine(err.Error())
		return f, repo
	}
	f.Main, f.Foreign = main, !main && !foremanWorktree(repo, dir)
	if f.Main {
		return f, repo
	}
	f.Branch, _ = worktreeHead(dir)
	status, err := sh("", "git", "-C", dir, "status", "--porcelain")
	if err != nil {
		f.Unknown = firstLine(err.Error())
		return f, repo
	}
	for line := range strings.Lines(status) {
		if strings.HasPrefix(line, "??") {
			f.Untracked = true
		} else if strings.TrimSpace(line) != "" {
			f.Changed = true
		}
	}
	// What HEAD has that no origin branch has, nor the PR's last head: a squash merge deletes the
	// branch on origin, but the local one was at that head.
	args := []string{"-C", dir, "rev-list", "--count", "HEAD", "--not", "--remotes=origin"}
	if o.Head != "" {
		if _, err := sh("", "git", "-C", dir, "cat-file", "-e", o.Head+"^{commit}"); err == nil {
			args = append(args, o.Head)
		}
	}
	count, err := sh("", "git", args...)
	if err != nil {
		f.Unknown = firstLine(err.Error())
		return f, repo
	}
	f.Unpushed = strings.TrimSpace(count) != "0"
	return f, repo
}

// autoCleanup removes the worktrees of dispatches whose PR, missing from prs, the open PRs, GitHub
// gives as merged or closed, when autoVerdict lets it, and records why the others stay. It says
// what it removed and what it kept that it hadn't said before; "" when that is nothing.
func autoCleanup(prs []Pr) string {
	open := map[string]bool{}
	for _, p := range prs {
		open[p.Key] = true
	}
	// ended maps each directory whose dispatches' PR is no longer open to that PR, and to the
	// dispatches there. A fix may work in its ticket's worktree: those sharing a directory go
	// together, and stay while one of them has its PR open.
	ended := func(s State) (map[string]string, map[string][]string) {
		byDir := map[string][]string{}
		for key, d := range s.Dispatched {
			if !noRepoTask(key) && exists(d.Dir) {
				byDir[d.Dir] = append(byDir[d.Dir], key)
			}
		}
		prOf := map[string]string{}
		for dir, keys := range byDir {
			slices.Sort(keys)
			pr, live := "", false
			for _, k := range keys {
				switch p := prOfDispatch(k, s.Dispatched[k]); {
				case p == "":
				case open[p]:
					live = true
				case pr == "":
					pr = p
				}
			}
			// A dispatch without a worktree ran in the main checkout: there is nothing to remove.
			if pr != "" && !live && filepath.Clean(mainCheckout(dir)) != filepath.Clean(dir) {
				prOf[dir] = pr
			}
		}
		return prOf, byDir
	}
	// Most loads find none, and then neither the lock nor Rex is needed.
	if prOf, _ := ended(loadState()); len(prOf) == 0 {
		return ""
	}
	// A board and a queue may both run it on the same load.
	unlock, err := lockFile(stateFile + ".autoclean.lock")
	defer unlock()
	if err != nil {
		return ""
	}
	s := loadState()
	prOf, byDir := ended(s)
	// Rex is asked once a PR is found over.
	var sessions []rexSession
	var sessionsErr error
	listed := false
	var removed, kept []string
	for _, dir := range slices.Sorted(maps.Keys(prOf)) {
		keys := byDir[dir]
		_, num, _ := strings.Cut(prOf[dir], "#")
		o, err := prFinal(dir, num)
		// One GitHub can't answer for, or still has open past the PRs loaded, is asked about again
		// at the next load.
		if err != nil || (o.State != "MERGED" && o.State != "CLOSED") {
			continue
		}
		if !listed {
			listed = true
			sessions, sessionsErr = agentSessions()
		}
		// Without Rex, a running agent can't be told from a finished one.
		if sessionsErr != nil {
			return ""
		}
		how := strings.ToLower(o.State)
		f, repo := worktreeState(dir, o)
		f.Review = reviewKey(keys[0]) && len(keys) == 1
		sessionOf := map[string]string{} // the open sessions, by key
		for _, k := range keys {
			if rs, ok := findSession(sessions, k, s.Dispatched[k].Session); ok {
				sessionOf[k] = rs.ID
				if agentActive(rs.State) {
					f.Running = rs.State
				}
			}
			// A fix's or a review's end is logged here, as ^x would; a ticket's PR was by noteOwnPrsEnded.
			if strings.Contains(k, "#") && prOfDispatch(k, s.Dispatched[k]) == prOf[dir] {
				noteEnded(k, how)
			}
		}
		remove, why := autoVerdict(f)
		if !remove {
			if note := keep(keys, why); note {
				kept = append(kept, fmt.Sprintf("%s (#%s %s): %s", strings.Join(keys, ", "), num, how, why))
			}
			continue
		}
		deleted, err := removeWorktree(repo, dir, f.Branch, o.Head)
		if err != nil {
			why := "git worktree remove: " + firstLine(err.Error())
			if keep(keys, why) {
				kept = append(kept, fmt.Sprintf("%s (#%s %s): %s", strings.Join(keys, ", "), num, how, why))
			}
			continue
		}
		reasons := map[string]string{}
		for _, k := range keys {
			reasons[k] = how
			// Its agent is done, as autoVerdict found; ^x closes such a session too.
			if id := sessionOf[k]; id != "" {
				_ = rex.kill(id)
			}
		}
		if !deleted && f.Branch != "" {
			_, _ = updateState(func(s *State) {
				for _, k := range keys {
					if isTicket(k) {
						s.Branches[k] = f.Branch
					}
				}
			})
		}
		discard(reasons, byForeman)
		note := "branch kept"
		if deleted {
			note = "branch deleted"
		} else if f.Branch == "" {
			note = "detached"
		}
		removed = append(removed, fmt.Sprintf("%s (#%s %s, %s)", strings.Join(keys, ", "), num, how, note))
	}
	var out []string
	if len(removed) > 0 {
		out = append(out, "Removed the worktrees of "+strings.Join(removed, "; "))
	}
	if len(kept) > 0 {
		out = append(out, "Kept the worktrees of "+strings.Join(kept, "; "))
	}
	return strings.Join(out, ". ")
}

// keep records why the dispatches' worktree stays, and shows them in the queue again if I had
// dropped them: whether that is news.
func keep(keys []string, why string) (news bool) {
	_, _ = updateState(func(s *State) {
		for _, k := range keys {
			s.change(k, func(d *Dispatched) {
				if d.Kept != why {
					d.Kept, d.Hidden, news = why, false, true
				}
			})
		}
	})
	return news
}

// removeWorktree runs git worktree remove on dir, without --force, and deletes branch, the one it
// had checked out, only when its tip is head, the PR's last on GitHub: then nothing is lost.
func removeWorktree(repo, dir, branch, head string) (deleted bool, err error) {
	if _, err := sh("", "git", "-C", repo, "worktree", "remove", dir); err != nil {
		return false, err
	}
	if branch == "" || head == "" {
		return false, nil
	}
	tip, err := sh("", "git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil || strings.TrimSpace(tip) != head {
		return false, nil
	}
	// -D: a squash-merged branch isn't merged as git sees it, but its tip is the PR's head.
	_, err = sh("", "git", "-C", repo, "branch", "-D", branch)
	return err == nil, nil
}
