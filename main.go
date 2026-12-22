// foreman [PROJECT | JQL]: Jira board with assignees over a detail pane; Enter opens a
// dispatch form that starts Claude Code on the ticket in a git worktree, in a new Rex session.
// Tab switches to open PRs in the repos under config.PrRoots (mine with review and CI status), where
// Enter dispatches a review. This file is the command line: the commands and the board's start.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"

	"foreman/internal/cli"
	"foreman/internal/config"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/tui"
	"foreman/internal/ui"
)

const usage = `usage: foreman [PROJECT | JQL]   the board of tickets and PRs beside the queue
       foreman queue      the same, opened on the queue alone: every dispatched agent by state,
                          and PRs that need you
       foreman open [--print]   go to the foreman Rex session, starting it when it isn't running
       foreman dispatch   start an agent on a task, a ticket or a PR
       foreman agents | repos | report | screen | reply | reviewed | resume | close | wait | cleanup
                          read and steer the agents from scripts
       foreman tickets | prs | show   what the board lists, and one of its rows whole
       foreman status | assign   change a ticket in Jira
       foreman diff | codiff | evidence | log | tell   an agent's work, and what its PR needs
       foreman today | stats   what is in progress, up next and done; what the agents used
       foreman stack sync PR   merge each PR of PR's stack into the one on top of it, and push
       foreman --logout   forget the Atlassian sign-in`

// onTerminal is whether foreman's output goes to a terminal, which the board draws on.
var onTerminal = func() bool { return term.IsTerminal(os.Stdout.Fd()) }

// noTerminal is why the board doesn't start where it can't draw: in a script, or an agent's shell.
// What it was given there is more likely a command misspelt than a Jira project or a search, which
// is what the board would have taken it for.
func noTerminal(argv []string, queueOnly bool) error {
	switch {
	case queueOnly:
		return errors.New("foreman queue draws on a terminal, and its output goes to none; foreman agents lists what it shows")
	case len(argv) == 0:
		return errors.New("the board draws on a terminal, and its output goes to none; foreman --help lists the commands")
	}
	return fmt.Errorf("no command %q. The board would take it as a Jira project or a search, but it draws on a terminal, and its output goes to none\n\n%s", argv[0], usage)
}

func run() error {
	argv := os.Args[1:]
	// The whole reference in one page, for an agent that reads it unasked.
	if len(argv) > 0 && (argv[0] == "--help" || argv[0] == "-h") {
		fmt.Println(usage + "\n\n" + cli.DispatchUsage + "\n\n" + cli.CommandsUsage)
		return nil
	}
	if err := config.LoadConfig(); err != nil {
		return err
	}
	// foreman queue is the same program, opened on the queue alone.
	queueOnly := len(argv) > 0 && argv[0] == "queue"
	if queueOnly {
		argv = argv[1:]
	}
	if len(argv) > 0 && !queueOnly {
		rest := argv[1:]
		help := len(rest) > 0 && (rest[0] == "--help" || rest[0] == "-h")
		if help && argv[0] != "dispatch" && argv[0] != "queue" && argv[0] != "open" {
			fmt.Println(cli.CommandsUsage)
			return nil
		}
		switch argv[0] {
		case "dispatch":
			return cli.RunDispatch(rest)
		case "open":
			return cli.RunOpen(rest, os.Stdout)
		case "repos":
			return cli.RunRepos(rest, os.Stdout)
		case "agents":
			return cli.RunAgents(rest, os.Stdout)
		case "report":
			return cli.RunReport(rest, os.Stdout)
		case "screen":
			return cli.RunScreen(rest, os.Stdout)
		case "reply":
			return cli.RunReply(rest, os.Stdin, os.Stdout)
		case "wait":
			return cli.RunWait(rest, os.Stdout)
		case "cleanup":
			return cli.RunCleanup(rest, os.Stdout)
		case "oracle":
			return cli.RunOracle(rest, os.Stdout)
		case "today":
			return cli.RunToday(rest, os.Stdout)
		case "stats":
			return cli.RunStats(rest, os.Stdout)
		case "tickets":
			return cli.RunTickets(rest, os.Stdout)
		case "prs":
			return cli.RunPrs(rest, os.Stdout)
		case "show":
			return cli.RunShow(rest, os.Stdout)
		case "status":
			return cli.RunStatus(rest, os.Stdout)
		case "assign":
			return cli.RunAssign(rest, os.Stdout)
		case "tell":
			return cli.RunTell(rest, os.Stdout)
		case "diff":
			return cli.RunDiff(rest, os.Stdout)
		case "codiff":
			return cli.RunCodiff(rest, os.Stdout)
		case "evidence":
			return cli.RunEvidence(rest, os.Stdout)
		case "log":
			return cli.RunLog(rest, os.Stdout)
		case "reviewed":
			return cli.RunReviewed(rest, os.Stdout)
		case "resume":
			return cli.RunResume(rest, os.Stdout)
		case "close":
			return cli.RunClose(rest, os.Stdout)
		case "page":
			return cli.RunPage(rest, os.Stdout)
		case "stack":
			return cli.RunStack(rest, os.Stdout)
		case "host":
			return cli.RunHost(rest, os.Stdout)
		case "rex-plugin":
			return cli.RunRexPlugin()
		case "statusline":
			// Run by hand, there is nothing to read: a terminal would be waited on.
			var in io.Reader = os.Stdin
			if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
				in = strings.NewReader("")
			}
			return cli.RunStatusline(in, os.Stdout)
		}
	}
	if len(argv) > 0 && argv[0] == "--logout" {
		jira.SignOut()
		return nil
	}
	if !onTerminal() {
		return noTerminal(argv, queueOnly)
	}

	jql, title := cli.ParseArgs(argv)
	// The board draws at once; Jira connects on the first call, signing in through the browser if needed.
	jc := &jira.Jira{Log: ui.ShowJiraLog}
	defer jc.Close()

	m := &ui.Board{
		Jira:        jc,
		Jql:         jql,
		Title:       title,
		PrFilter:    "all",
		InFlight:    map[ui.ViewKind]bool{},
		LastLoad:    map[ui.ViewKind]time.Time{},
		StatusColor: tui.Overlay,
		Details:     map[string][]string{},
		DetailOK:    map[string]bool{},
		State:       state.Load(),
		Agents:      map[string]string{},
		Repos:       git.ListRepos(),
	}
	// The board opens on the view and the filter it was last on.
	if b := m.State.Board; b != nil {
		m.Mine = b.Mine
		if b.Prs {
			m.Tab = ui.Prs
		}
		if slices.Contains([]string{"all", "requested", "mine"}, b.PrFilter) {
			m.PrFilter = b.PrFilter
		}
	}
	q := &ui.Queue{Details: map[string][]string{}, StatusColor: tui.Overlay, State: m.State}
	ui.Prog = tea.NewProgram(ui.NewApp(m, q, queueOnly))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rex.Follow(ctx, func() { ui.Prog.Send(rex.EventMsg{}) })
	_, err := ui.Prog.Run()
	fmt.Print(ansi.ResetModeLightDark)
	if q.Reported != "" {
		// A done record outlives the program: without this the session and its items would stay marked.
		fmt.Print("\x1b]7501;state=clear\x1b\\")
	}
	return err
}

func main() {
	if err := run(); err != nil {
		code := 1
		var e cli.ExitError
		if errors.As(err, &e) {
			code = e.Code
		}
		if err.Error() != "" {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
}
