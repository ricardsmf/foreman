package cli

// foreman dispatch: the board's dispatch without the board, for scripts and for an agent that
// hands work out.

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"foreman/internal/agents"
	"foreman/internal/config"
	"foreman/internal/dispatch"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/platform"
	"foreman/internal/rex"
	"foreman/internal/state"
)

const DispatchUsage = `usage: foreman dispatch [options] [TEXT | -]

With none of --ticket, --pr and --review, TEXT is the task. With one, TEXT is optional extra
context. "-" reads TEXT from stdin. Options go before TEXT.

  --repo NAME     a repo foreman repos lists, by directory name or path
                  (a ticket defaults to its project's last repo; a task without one has no repo,
                  and runs in a scratch directory of its own)
  --ticket KEY    work on a Jira ticket
  --pr REPO#N     review a pull request, e.g. reports-app#1185
  --review KEY    review the work of KEY's agent before it is pushed: the commits it made since
                  its dispatch, read by another agent in a worktree of its own. KEY is a ticket's,
                  a task's or a fix's dispatch; the review is a task of the same repo
  --fix           with --pr: fix the PR on its own branch (its review comments, or TEXT) instead
                  of reviewing it, in the worktree that has the branch, else <repo>-fix-<n>
  --draft         with --pr: the agent leaves its review on the PR as a pending one of mine, which
                  only I see, for me to edit and submit
  --no-scope      with --ticket: build it straight away. Without it the agent first scopes the
                  ticket, changing nothing, and builds that once I approve it
  --agent NAME    claude, auto or yolo (default: the repo's last, else claude)
  --effort LEVEL  low, medium, high, xhigh or max, kept when the agent is resumed (default: the
                  level saved for its model in Claude Code's settings)
  --no-worktree   work in the checkout itself, which must be on a work branch
  --poteto        follow pstack's poteto-mode skill
  --title TITLE   the task's title (default: TEXT's first line), or a fix's (default: the PR's)
  --base BRANCH   a task's worktree starts from BRANCH, origin's else the local one, for work
                  stacked on another (default: origin/develop, else origin's default branch)
  --host NAME     run a ticket's or a task's agent on that agent host, or on this machine with
                  here (default: where the ticket ran before, else the host config.json gives
                  the repo's owner, else this machine)
  --again         start even though the ticket's or PR's agent session is still open
  --notify        show the result line, or the failure, as a notification too: for a dispatch
                  started where nobody reads its output, as from Rex's command palette`

type dispatchArgs struct {
	repo, ticket, pr, review, agent, effort, title, text, host, base string
	noWorktree, poteto, again, fix, draft, notify, noScope           bool
}

func parseDispatchArgs(argv []string, stdin io.Reader) (dispatchArgs, error) {
	var a dispatchArgs
	fs := flag.NewFlagSet("dispatch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&a.repo, "repo", "", "")
	fs.StringVar(&a.ticket, "ticket", "", "")
	fs.StringVar(&a.pr, "pr", "", "")
	fs.StringVar(&a.review, "review", "", "")
	fs.StringVar(&a.agent, "agent", "", "")
	fs.StringVar(&a.effort, "effort", "", "")
	fs.StringVar(&a.title, "title", "", "")
	fs.StringVar(&a.host, "host", "", "")
	fs.StringVar(&a.base, "base", "", "")
	fs.BoolVar(&a.notify, "notify", false, "")
	fs.BoolVar(&a.noWorktree, "no-worktree", false, "")
	fs.BoolVar(&a.poteto, "poteto", false, "")
	fs.BoolVar(&a.again, "again", false, "")
	fs.BoolVar(&a.fix, "fix", false, "")
	fs.BoolVar(&a.draft, "draft", false, "")
	fs.BoolVar(&a.noScope, "no-scope", false, "")
	if err := fs.Parse(argv); err != nil {
		return a, err
	}
	a.text = strings.Join(fs.Args(), " ")
	if a.text == "-" {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return a, err
		}
		a.text = string(b)
	}
	a.text = strings.TrimSpace(a.text)
	switch {
	case a.effort != "" && !slices.Contains(agents.Efforts, a.effort):
		return a, fmt.Errorf("no effort %q: %s", a.effort, strings.Join(agents.Efforts, ", "))
	case a.draft && (a.pr == "" || a.fix):
		return a, errors.New("--draft goes with --pr, for a review")
	case a.noScope && a.ticket == "":
		return a, errors.New("--no-scope goes with --ticket: only a ticket is scoped first")
	case a.review != "" && (a.ticket != "" || a.pr != "" || a.fix || a.repo != "" || a.noWorktree || a.poteto || a.title != ""):
		return a, errors.New("--review takes only --agent, --effort and TEXT")
	case a.review != "":
	case a.ticket != "" && a.pr != "":
		return a, errors.New("--ticket and --pr don't go together")
	case a.ticket == "" && a.pr == "" && a.text == "":
		return a, errors.New("a task needs TEXT saying what to do")
	case a.ticket == "" && a.pr == "" && a.repo == "" && a.noWorktree:
		return a, errors.New("--no-worktree needs --repo: a task with no repo runs in a scratch directory")
	case a.fix && a.pr == "":
		return a, errors.New("--fix goes with --pr")
	case a.fix && (a.repo != "" || a.noWorktree || a.poteto):
		return a, errors.New("a fix takes only --agent, --effort, --title, --again and TEXT")
	case a.pr != "" && !a.fix && (a.repo != "" || a.noWorktree || a.poteto || a.title != ""):
		return a, errors.New("a review takes only --agent, --effort, --draft, --again and TEXT")
	case a.ticket != "" && a.title != "":
		return a, errors.New("--title is for a task; a ticket has its summary")
	case a.base != "" && (a.ticket != "" || a.pr != "" || a.review != "" || a.repo == "" || a.noWorktree):
		return a, errors.New("--base is for a task in a repo, in a worktree of its own")
	case a.host != "" && (a.review != "" || a.pr != ""):
		return a, errors.New("--host is for a ticket or a task: reviews and fixes of a PR run on this machine")
	}
	return a, nil
}

