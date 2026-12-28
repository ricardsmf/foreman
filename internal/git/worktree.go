package git

// The git side of a dispatch: the branch it works on, and the worktree it works in, beside the
// repo's checkout.

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"foreman/internal/config"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/shell"
	"foreman/internal/state"
)

var DefaultBranches = []string{"develop", "main", "master"}

// BaseBranch is the branch new work starts from: develop, else origin's HEAD, else main or master.
func BaseBranch(remotes []string, originHead string) string {
	if slices.Contains(remotes, "origin/develop") {
		return "origin/develop"
	}
	if originHead != "" && slices.Contains(remotes, originHead) {
		return originHead
	}
	for _, b := range []string{"origin/main", "origin/master"} {
		if slices.Contains(remotes, b) {
			return b
		}
	}
	return ""
}

// ticketBranches are origin's branches named after the ticket, without their origin/:
// li/FLD-1675-x for FLD-1675. They keep remotes' order, newest commit first, so an old merged
// branch comes after the live one.
func ticketBranches(remotes []string, key string) []string {
	keyRe := ticketRe(key)
	var out []string
	for _, b := range remotes {
		if name, ok := strings.CutPrefix(b, "origin/"); ok && name != "HEAD" && keyRe.MatchString(strings.ToLower(name)) {
			out = append(out, name)
		}
	}
	return out
}

