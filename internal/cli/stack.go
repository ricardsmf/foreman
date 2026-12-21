package cli

// foreman stack sync: carry a change up a stack of my PRs, as I would by hand. From the PR named
// up, each PR's branch merges its base from origin, with a merge commit, and is pushed without
// force, so the PR on top of it then merges what was just pushed.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"foreman/internal/config"
	"foreman/internal/dispatch"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/platform"
	"foreman/internal/queue"
	"foreman/internal/shell"
)

// A syncStep is one PR of a stack sync: its branch merges origin/<its base>, the base GitHub has
// for it. On is the open PR of mine whose branch that base is; nil when it is develop, or the
// branch of a PR since merged that GitHub hasn't moved this one off.
type syncStep struct {
	Pr github.Pr
	On *github.Pr
}

// parseStackPr reads a PR given as 1635, #1635 or reports-app#1635; repo is --repo's.
func parseStackPr(arg, repo string) (string, int, error) {
	name, num, found := strings.Cut(arg, "#")
	if !found {
		name, num = "", arg
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return "", 0, fmt.Errorf("%q isn't a PR: give its number, e.g. 1635 or reports-app#1635", arg)
	}
	if name != "" && repo != "" && !strings.EqualFold(name, repo) {
		return "", 0, fmt.Errorf("%s is in %s, and --repo says %s", arg, name, repo)
	}
	return cmp.Or(name, repo), n, nil
}

// prRepo is the repo's name in a PR's key, repo#n.
func prRepo(p github.Pr) string {
	name, _, _ := strings.Cut(p.Key, "#")
	return name
}

// findStack is the sync of the stack my open PR repo#n is in: that PR, then each PR stacked on it,
// directly or through others, after the one it is stacked on. repo "" takes the PR in whichever
// repo has it.
func findStack(prs []github.Pr, repo string, n int) ([]syncStep, error) {
	var found []github.Pr
	for _, p := range prs {
		if p.Mine && p.Number == n && (repo == "" || strings.EqualFold(prRepo(p), repo)) {
			found = append(found, p)
		}
	}
	where := ""
	if repo != "" {
		where = " in " + repo
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no open PR of yours is #%d%s", n, where)
	case 1:
	default:
		keys := make([]string, len(found))
		for i, p := range found {
			keys[i] = p.Key
		}
		slices.Sort(keys)
		return nil, fmt.Errorf("#%d is %s; pass --repo", n, strings.Join(keys, " and "))
	}
	start := found[0].Key
	order := queue.StackOrder(prs)
	// above is whether the PR is start or stacked on it; a loop of bases reaches neither.
	above := func(key string) bool {
		seen := map[string]bool{}
		for !seen[key] {
			if key == start {
				return true
			}
			seen[key] = true
			on := order[key].Parent
			if on == nil {
				return false
			}
			key = on.Key
		}
		return false
	}
	var steps []syncStep
	for _, p := range prs {
		if p.Mine && above(p.Key) {
			steps = append(steps, syncStep{Pr: p, On: order[p.Key].Parent})
		}
	}
	slices.SortFunc(steps, func(a, b syncStep) int { return order[a.Pr.Key].Order - order[b.Pr.Key].Order })
	return steps, nil
}

// A synced is what a stack sync did with one PR, or, dry, would do.
type synced struct {
	Pr      github.Pr
	Text    string
	Stopped bool
	// Conflict is the files a merge of the PR's base conflicted in, "" without one.
	Conflict []string
}

// stackSync runs the steps in the repo's main checkout.
type stackSync struct {
	repo     string
	dryRun   bool
	progress func(string)
	// changed is the branches this sync pushed, or, dry, would push.
	changed map[string]bool
}

func (s *stackSync) git(dir string, args ...string) (string, error) {
	out, err := shell.RunFor(shell.FetchTimeout, "", "git", append([]string{"-C", dir}, args...)...)
	return strings.TrimSpace(out), err
}