// resolveRepo finds a repo among repos by path or by directory name.
func resolveRepo(arg string, repos []string) (string, error) {
	if abs, err := filepath.Abs(paths.ExpandHome(arg)); err == nil && slices.Contains(repos, filepath.Clean(abs)) {
		return filepath.Clean(abs), nil
	}
	var found []string
	for _, r := range repos {
		if strings.EqualFold(filepath.Base(r), arg) {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("no repo %q under %s", arg, strings.Join(paths.MapTilde(paths.RepoRoots), " or "))
	}
	return "", fmt.Errorf("%q names %s; give its path", arg, strings.Join(paths.MapTilde(found), " and "))
}

// resolveAgent takes claude, auto or yolo, or an agent's label.
func resolveAgent(name string) (string, error) {
	switch strings.ToLower(name) {
	case "claude":
		return agents.Claude, nil
	case "auto", "claude (auto)":
		return agents.Auto, nil
	case "yolo", "claude (yolo)":
		return "Claude (yolo)", nil
	}
	return "", fmt.Errorf("no agent %q: claude, auto or yolo", name)
}

// findPr is the PR named by repo#n, with the checkout the review starts from.
func findPr(key string) (github.Pr, error) {
	pr, _, err := viewPr(key)
	return pr, err
}

// viewPr reads the PR named by repo#n from GitHub.
func viewPr(key string) (github.Pr, github.PrView, error) {
	none := github.PrView{}
	name, num, ok := strings.Cut(key, "#")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || name == "" {
		return github.Pr{}, none, fmt.Errorf("%q names no PR: want REPO#N, e.g. reports-app#1185", key)
	}
	for full, dir := range github.Checkouts() {
		_, repo, _ := strings.Cut(full, "/")
		if !strings.EqualFold(repo, name) {
			continue
		}
		pr := github.Pr{Repo: full, Number: n, Checkout: dir}
		v, err := github.ViewPr(pr)
		if err != nil {
			return github.Pr{}, none, fmt.Errorf("%s: %w", key, err)
		}
		// The board keys a PR by GitHub's name for the repo, in its case; the checkout map is lower case.
		pr.Key = fmt.Sprintf("%s#%d", githubName(v.URL, repo), n)
		pr.Summary, pr.URL, pr.Branch = v.Title, v.URL, v.HeadRefName
		return pr, v, nil
	}
	return github.Pr{}, none, fmt.Errorf("no GitHub checkout of %s under %s", name, strings.Join(paths.MapTilde(config.PrRoots), " or "))
}

// githubName is the repo's name in a PR's URL, github.com/<owner>/<name>/pull/<n>, else fallback.
func githubName(url, fallback string) string {
	parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(url, "https://"), "http://"), "/")
	if len(parts) >= 4 && parts[3] == "pull" {
		return parts[2]
	}
	return fallback
}