// ticketRe matches a branch name, in lower case, that holds the ticket's key: fld-1675 is in
// li/fld-1675-x and not in li/fld-16750.
func ticketRe(key string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^a-z0-9])` + regexp.QuoteMeta(strings.ToLower(key)) + `($|[^0-9])`)
}

// unpushedTicketBranches are the local branches named after the ticket that were never pushed,
// newest commit first: where an agent committed and nobody pushed. One with an upstream is left
// out: origin's is gone by the time this is asked, so it was merged or dropped there.
func unpushedTicketBranches(repo, key string) ([]string, error) {
	out, err := shell.Run("", "git", "-C", repo, "for-each-ref", "--sort=-committerdate", "--format=%(refname:short) %(upstream)", "refs/heads")
	if err != nil {
		return nil, err
	}
	keyRe := ticketRe(key)
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 1 && keyRe.MatchString(strings.ToLower(f[0])) {
			names = append(names, f[0])
		}
	}
	return names, nil
}

// freeBranch is name, or name-2, name-3… when a branch of that name is here or on origin.
func freeBranch(repo string, remotes []string, name string) string {
	branch := name
	for i := 2; ; i++ {
		_, local := shell.Run("", "git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
		if local != nil && !slices.Contains(remotes, "origin/"+branch) {
			return branch
		}
		branch = fmt.Sprintf("%s-%d", name, i)
	}
}

// ForgetGone drops the repo's worktrees whose directory is gone, removed by hand: git still counts
// their branch as checked out there, and refuses the branch and the directory to a new worktree.
func ForgetGone(repo string) error {
	_, err := shell.Run("", "git", "-C", repo, "worktree", "prune")
	return err
}

// PrepareWorktree creates `<repo>-<key>` on the ticket's branch, or reuses it, and returns its
// directory and branch. A ticket branch already checked out elsewhere, in a worktree made by hand,
// is worked on there: git won't check a branch out twice. Of several branches the ticket has,
// last is the one to go back to: the branch its worktree was on when cleanup removed it.
func PrepareWorktree(repo, cwd string, issue jira.Issue, last string, progress func(string)) (dir, branch string, err error) {
	git := func(args ...string) (string, error) {
		return shell.Run("", "git", append([]string{"-C", repo}, args...)...)
	}
	if paths.Exists(cwd) {
		out, err := shell.Run("", "git", "-C", cwd, "branch", "--show-current")
		if err != nil {
			return "", "", err
		}
		progress("Reusing worktree " + paths.Tilde(cwd))
		return cwd, strings.TrimSpace(out), nil
	}

	remotes, base, err := fetchOrigin(repo, progress)
	if err != nil {
		return "", "", err
	}
	// A worktree removed by hand is still listed, with the branch it was on: read that before
	// it is forgotten.
	list, err := git("worktree", "list", "--porcelain")
	if err != nil {
		return "", "", err
	}
	last = cmp.Or(branchAt(list, cwd), last)
	if err := ForgetGone(repo); err != nil {
		return "", "", err
	}
	branches := ticketBranches(remotes, issue.Key)
	if len(branches) == 0 {
		if branches, err = unpushedTicketBranches(repo, issue.Key); err != nil {
			return "", "", err
		}
	}
	if len(branches) > 0 {
		branch = branches[0]
		if slices.Contains(branches, last) {
			branch = last
		}
		if list, err = git("worktree", "list", "--porcelain"); err != nil {
			return "", "", err
		}
		if at := CheckedOutAt(list, branch); at != "" {
			progress(fmt.Sprintf("Reusing %s, where %s is checked out", paths.Tilde(at), branch))
			return at, branch, nil
		}
		// A local branch of that name may hold unpushed commits: check it out as is rather than reset it.
		if _, err := git("rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
			if _, err := git("worktree", "add", cwd, branch); err != nil {
				return "", "", err
			}
			progress(fmt.Sprintf("Created worktree %s on the local %s", paths.Tilde(cwd), branch))
			return cwd, branch, nil
		}
		if _, err := git("worktree", "add", "--track", "-b", branch, cwd, "origin/"+branch); err != nil {
			return "", "", err
		}
		progress(fmt.Sprintf("Created worktree %s on %s", paths.Tilde(cwd), branch))
		return cwd, branch, nil
	}

	// A branch of the new name may be here already, pushed once and gone from origin since.
	branch = freeBranch(repo, remotes, config.BranchPrefix+strings.ToLower(issue.Key)+"-"+state.Slug(issue.Summary))
	if err := newBranchWorktree(repo, cwd, branch, base, progress); err != nil {
		return "", "", err
	}
	return cwd, branch, nil
}

// fetchOrigin fetches the repo's origin and returns its branches, newest commit first, and the
// one new work starts from.
func fetchOrigin(repo string, progress func(string)) (remotes []string, base string, err error) {
	progress("Fetching origin…")
	if _, err := shell.RunFor(shell.FetchTimeout, "", "git", "-C", repo, "fetch", "--quiet", "--prune", "origin"); err != nil {
		// Carry on from the refs we have, but say so: the branch may start from a stale base.
		progress("Fetch failed, using the last fetched refs: " + shell.FirstLine(err.Error()))
	}
	out, err := shell.Run("", "git", "-C", repo, "for-each-ref", "--sort=-committerdate", "--format=%(refname:short)", "refs/remotes/origin")
	if err != nil {
		return nil, "", err
	}
	remotes = strings.Fields(out)
	originHead, _ := shell.Run("", "git", "-C", repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	return remotes, BaseBranch(remotes, strings.TrimSpace(originHead)), nil
}

// newBranchWorktree creates the worktree cwd on a new branch from base, or from HEAD without one.
func newBranchWorktree(repo, cwd, branch, base string, progress func(string)) error {
	args := []string{"-C", repo, "worktree", "add", "--no-track", "-b", branch, cwd}
	if base != "" {
		args = append(args, base)
	}
	if _, err := shell.Run("", "git", args...); err != nil {
		return err
	}
	progress(fmt.Sprintf("Created worktree %s on %s from %s", paths.Tilde(cwd), branch, cmp.Or(base, "HEAD")))
	return nil
}

// PrepareTaskWorktree creates cwd on a new branch named after the task's title, from where new
// work starts. A name already taken, here or on origin, gets a number: -2, -3…
// from, when given, is the branch to start from instead: origin's of that name, else the local one.
func PrepareTaskWorktree(repo, cwd, title string, n int, from string, progress func(string)) (branch string, err error) {
	if paths.Exists(cwd) {
		return "", fmt.Errorf("%s already exists", paths.Tilde(cwd))
	}
	remotes, base, err := fetchOrigin(repo, progress)
	if err != nil {
		return "", err
	}
	if from != "" {
		if base, err = startFrom(repo, remotes, from); err != nil {
			return "", err
		}
	}
	branch = freeBranch(repo, remotes, config.BranchPrefix+cmp.Or(state.Slug(title), fmt.Sprintf("task-%d", n)))
	return branch, newBranchWorktree(repo, cwd, branch, base, progress)
}

// startFrom is the ref a task asked to start from names: origin's branch of that name, which the
// fetch just brought, else the local branch, which may hold commits not pushed yet.
func startFrom(repo string, remotes []string, name string) (string, error) {
	name = strings.TrimPrefix(name, "origin/")
	if slices.Contains(remotes, "origin/"+name) {
		return "origin/" + name, nil
	}
	if _, err := shell.Run("", "git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+name); err == nil {
		return name, nil
	}
	return "", fmt.Errorf("no branch %s in %s, here or on origin", name, paths.Tilde(repo))
}

// PrepareFixWorktree puts the PR's head branch, which is on origin, in a worktree with origin's as
// its upstream: the worktree that already has it checked out, else cwd on the local branch of that
// name, else cwd on a new branch tracking origin's. reused says the worktree was there before, with
// whatever it holds.
func PrepareFixWorktree(repo, cwd, head, base string, progress func(string)) (dir string, reused bool, err error) {
	git := func(args ...string) (string, error) {
		return shell.Run("", "git", append([]string{"-C", repo}, args...)...)
	}
	// A branch made by hand may have no upstream; the agent is told it tracks origin's.
	track := func() error {
		if _, err := git("rev-parse", "--verify", "--quiet", head+"@{upstream}"); err == nil {
			return nil
		}
		_, err := git("branch", "--set-upstream-to=origin/"+head, head)
		return err
	}
	progress("Fetching " + head + "…")
	refspecs := []string{fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", head, head)}
	if base != "" {
		// The diff's left side, origin/<base>, should be current too.
		refspecs = append(refspecs, fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", base, base))
	}
	if _, err := shell.RunFor(shell.FetchTimeout, "", "git", append([]string{"-C", repo, "fetch", "--quiet", "origin"}, refspecs...)...); err != nil {
		return "", false, err
	}
	if err := ForgetGone(repo); err != nil {
		return "", false, err
	}
	list, err := git("worktree", "list", "--porcelain")
	if err != nil {
		return "", false, err
	}
	if at := CheckedOutAt(list, head); at != "" {
		progress(fmt.Sprintf("Reusing %s, where %s is checked out", paths.Tilde(at), head))
		return at, true, track()
	}
	if paths.Exists(cwd) {
		return "", false, fmt.Errorf("%s exists but isn't on %s; check %s out there or remove it", paths.Tilde(cwd), head, head)
	}
	// A local branch of that name may hold unpushed commits: check it out as is rather than reset it.
	if _, err := git("rev-parse", "--verify", "--quiet", "refs/heads/"+head); err == nil {
		if _, err := git("worktree", "add", cwd, head); err != nil {
			return "", false, err
		}
		progress(fmt.Sprintf("Created worktree %s on the local %s", paths.Tilde(cwd), head))
		return cwd, false, track()
	}
	if _, err := git("worktree", "add", "--track", "-b", head, cwd, "origin/"+head); err != nil {
		return "", false, err
	}
	progress(fmt.Sprintf("Created worktree %s on %s, tracking origin/%s", paths.Tilde(cwd), head, head))
	return cwd, false, nil
}

// CheckedOutAt is the worktree that has branch checked out, from `git worktree list --porcelain`.
func CheckedOutAt(list, branch string) string {
	dir := ""
	for _, line := range strings.Split(list, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			dir = p
		} else if line == "branch refs/heads/"+branch {
			return dir
		}
	}
	return ""
}

// branchAt is the branch the worktree at dir has checked out, from `git worktree list
// --porcelain`. dir may be gone: git lists a worktree removed by hand until it is pruned.
func branchAt(list, dir string) string {
	at := false
	for _, line := range strings.Split(list, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			// git spells the path by its real directory; the name in the same parent is the same place.
			at = filepath.Base(p) == filepath.Base(dir) && paths.SamePath(filepath.Dir(p), filepath.Dir(dir))
		} else if b, ok := strings.CutPrefix(line, "branch refs/heads/"); ok && at {
			return b
		}
	}
	return ""
}