// rev is the commit ref names, "" when there is none.
func (s *stackSync) rev(ref string) string {
	out, err := s.git(s.repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

// has is whether commit is in the history of tip.
func (s *stackSync) has(tip, commit string) bool {
	_, err := s.git(s.repo, "merge-base", "--is-ancestor", commit, tip)
	return err == nil
}

// syncStack fetches origin and runs the steps in turn, stopping at the first that can't go on.
// Each one after that is "not reached".
func syncStack(steps []syncStep, dryRun bool, progress func(string)) ([]synced, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	repo := steps[0].Pr.Checkout
	if repo == "" {
		return nil, fmt.Errorf("no checkout of %s under %s", steps[0].Pr.Repo, strings.Join(paths.MapTilde(config.PrRoots), " or "))
	}
	s := &stackSync{repo: repo, dryRun: dryRun, progress: progress, changed: map[string]bool{}}
	progress("Fetching origin…")
	// A sync from stale refs would merge an old base: stop rather than carry on, as a dispatch does.
	if _, err := s.git(repo, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return nil, fmt.Errorf("fetching origin: %s", shell.FirstLine(err.Error()))
	}
	// A worktree removed by hand still holds its branch for git until it is pruned.
	if err := git.ForgetGone(repo); err != nil {
		return nil, err
	}
	var out []synced
	for n, st := range steps {
		r := s.step(st)
		out = append(out, r)
		if r.Stopped {
			for _, rest := range steps[n+1:] {
				out = append(out, synced{Pr: rest.Pr, Text: "not reached"})
			}
			break
		}
	}
	return out, nil
}

// step merges origin/<base> into the PR's branch and pushes it, when the branch doesn't have its
// base yet or has commits origin hasn't. It works in the worktree that has the branch checked out,
// only while that has no uncommitted changes, else in a temporary one it removes after.
func (s *stackSync) step(st syncStep) synced {
	p := st.Pr
	head, base := p.Branch, p.Base
	stop := func(why string) synced { return synced{Pr: p, Text: "stopped: " + why, Stopped: true} }
	if head == "" || base == "" {
		return stop("GitHub gave no head or base branch for it")
	}
	originHead := s.rev("refs/remotes/origin/" + head)
	if originHead == "" {
		return stop("origin has no " + head)
	}
	baseTip := s.rev("refs/remotes/origin/" + base)
	if baseTip == "" {
		return stop(fmt.Sprintf("origin has no %s, its base: merged and deleted, with GitHub yet to move #%d onto develop?", base, p.Number))
	}
	// The local branch, where there is one, is what gets pushed: it may hold commits origin hasn't.
	local, tip := s.rev("refs/heads/"+head), originHead
	ahead, behind := 0, 0
	if local != "" {
		counts, err := s.git(s.repo, "rev-list", "--left-right", "--count", local+"..."+originHead)
		if f := strings.Fields(counts); err == nil && len(f) == 2 {
			ahead, _ = strconv.Atoi(f[0])
			behind, _ = strconv.Atoi(f[1])
		}
		switch {
		case ahead > 0 && behind > 0:
			return stop(fmt.Sprintf("the local %s and origin's have parted (%s here, %d there): bring them together first", head, commits(ahead), behind))
		case behind == 0:
			tip = local
		}
	}
	// In a dry run the base may not have moved yet: the PR under it would push first.
	pending := s.dryRun && s.changed[base]
	merge := pending || !s.has(tip, baseTip)
	if !merge && ahead == 0 {
		return synced{Pr: p, Text: "up to date"}
	}
	list, err := s.git(s.repo, "worktree", "list", "--porcelain")
	if err != nil {
		return stop(shell.FirstLine(err.Error()))
	}
	dir := git.CheckedOutAt(list, head)
	if dir != "" {
		if status, err := s.git(dir, "status", "--porcelain", "--untracked-files=no"); err != nil || status != "" {
			return stop(paths.Tilde(dir) + " has uncommitted changes; commit or stash them there, then sync again")
		}
	}
	where := "in a temporary worktree"
	if dir != "" {
		where = "in " + paths.Tilde(dir)
	}
	if s.dryRun {
		return s.plan(st, tip, baseTip, ahead, behind, merge, pending, where)
	}

	work := dir
	if work == "" {
		tmp, err := os.MkdirTemp("", "foreman-stack-")
		if err != nil {
			return stop(err.Error())
		}
		defer os.RemoveAll(tmp)
		work = filepath.Join(tmp, filepath.Base(s.repo))
		// On the local branch, so it ends where origin's does; else detached at origin's.
		add := []string{"worktree", "add", "--quiet", work, head}
		if local == "" {
			add = []string{"worktree", "add", "--quiet", "--detach", work, originHead}
		}
		if _, err := s.git(s.repo, add...); err != nil {
			return stop("creating a temporary worktree: " + shell.FirstLine(err.Error()))
		}
		// The directory goes with tmp whatever git says.
		defer func() { _, _ = s.git(s.repo, "worktree", "remove", "--force", work) }()
	}
	if behind > 0 {
		s.progress(fmt.Sprintf("#%d: fast-forwarding %s to origin's, %s", p.Number, head, where))
		if _, err := s.git(work, "merge", "--quiet", "--ff-only", "origin/"+head); err != nil {
			return stop("fast-forwarding to origin/" + head + ": " + shell.FirstLine(err.Error()))
		}
	}
	if merge {
		s.progress(fmt.Sprintf("#%d: merging origin/%s into %s, %s", p.Number, base, head, where))
		if _, err := s.git(work, "merge", "--no-ff", "--no-edit", "origin/"+base); err != nil {
			files, _ := s.git(work, "diff", "--name-only", "--diff-filter=U")
			if _, inMerge := s.git(work, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); inMerge == nil || files != "" {
				_, _ = s.git(work, "merge", "--abort")
			}
			if files != "" {
				r := stop(fmt.Sprintf("merging origin/%s conflicts in %s; the merge is aborted, nothing pushed", base, strings.Join(strings.Fields(files), ", ")))
				r.Conflict = strings.Fields(files)
				return r
			}
			return stop(fmt.Sprintf("merging origin/%s: %s; nothing pushed", base, shell.FirstLine(err.Error())))
		}
	}
	now, _ := s.git(work, "rev-parse", "HEAD")
	s.progress(fmt.Sprintf("#%d: pushing %s", p.Number, head))
	if _, err := s.git(work, "push", "--quiet", "origin", "HEAD:refs/heads/"+head); err != nil {
		kept := "the merge is in " + paths.Tilde(dir)
		switch {
		case dir == "" && local == "":
			kept = "the merge went with the temporary worktree"
		case dir == "":
			kept = "the merge is on the local " + head
		}
		return stop(fmt.Sprintf("pushing %s: %s; %s", head, shell.FirstLine(err.Error()), kept))
	}
	s.changed[head] = true
	did := "pushed"
	if merge {
		did = "merged " + base + ", pushed"
	}
	return synced{Pr: p, Text: fmt.Sprintf("%s %s..%s", did, git.Short(originHead), git.Short(now))}
}

// plan is what step would do, for a dry run: a merge that would conflict stops it there, as the
// sync would.
func (s *stackSync) plan(st syncStep, tip, baseTip string, ahead, behind int, merge, pending bool, where string) synced {
	p := st.Pr
	var do []string
	if behind > 0 {
		do = append(do, fmt.Sprintf("fast-forward to origin's %s", commits(behind)))
	}
	switch {
	case pending:
		do = append(do, fmt.Sprintf("merge %s once #%d is pushed", p.Base, st.On.Number))
	case merge:
		if behind > 0 {
			tip = s.rev("refs/remotes/origin/" + p.Branch)
		}
		count, _ := s.git(s.repo, "rev-list", "--count", tip+".."+baseTip)
		missing, _ := strconv.Atoi(count)
		// merge-tree exits 1 with the conflicted files under the tree it would write.
		out, err := s.git(s.repo, "merge-tree", "--write-tree", "--name-only", "--no-messages", tip, baseTip)
		if lines := strings.Fields(out); err != nil && len(lines) > 1 {
			return synced{Pr: p, Text: fmt.Sprintf("would stop: merging origin/%s conflicts in %s", p.Base, strings.Join(lines[1:], ", ")), Stopped: true, Conflict: lines[1:]}
		}
		what := fmt.Sprintf("merge origin/%s (%s)", p.Base, commits(missing))
		if st.On == nil && !slices.Contains(git.DefaultBranches, p.Base) {
			what += ", which is no open PR of yours"
		}
		do = append(do, what)
	}
	if ahead > 0 {
		do = append(do, fmt.Sprintf("push %s not on origin yet", commits(ahead)))
	}
	if merge {
		do = append(do, "push")
	}
	s.changed[p.Branch] = true
	return synced{Pr: p, Text: "would " + strings.Join(do, ", ") + ", " + where}
}

func commits(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return fmt.Sprintf("%d commits", n)
}

// writeSynced prints a line per PR, then, for a conflict, how to hand it to an agent: the ask
// the queue's m types, as a fix's extra context.
func writeSynced(out io.Writer, results []synced) error {
	keyW, branchW := 0, 0
	for _, r := range results {
		keyW, branchW = max(keyW, len(r.Pr.Key)), max(branchW, len(r.Pr.Branch))
	}
	var b strings.Builder
	for _, r := range results {
		fmt.Fprintf(&b, "%-*s  %-*s  %s\n", keyW, r.Pr.Key, branchW, r.Pr.Branch, r.Text)
	}
	for _, r := range results {
		if len(r.Conflict) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s conflicts with %s. Hand it to an agent with m on its row in the queue, once GitHub marks it conflicting, or:\n  foreman dispatch --pr %s --fix %s\n",
			r.Pr.Key, r.Pr.Base, r.Pr.Key, platform.ShellQuote(dispatch.ConflictAsk(r.Pr)))
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func RunStack(argv []string, out io.Writer) error {
	if len(argv) == 0 || argv[0] != "sync" {
		return usageError(errors.New("foreman stack takes sync"))
	}
	fs := newFlags("stack sync")
	repo := fs.String("repo", "", "")
	dryRun := fs.Bool("dry-run", false, "")
	keys, err := parseFlags(fs, argv[1:], 1)
	if err != nil {
		return err
	}
	name, n, err := parseStackPr(keys[0], *repo)
	if err != nil {
		return usageError(err)
	}
	progress := func(line string) { fmt.Fprintln(os.Stderr, line) }
	progress("Reading your open PRs…")
	prs, _, err := github.OpenPrs()
	if err != nil {
		return fmt.Errorf("listing open PRs: %w", err)
	}
	steps, err := findStack(prs, name, n)
	if err != nil {
		return err
	}
	results, err := syncStack(steps, *dryRun, progress)
	if err != nil {
		return err
	}
	if err := writeSynced(out, results); err != nil {
		return err
	}
	if slices.ContainsFunc(results, func(r synced) bool { return r.Stopped }) {
		return ExitError{Code: 1}
	}
	return nil
}
