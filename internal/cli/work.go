package cli

// What the queue shows and asks of an agent's work, as commands: foreman diff, codiff, evidence,
// log and tell.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/today"
)

// inTerminal runs a program on this terminal; tests put a fake here.
var inTerminal = func(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// quickPager is how soon a pager that has nothing to scroll quits, taking its pane with it.
const quickPager = time.Second

// RunDiff shows an agent's work since its dispatch, or a review's against the PR's base, as its
// place has it.
func RunDiff(argv []string, out io.Writer) error {
	fs := newFlags("diff")
	beside, hold := fs.Bool("beside", false, ""), fs.Bool("hold", false, "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	s, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	if state.NoRepoTask(it.Key) {
		return errors.New("a task with no repo has no diff")
	}
	d := s.Dispatched[it.Key]
	d.Dir = it.Dir
	diff, err := place.Of(d).Diff(it.Key, d, it.Review())
	if err != nil {
		return err
	}
	// The pane beside shows what was fetched for it a moment ago.
	if diff.Fetch != nil && !*hold {
		if err := diff.Fetch(); err != nil {
			return fmt.Errorf("fetching %s's commits: %s", it.Key, shell.FirstLine(err.Error()))
		}
	}
	if *beside {
		if _, err := shell.Run("", "git", append(diff.Args, "--quiet")...); err == nil {
			return fmt.Errorf("%s has changed nothing", it.Key)
		}
		block := os.Getenv("REX_BLOCK")
		if block == "" {
			return errors.New("--beside opens a pane right of this one, and this is no Rex pane")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if err := rex.Client.Split(block, []string{exe, "diff", "--hold", it.Key}); err != nil {
			return fmt.Errorf("opening %s's diff: %s", it.Key, shell.FirstLine(err.Error()))
		}
		said := "✓ Opened " + it.Key + "'s diff beside"
		if diff.Note != "" {
			said += ". " + diff.Note
		}
		fmt.Fprintln(out, said)
		return nil
	}
	start := time.Now()
	err = inTerminal("git", diff.Args...)
	if *hold && (err != nil || time.Since(start) < quickPager) {
		fmt.Fprint(out, "\nenter closes this pane")
		_, _ = fmt.Scanln()
	}
	return err
}

// CodiffRefusal is why codiff can't open on the item, "" when it can. codiff's m types my comments
// into the agent's pane, so the agent has to be running.
func CodiffRefusal(it queue.Item) string {
	switch {
	case it.Kind != queue.AgentItem || it.Review():
		return "codiff is for the work of a ticket's, a task's or a fix's agent"
	case state.NoRepoTask(it.Key):
		return "A task with no repo has no diff"
	case it.Host != "":
		return "codiff runs on this machine, and " + it.Key + "'s worktree is on " + it.Host + ": its diff shows its commits"
	case !paths.Exists(it.Dir):
		return paths.Tilde(it.Dir) + " is gone"
	case it.Agent == "" || it.Block == "":
		return it.Key + "'s agent isn't running: resume it, then review its work"
	}
	return ""
}

// ReviewCmd is codiff's terminal review of dir's work: from the merge base with from to the working
// tree, untracked files too, which is what the diff shows; with no from, the uncommitted changes
// alone. --from-block names the agent's pane, which codiff sends the comments to. A bare commit would
// be read as that one commit, hence --branch.
func ReviewCmd(dir, block, from string) []string {
	cmd := []string{shell.Which("codiff"), "--tui", "--here", "--from-block", block}
	if from != "" {
		cmd = append(cmd, "--branch", from)
	}
	return append(cmd, dir)
}

// RunCodiff opens the agent's work in codiff, in a pane split right of the agent's, and prints the
// agent's session.
func RunCodiff(argv []string, out io.Writer) error {
	args, err := parseFlags(newFlags("codiff"), argv, 1)
	if err != nil {
		return err
	}
	s, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	if why := CodiffRefusal(it); why != "" {
		return errors.New(why)
	}
	if err := rex.Client.Split(it.Block, ReviewCmd(it.Dir, it.Block, place.DiffFrom(it.Dir, false, s.Dispatched[it.Key].StartedFrom))); err != nil {
		return fmt.Errorf("codiff: %s", shell.FirstLine(err.Error()))
	}
	fmt.Fprintln(out, it.Session)
	return nil
}

// RunEvidence shows an agent's screenshots, videos and captures on one page.
func RunEvidence(argv []string, out io.Writer) error {
	args, err := parseFlags(newFlags("evidence"), argv, 1)
	if err != nil {
		return err
	}
	_, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	media, captures := evidence.Evidence(state.EvidenceDir(it.Key))
	if len(media) == 0 && len(captures) == 0 {
		return fmt.Errorf("%s left no screenshots or video", it.Key)
	}
	said, err := evidence.Show(it.Key, it.Title, media)
	if err != nil {
		return err
	}
	if said != "" {
		fmt.Fprintln(out, said)
	}
	return nil
}

// RunLog prints the timeline of a dispatch, which outlives its cleanup.
func RunLog(argv []string, out io.Writer) error {
	fs := newFlags("log")
	id := fs.String("dispatch", "", "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	events, key := eventlog.Read(), args[0]
	last := *id
	for _, e := range events {
		if strings.EqualFold(e.Key, key) {
			key = e.Key
			if *id == "" {
				last = e.Dispatch
			}
		}
	}
	lines := today.Timeline(events, key, last)
	if lines == nil {
		return fmt.Errorf("the log has nothing of %s", args[0])
	}
	_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

// noAgentOnBranch is tell's exit code when no agent's worktree is on the PR's branch, so that a
// caller can start one on it.
const noAgentOnBranch = 3

// RunTell has the agent on my PR's branch merge the PR's base in, address its review threads or fix
// its CI.
func RunTell(argv []string, out io.Writer) error {
	args, err := parseFlags(newFlags("tell"), argv, 2)
	if err != nil {
		return err
	}
	what, key := args[0], args[1]
	if what != queue.StepMergeBase && what != queue.StepThreads && what != queue.StepCI {
		return usageError(fmt.Errorf("tell takes merge-base, threads or ci, not %q", what))
	}
	prs, _, err := openPrs()
	if err != nil {
		return fmt.Errorf("PRs: %w", err)
	}
	for _, p := range prs {
		if !strings.EqualFold(p.Key, key) || !p.Mine {
			continue
		}
		s, items, err := liveItems()
		if err != nil {
			return err
		}
		return tellPr(s, items, p, what, out)
	}
	return fmt.Errorf("%s is no open PR of yours", key)
}

// tellPr has the agent on my PR's branch do what the PR needs.
func tellPr(s state.State, items []queue.Item, p github.Pr, what string, out io.Writer) error {
	switch {
	case what == queue.StepMergeBase && !p.Conflict:
		return fmt.Errorf("%s doesn't conflict with its base", p.Key)
	case what == queue.StepThreads && p.Threads == 0 && p.Review != "changes":
		return fmt.Errorf("%s has no review threads to answer", p.Key)
	case what == queue.StepCI && p.CI != "failed":
		return fmt.Errorf("%s's CI doesn't fail", p.Key)
	}
	agent, ok := dispatch.BranchAgent(s, items, p)
	if !ok {
		// What a fix is to be told, for the caller that dispatches one. Its prompt has the threads.
		switch what {
		case queue.StepMergeBase:
			fmt.Fprintln(out, dispatch.ConflictAsk(p))
		case queue.StepCI:
			fmt.Fprintln(out, dispatch.CIAsk(p))
		}
		return ExitError{noAgentOnBranch, "no agent is on " + p.Key + "'s branch: a fix of the PR would be"}
	}
	// What is typed into a prompt answers it, or picks one of its choices.
	if agent.Agent == "blocked" {
		return fmt.Errorf("%s waits on you: answer it first", agent.Key)
	}
	deliver := map[string]func(state.State, queue.Item, github.Pr) (string, error){
		queue.StepMergeBase: dispatch.DeliverConflict, queue.StepThreads: dispatch.DeliverThreads, queue.StepCI: dispatch.DeliverCI,
	}[what]
	return sayDelivered(out)(deliver(s, agent, p))
}

// sayDelivered prints what an agent was told, or returns why it wasn't, in a line.
func sayDelivered(out io.Writer) func(string, error) error {
	return func(said string, err error) error {
		if err != nil {
			return errors.New(shell.FirstLine(err.Error()))
		}
		_, err = fmt.Fprintln(out, said)
		return err
	}
}

// RunNext brings a change to its next stage, as > does in the queue.
func RunNext(argv []string, out io.Writer) error {
	fs := newFlags("next")
	step := fs.String("step", "", "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	// Another run at once would do the step again: resume a closed agent twice in one worktree, say.
	unlock, err := state.LockFile(paths.StateFile + ".next.lock")
	defer unlock()
	if err != nil {
		return err
	}
	prs, _, err := openPrs()
	if err != nil {
		return fmt.Errorf("PRs: %w", err)
	}
	s, items, err := itemsWith(prs)
	if err != nil {
		return err
	}
	// A PR and an agent reviewing it share a key, and only one of them has a step.
	n := slices.IndexFunc(items, func(it queue.Item) bool { return strings.EqualFold(it.Key, args[0]) && it.Next.Do != "" })
	if n < 0 {
		if !slices.ContainsFunc(items, func(it queue.Item) bool { return strings.EqualFold(it.Key, args[0]) }) {
			return fmt.Errorf("no agent or PR %q; foreman agents --prs lists them", args[0])
		}
		return fmt.Errorf("%s has no next step now", args[0])
	}
	it := items[n]
	// The list > was pressed on may be minutes older than what GitHub says now.
	if *step != "" && *step != it.Next.Do && *step != it.Next.ID {
		return fmt.Errorf("%s has moved on: its next step is now to %s", it.Key, it.Next.Says)
	}
	p := cmp.Or(it.Pr, it.OnPr)
	switch it.Next.Do {
	case queue.StepBuild:
		return sayDelivered(out)(dispatch.DeliverBuild(s, it))
	case queue.StepCheck:
		return sayDelivered(out)(dispatch.DeliverCheck(s, it))
	case queue.StepPr:
		return sayDelivered(out)(dispatch.DeliverPr(s, it))
	case queue.StepPush:
		return sayDelivered(out)(dispatch.DeliverPush(s, it, *p))
	case queue.StepReady:
		if err := github.MarkReady(*p); err != nil {
			return errors.New(shell.FirstLine(err.Error()))
		}
		_, err := fmt.Fprintf(out, "✓ %s is ready for review\n", p.Key)
		return err
	case queue.StepMerge:
		return RunPage([]string{p.URL}, out)
	case queue.StepClean:
		return RunCleanup([]string{it.Key}, out)
	}
	return tellPr(s, items, *p, it.Next.Do, out)
}