// WorkBranch is the branch the checkout is on, for an agent that works in it without a worktree.
// The agent is told to commit on it, so it must not be the shared one.
func WorkBranch(repo string) (string, error) {
	out, err := shell.Run("", "git", "-C", repo, "branch", "--show-current")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "" || slices.Contains(DefaultBranches, branch) {
		return "", fmt.Errorf("%s is on %s; check out a work branch there or dispatch with a worktree",
			paths.Tilde(repo), cmp.Or(branch, "a detached HEAD"))
	}
	return branch, nil
}

// HeadCommit is the commit dir is on, "" when git can't tell (a repo with no commits yet).
func HeadCommit(dir string) string {
	out, err := shell.Run(dir, "git", "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// WorktreeHead is the branch checked out in dir and the commit it is on, "" for a detached HEAD or
// no checkout. Like gitDir it reads git's files rather than run git.
func WorktreeHead(dir string) (branch, commit string) {
	own := gitDir(dir)
	if own == "" {
		return "", ""
	}
	head, _ := os.ReadFile(filepath.Join(own, "HEAD"))
	ref, ok := strings.CutPrefix(strings.TrimSpace(string(head)), "ref: ")
	if !ok {
		return "", ""
	}
	branch = strings.TrimPrefix(ref, "refs/heads/")
	// A worktree's refs are its main checkout's.
	common := own
	if b, err := os.ReadFile(filepath.Join(own, "commondir")); err == nil {
		if common = strings.TrimSpace(string(b)); !filepath.IsAbs(common) {
			common = filepath.Join(own, common)
		}
	}
	if b, err := os.ReadFile(filepath.Join(common, ref)); err == nil {
		return branch, strings.TrimSpace(string(b))
	}
	packed, _ := os.ReadFile(filepath.Join(common, "packed-refs"))
	for _, l := range strings.Split(string(packed), "\n") {
		if sha, name, ok := strings.Cut(l, " "); ok && name == ref {
			return branch, sha
		}
	}
	return branch, ""
}

// keyFile is where a worktree on an agent host names its dispatch, in git's directory for that worktree:
// git status doesn't show it there, and it goes with the worktree.
const keyFile = "foreman-key"

func keyPath(dir string) (string, error) {
	out, err := shell.Run(dir, "git", "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(strings.TrimSpace(out), keyFile), nil
}

// NoteKey records key as the dispatch that works in dir.
func NoteKey(dir, key string) error {
	file, err := keyPath(dir)
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(key+"\n"), 0o644)
}

// NotedKey is the dispatch NoteKey recorded for the worktree dir is in, "" for none.
func NotedKey(dir string) string {
	file, err := keyPath(dir)
	if err != nil {
		return ""
	}
	b, _ := os.ReadFile(file)
	return strings.TrimSpace(string(b))
}

// WorkTree is the commit dir is on and the tree of what its files hold now, those not committed yet
// included. It goes by a copy of the index, so what is staged stays as it was.
func WorkTree(dir string) (commit, tree string, err error) {
	index, err := shell.Run(dir, "git", "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", "", err
	}
	tmp, err := os.MkdirTemp("", "foreman-index")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	b, err := os.ReadFile(strings.TrimSpace(index))
	if err != nil {
		return "", "", err
	}
	file := filepath.Join(tmp, "index")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return "", "", err
	}
	if _, err := shell.Run(dir, "env", "GIT_INDEX_FILE="+file, "git", "add", "-A", ":/"); err != nil {
		return "", "", err
	}
	tree, err = shell.Run(dir, "env", "GIT_INDEX_FILE="+file, "git", "write-tree")
	return HeadCommit(dir), strings.TrimSpace(tree), err
}

// SameCode is whether commit holds the files of tree, which WorkTree gave with the commit on. A
// file neither commit holds, as a scratch file left lying about, makes no difference. False when git
// can't tell, as once it has pruned the tree.
func SameCode(repo, tree, on, commit string) bool {
	if _, err := shell.Run(repo, "git", "diff", "--quiet", "--diff-filter=d", tree, commit); err != nil {
		return false
	}
	gone, err := shell.Run(repo, "git", "diff", "--name-only", "--no-renames", "--diff-filter=D", "-z", tree, commit)
	if err != nil || gone == "" {
		return err == nil
	}
	files := strings.Split(strings.TrimSuffix(gone, "\x00"), "\x00")
	was, err := shell.Run(repo, "git", append([]string{"--literal-pathspecs", "ls-tree", "-r", "--name-only", on, "--"}, files...)...)
	return err == nil && was == ""
}

func Short(sha string) string { return sha[:min(8, len(sha))] }

// RemoveWorktree runs git worktree remove on dir, without --force, and deletes branch, the one it
// had checked out, only when its tip is head, the PR's last on GitHub: then nothing is lost.
func RemoveWorktree(repo, dir, branch, head string) (deleted bool, err error) {
	if _, err := shell.Run("", "git", "-C", repo, "worktree", "remove", dir); err != nil {
		return false, err
	}
	if branch == "" || head == "" {
		return false, nil
	}
	tip, err := shell.Run("", "git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil || strings.TrimSpace(tip) != head {
		return false, nil
	}
	// -D: a squash-merged branch isn't merged as git sees it, but its tip is the PR's head.
	_, err = shell.Run("", "git", "-C", repo, "branch", "-D", branch)
	return err == nil, nil
}
