package cli

// The queue's reads and replies as commands, for scripts and for an agent that keeps track of the
// others: foreman agents, report, screen, reply, answer, wait and cleanup.

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"foreman/internal/config"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/today"
)

const CommandsUsage = `usage: foreman agents [--json] [--prs | --last-prs] [--upkeep]
                                          every dispatched agent, by queue group. --prs: my open PRs too,
                                          and those that ask for my review; --last-prs: as --prs --upkeep
                                          last loaded them. --upkeep: do what the queue does as it reads,
                                          too: log new reports and, with --prs, the PRs that opened or
                                          ended, and clean up after those
       foreman repos [--json] [--in DIR] [--origin URL]
                                          the repos a dispatch takes, each with the agent it starts
                                          on; the one DIR is in (default: this directory) reads here,
                                          as does one whose origin is URL's owner/name
       foreman report KEY                the agent's report, its evidence files, its oracles and what m and T
                                          in the queue told it
       foreman screen [--lines N] KEY     the end of the agent's pane (0: all of it), then its seen token
       foreman reply [--now] [--seen TOKEN] KEY TEXT|-
                                          paste TEXT in the agent's pane and press enter (options before KEY).
                                          --seen TOKEN: refuse unless the pane still shows what screen or
                                          agents --json printed TOKEN for; answer what you read with it
       foreman answer --seen TOKEN KEY yes|no
                                          answer the permission prompt the agent waits on: yes presses enter
                                          in its pane, no presses escape, once, and only while the pane still
                                          shows what TOKEN stands for. Not for a dispatched agent to run
       foreman oracle run [--stays-green] NAME -- CMD…
                                          from an agent: run CMD here as the oracle NAME and record how it
                                          exits, 0 being green, and the code it ran on. My queue counts them
                                          (3/5 green), and one is stale once other code is committed.
                                          --stays-green: nothing can make it red first, as for a refactor
       foreman oracle claim [--stays-green] NAME red|green [NOTE]
                                          from an agent: record the result of a check that is no command,
                                          which my queue marks as claimed
       foreman draft-review               from the agent of a review dispatched with --draft: leave what it wrote
                                          to review.json, beside its report, on the PR as a pending review of
                                          mine. It never submits one
       foreman wait [--timeout D] KEY     block until the agent stops working (default 30m); print
                                          KEY and its state, then why it stopped, by exit code:
                                          0 done (idle, done, closed): the report's first line
                                          2 blocked (blocked, error): what its pane asks, and the seen
                                            token reply --seen takes, as screen prints it
                                          4 timeout: still working after D, on stderr
                                          1 wait failed, as for an unknown KEY
       foreman cleanup [--dry-run | --json] [KEY…]
                                          remove finished worktrees, as ^x in the block. --json lists what
                                          it could remove, and removes nothing
       foreman tickets [--json] [--upkeep] [PROJECT | JQL]
                                          the default project's open tickets, or the project's or the search's.
                                          --upkeep: log the dispatched ones that are Done, and drop from the
                                          queue the closed agents whose work is over
       foreman prs [--json]               the open PRs of the repos checked out here, as the block lists them
       foreman show KEY|REPO#N            a ticket, or a PR, as markdown
       foreman status [--json] KEY [STATUS]
                                          the statuses Jira lets the ticket take now, or move it to STATUS
                                          (a status, a transition's name or its id)
       foreman assign [--json] [--find TEXT] KEY [me | none | WHO]
                                          who can be assigned the ticket, or assign it to WHO (a name, an
                                          e-mail or an account id)
       foreman next [--step STEP] KEY     bring the change of KEY, a dispatch or a PR of mine, to its next stage,
                                          as > in the queue: agents --json has the step as next. --step:
                                          only when that, its id or its do, is still the step. Exit 3 as
                                          tell's
       foreman tell merge-base|threads|ci PR
                                          have the agent on my PR's branch merge its base in, address its
                                          review threads or fix its CI. Exit 3 when no agent is on the
                                          branch
       foreman diff [--beside] KEY        the agent's work since its dispatch, in git's pager; --beside: in a
                                          pane right of this one
       foreman codiff KEY                 that diff in codiff, right of the agent's pane
       foreman evidence KEY               its screenshots, videos and captures in a browser beside this pane
       foreman log [--dispatch ID] KEY    what the event log has of KEY's last dispatch, or of ID
       foreman reviewed [--pr] KEY        take the agent, or with --pr a PR, out of what waits on me until
                                          it has something new, as x in the queue
       foreman resume KEY                 reopen a closed agent on its latest conversation; print its session
       foreman close [--now] KEY          close the agent's session (--now: even while it works)
       foreman close --drop KEY           take a closed agent off the queue; its worktree and report stay
       foreman page [--in DIR] [KEY|URL]  open the PR of the dispatch that runs in this pane, or of KEY's (else
                                          its ticket; with no dispatch, the PR of DIR's branch), or URL, in a
                                          browser beside the pane
       foreman today [--json]             the dispatches in progress, my tickets no agent is on yet, and
                                          what got done since yesterday: tickets done, PRs of mine merged
       foreman stats [--days N] [--by ticket|repo] [--json]
                                          what the agents used today (--days 7: the last seven days): cost
                                          at API prices, tokens and time worked, a dispatch or a repo a row
       foreman stack sync [--repo NAME] [--dry-run] PR
                                          carry PR (1635 or reports-app#1635) up its stack of my open PRs:
                                          from PR up, each branch merges origin/<its base> with a merge
                                          commit and is pushed without force, in the worktree that has it
                                          when that is clean, else in a temporary one. Stops at a conflict
                                          (merge aborted), an unclean worktree or a failed push.
                                          --dry-run: say what each would do, changing nothing

KEY is a dispatch's key (FLD-1700, reports-app#1185, fix:reports-app#1185, task:foreman-3), in
any case.`