func RunDispatch(argv []string) error {
	if len(argv) > 0 && (argv[0] == "--help" || argv[0] == "-h") {
		fmt.Println(DispatchUsage)
		return nil
	}
	a, err := parseDispatchArgs(argv, os.Stdin)
	if err != nil {
		return fmt.Errorf("%w\n\n%s", err, DispatchUsage)
	}
	var before map[string]state.Dispatched
	if a.notify {
		before = state.Load().Dispatched
	}
	text, err := dispatchFrom(a)
	if a.notify {
		if err != nil {
			_ = platform.Notify("foreman didn't dispatch", err.Error(), "")
		} else {
			_ = platform.Notify("foreman", text, startedSession(before, state.Load().Dispatched))
		}
	}
	if err != nil {
		return err
	}
	fmt.Println(text)
	return nil
}

// dispatchFrom starts the agent the arguments ask for and returns the result line.
// startedSession is the session a dispatch started: the one a dispatch's entry names now and didn't
// before. "" when none does.
func startedSession(before, after map[string]state.Dispatched) string {
	for key, d := range after {
		if d.Session != "" && d.Session != before[key].Session {
			return d.Session
		}
	}
	return ""
}

func dispatchFrom(a dispatchArgs) (string, error) {
	var err error
	agent := ""
	if a.agent != "" {
		if agent, err = resolveAgent(a.agent); err != nil {
			return "", err
		}
	}
	progress := func(line string) { fmt.Fprintln(os.Stderr, line) }
	st, repos := state.Load(), git.ListRepos()
	repo := ""
	if a.repo != "" {
		if repo, err = resolveRepo(a.repo, repos); err != nil {
			return "", err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), dispatch.Timeout)
	defer cancel()
	jc := &jira.Jira{Log: func(l string) { fmt.Fprintln(os.Stderr, l) }}
	defer jc.Close()

	var key string
	var issue jira.Issue
	var pr github.Pr
	reviewed := ""
	switch {
	case a.review != "":
		if reviewed, err = dispatch.ReviewedDispatch(st, a.review); err != nil {
			return "", err
		}
		if h := st.Dispatched[reviewed].Host; h != "" {
			return "", fmt.Errorf("%s's worktree is on %s; a review reads it on this machine", reviewed, h)
		}
		repo = dispatch.WorkRepo(st.Dispatched[reviewed].Dir)
	case a.pr != "":
		if pr, err = findPr(a.pr); err != nil {
			return "", err
		}
		key, repo = pr.Key, pr.Checkout
		if a.fix {
			key = state.FixKey(pr.Key)
		}
	case a.ticket != "":
		key = strings.ToUpper(a.ticket)
		if repo == "" {
			if repo = st.RepoByProject[jira.Project(key)]; repo == "" {
				return "", fmt.Errorf("no repo used for %s yet; pass --repo", jira.Project(key))
			}
		}
		progress("Reading " + key + "…")
		list, _, err := jc.Issues(ctx, "key = "+key)
		if err == nil && len(list) == 0 {
			err = errors.New("not in Jira")
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", key, err)
		}
		issue = list[0]
	}

	agent = cmp.Or(agent, agents.Default(st, repo))
	if session := st.Dispatched[key].Session; key != "" && session != "" && !a.again {
		if states, err := rex.AgentStates(); err == nil && states[session] != "" {
			return "", fmt.Errorf("%s's agent session is still open (%s); pass --again to start a second agent", key, states[session])
		}
	}
	_, _ = state.Update(func(s *state.State) {
		if a.ticket != "" {
			s.RepoByProject[jira.Project(key)] = repo
		}
		s.AgentByRepo[repo] = agent
	})

	var text string
	switch {
	case reviewed != "":
		text, err = dispatch.Review(ctx, jc, dispatch.WorkReview{Key: reviewed, Agent: agent, Effort: a.effort, Context: a.text}, progress)
	case a.pr != "":
		text, err = dispatch.Pr(ctx, jc, dispatch.PrDispatch{Pr: pr, Agent: agent, Effort: a.effort, Context: a.text, Fix: a.fix, Draft: a.draft, Title: a.title}, progress)
	case a.ticket != "":
		text, err = dispatch.Ticket(ctx, jc, dispatch.Dispatch{Issue: issue, Agent: agent, Effort: a.effort, Worktree: !a.noWorktree, Poteto: a.poteto, Scope: !a.noScope, Repo: repo, Context: a.text, Host: a.host}, progress)
	default:
		text, err = dispatch.Task(dispatch.TaskDispatch{Repo: repo, Agent: agent, Effort: a.effort, Worktree: !a.noWorktree, Poteto: a.poteto, Title: a.title, Task: a.text, Host: a.host, Base: a.base}, progress)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", cmp.Or(key, reviewed, "task"), err)
	}
	return text, nil
}