// An agentInfo is a queue item as the agents command reports it.
type agentInfo struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`  // ticket, review, fix, task, pr
	Group string `json:"group"` // needs you, review, owed, working, waiting, idle, closed
	// State is what the agent reports to Rex (working, blocked, error, done, idle, open), closed
	// when its session is, or unreachable when its host doesn't answer.
	State string `json:"state"`
	Host  string `json:"host,omitempty"` // the agent host it runs on
	Title string `json:"title"`
	// Doing is what the agent says it is doing, when it does.
	Doing string `json:"doing,omitempty"`
	Repo  string `json:"repo,omitempty"`
	// Stage is how far its change has come: to scope, scoped, built, checked, PR, in review, merged, on main or
	// dropped. Next is what foreman next would do on it.
	Stage string      `json:"stage,omitempty"`
	Next  *queue.Step `json:"next,omitempty"`
	// Asks is what its report asks me.
	Asks string `json:"asks,omitempty"`
	// InPr is the open PR of mine that holds the agent's work, and Kept why its worktree stayed
	// when its PR ended.
	InPr    string `json:"inPr,omitempty"`
	Kept    string `json:"kept,omitempty"`
	Agent   string `json:"agent,omitempty"` // Claude, Claude (auto), Claude (yolo)
	Session string `json:"session,omitempty"`
	// Pane is the agent's pane in its session.
	Pane string `json:"pane,omitempty"`
	// WaitsFor is what a blocked agent says it waits for: permission, question or auth. A PR's is
	// what it waits on, as its row in the queue says it.
	WaitsFor string `json:"waitsFor,omitempty"`
	// Ports are what the programs in the agent's session listen on, such as its dev server.
	Ports       []agentPort `json:"ports,omitempty"`
	Dir         string      `json:"dir,omitempty"`
	Report      string      `json:"report,omitempty"`
	ReportAt    *time.Time  `json:"reportAt,omitempty"`
	Screenshots int         `json:"screenshots,omitempty"`
	Videos      int         `json:"videos,omitempty"`
	// Seen is the token reply --seen takes, for what the pane shows now.
	Seen string `json:"seen,omitempty"`
	// Oracles are the checks it recorded with foreman oracle: each one's last result, and whether
	// it was ever red. OracleCount is how they stand, in a few words.
	Oracles     []evidence.Oracle `json:"oracles,omitempty"`
	OracleCount string            `json:"oracleCount,omitempty"`
	URL         string            `json:"url,omitempty"`    // a PR's
	Status      string            `json:"status,omitempty"` // a PR's: approved, changes, conflict…
	News        string            `json:"news,omitempty"`   // what someone else did on a PR that I haven't seen
	// Since is when a PR was made, or left draft, or when one asked for my review.
	Since *time.Time `json:"since,omitempty"`
	// Drafted is the page of the pending review an agent left on the PR.
	Drafted string `json:"drafted,omitempty"`
}

// An agentPort is a TCP port the agent's session listens on, the program that holds it and where
// a browser opens it.
type agentPort struct {
	Port    int    `json:"port"`
	Process string `json:"process,omitempty"`
	URL     string `json:"url"`
}

func KindName(it queue.Item) string {
	if it.Kind == queue.PrItem {
		return "pr"
	}
	return today.KeyKind(it.Key)
}

func AgentInfoOf(it queue.Item, s state.State) agentInfo {
	a := agentInfo{
		Key: it.Key, Kind: KindName(it), Group: GroupNames[it.Group], State: cmp.Or(it.Agent, "closed"), Host: it.Host,
		Title: it.Title, Session: it.Session, Pane: it.Block, WaitsFor: it.Waits, Dir: it.Dir, Report: it.Report,
		Screenshots: it.Shots, Videos: it.Videos, Oracles: it.Oracles, OracleCount: evidence.OracleCount(it.Oracles), Agent: s.Dispatched[it.Key].Agent,
		Doing: it.Doing, Repo: it.Repo, InPr: it.InPr, Kept: it.Kept, Drafted: it.Drafted,
		Stage: it.Stage.String(), Asks: it.Asks,
	}
	if it.Next.Do != "" {
		a.Next = &it.Next
	}
	if it.Kind == queue.PrItem {
		since := it.When
		a.News, a.Since = it.News, &since
		a.State, a.Session, a.Pane, a.URL, a.Status, a.WaitsFor, a.Agent = "", "", "", it.Pr.URL, it.Pr.Status, it.Wait, ""
		return a
	}
	for _, p := range it.Ports {
		a.Ports = append(a.Ports, agentPort{Port: p.Port, Process: p.Proc, URL: p.Url()})
	}
	if it.Report != "" {
		at := it.When
		a.ReportAt = &at
	}
	return a
}

// liveItems is the queue's list, from the state file, the open sessions and the PRs as the block last
// loaded them.
func liveItems() (state.State, []queue.Item, error) { return itemsWith(lastPrs()) }

func itemsWith(prs []github.Pr) (state.State, []queue.Item, error) {
	place.SyncHosts(state.Load())
	sessions, err := rex.AgentSessions()
	if err != nil {
		return state.State{}, nil, fmt.Errorf("listing Rex sessions: %w", err)
	}
	s := state.Load()
	return s, queue.Items(s, sessions, prs), nil
}

// findItem is the agent with the key, in any case.
func findItem(items []queue.Item, key string) (queue.Item, error) {
	for _, it := range items {
		if it.Kind == queue.AgentItem && strings.EqualFold(it.Key, key) {
			return it, nil
		}
	}
	return queue.Item{}, fmt.Errorf("no dispatched agent %q; foreman agents lists them", key)
}

func lookup(key string) (state.State, queue.Item, error) {
	s, items, err := liveItems()
	if err != nil {
		return s, queue.Item{}, err
	}
	it, err := findItem(items, key)
	return s, it, err
}

func RunAgents(argv []string, out io.Writer) error {
	fs := newFlags("agents")
	asJSON := fs.Bool("json", false, "")
	withPrs := fs.Bool("prs", false, "")
	withLast := fs.Bool("last-prs", false, "")
	upkeep := fs.Bool("upkeep", false, "")
	if _, err := parseFlags(fs, argv, 0); err != nil {
		return err
	}
	if *withPrs && *withLast {
		return usageError(errors.New("--prs and --last-prs don't go together"))
	}
	place.SyncHosts(state.Load())
	sessions, err := rex.AgentSessions()
	if err != nil {
		return fmt.Errorf("listing Rex sessions: %w", err)
	}
	var prs []github.Pr
	if *withPrs {
		if prs, _, err = openPrs(); err != nil {
			return fmt.Errorf("PRs: %w", err)
		}
	} else if *withLast {
		prs = lastPrs()
	}
	if *upkeep {
		keepAgents(sessions)
		if *withPrs {
			// After the list is printed: a worktree that goes takes git a while.
			defer keepPrs(prs, os.Stderr)
		}
	}
	s := state.Load()
	infos := []agentInfo{}
	items := queue.Items(s, sessions, prs)
	for _, it := range items {
		infos = append(infos, AgentInfoOf(it, s))
	}
	if *asJSON {
		addSeen(infos, items, queue.CapturePane)
		return printJSON(out, infos)
	}
	return writeAgents(out, infos)
}

// writeAgents prints one agent a line: group, key, state, title.
func writeAgents(out io.Writer, infos []agentInfo) error {
	keyW := 4
	for _, a := range infos {
		keyW = max(keyW, len(a.Key))
	}
	for _, a := range infos {
		state := a.State
		switch {
		case a.Kind == "pr":
			state = a.Status
		}
		note := ""
		if a.Report != "" {
			note = "  report"
		}
		if a.OracleCount != "" {
			note += "  " + a.OracleCount
		}
		for _, p := range a.Ports {
			note += "  " + p.URL
		}
		if _, err := fmt.Fprintf(out, "%-9s  %-*s  %-8s  %s%s\n", a.Group, keyW, a.Key, state, a.Title, note); err != nil {
			return err
		}
	}
	return nil
}

func RunReport(argv []string, out io.Writer) error {
	fs := newFlags("report")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	_, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	if it.Report == "" {
		return fmt.Errorf("%s has written no report yet (%s)", it.Key, cmp.Or(it.Agent, "closed"))
	}
	b, err := os.ReadFile(it.Report)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, strings.TrimRight(string(b), "\n"))
	media, captures := evidence.Evidence(filepath.Dir(it.Report))
	if files := append(media, captures...); len(files) > 0 {
		fmt.Fprint(out, "\n## Evidence\n\n")
		for _, f := range files {
			fmt.Fprintln(out, "- "+f)
		}
	}
	for _, lines := range [][]string{evidence.OracleLines(it.Oracles), eventlog.MessageLines(eventlog.ReadMessages(it.Key))} {
		if len(lines) > 0 {
			fmt.Fprintln(out, "\n"+strings.Join(lines, "\n"))
		}
	}
	return nil
}

// An ExitError ends foreman with its code, printing its message when it has one.
type ExitError struct {
	Code int
	msg  string
}

func (e ExitError) Error() string { return e.msg }

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags parses argv, options before or after the keys, and returns the keys: exactly args
// of them, or any number when args is -1.
func parseFlags(fs *flag.FlagSet, argv []string, args int) ([]string, error) {
	var keys []string
	for {
		if err := fs.Parse(argv); err != nil {
			return nil, usageError(err)
		}
		if fs.NArg() == 0 {
			break
		}
		keys, argv = append(keys, fs.Arg(0)), fs.Args()[1:]
	}
	if args >= 0 && len(keys) != args {
		return nil, usageError(fmt.Errorf("%s takes %d argument(s), got %d", fs.Name(), args, len(keys)))
	}
	return keys, nil
}

func usageError(err error) error { return fmt.Errorf("%w\n\n%s", err, CommandsUsage) }

var projectRe = regexp.MustCompile(`(?i)^[A-Z][A-Z0-9]+$`)

// ParseArgs is the JQL that a project, a JQL or neither asks for.
func ParseArgs(argv []string) string {
	arg := strings.TrimSpace(strings.Join(argv, " "))
	if arg != "" && !projectRe.MatchString(arg) {
		return arg
	}
	project := strings.ToUpper(cmp.Or(arg, config.DefaultProject))
	return fmt.Sprintf("project = %s AND statusCategory != Done ORDER BY updated DESC", project)
}

var GroupNames = map[queue.Group]string{queue.NeedsYou: "needs you", queue.ToReview: "review", queue.Owed: "owed", queue.Working: "working", queue.Waiting: "waiting", queue.Idle: "idle", queue.Closed: "closed"}

// addSeen gives each agent with an open session its seen token, reading the panes side by side.
// An agent whose pane can't be read gets none.
func addSeen(infos []agentInfo, items []queue.Item, capture func(queue.Item) (string, error)) {
	var wg sync.WaitGroup
	for n, it := range items {
		if it.Kind != queue.AgentItem || it.Agent == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if screen, err := capture(it); err == nil {
				infos[n].Seen = queue.SeenToken(it.Agent, screen)
			}
		}()
	}
	wg.Wait()
}
