// foreman [PROJECT | JQL]: Jira board with assignees over a detail pane; Enter opens a
// dispatch form that starts Claude Code on the ticket in a git worktree, in a new Rex session.
// Tab switches to open PRs in the repos under prRoots (mine with review and CI status), where
// Enter dispatches a review. This file is the command line: the commands and the board's start.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

var projectRe = regexp.MustCompile(`(?i)^[A-Z][A-Z0-9]+$`)

func parseArgs(argv []string) (jql, title string) {
	arg := strings.TrimSpace(strings.Join(argv, " "))
	if arg != "" && !projectRe.MatchString(arg) {
		return arg, "custom JQL"
	}
	project := strings.ToUpper(cmp.Or(arg, defaultProject))
	return fmt.Sprintf("project = %s AND statusCategory != Done ORDER BY updated DESC", project), project + " open tickets"
}

const usage = `usage: foreman [PROJECT | JQL]   the board of tickets and PRs beside the queue
       foreman queue      the same, opened on the queue alone: every dispatched agent by state,
                          and PRs that need you
       foreman open [--print]   go to the foreman Rex session, starting it when it isn't running
       foreman dispatch   start an agent on a task, a ticket or a PR
       foreman agents | repos | report | screen | reply | wait | cleanup
                          read and steer the agents from scripts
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
		fmt.Println(usage + "\n\n" + dispatchUsage + "\n\n" + commandsUsage)
		return nil
	}
	if err := loadConfig(); err != nil {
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
			fmt.Println(commandsUsage)
			return nil
		}
		switch argv[0] {
		case "dispatch":
			return runDispatch(rest)
		case "open":
			return runOpen(rest, os.Stdout)
		case "repos":
			return runRepos(rest, os.Stdout)
		case "agents":
			return runAgents(rest, os.Stdout)
		case "report":
			return runReport(rest, os.Stdout)
		case "screen":
			return runScreen(rest, os.Stdout)
		case "reply":
			return runReply(rest, os.Stdin, os.Stdout)
		case "wait":
			return runWait(rest, os.Stdout)
		case "cleanup":
			return runCleanup(rest, os.Stdout)
		case "oracle":
			return runOracle(rest, os.Stdout)
		case "today":
			return runToday(rest, os.Stdout)
		case "stats":
			return runStats(rest, os.Stdout)
		case "page":
			return runPage(rest, os.Stdout)
		case "stack":
			return runStack(rest, os.Stdout)
		case "host":
			return runHost(rest, os.Stdout)
		case "rex-plugin":
			return runRexPlugin()
		case "statusline":
			// Run by hand, there is nothing to read: a terminal would be waited on.
			var in io.Reader = os.Stdin
			if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
				in = strings.NewReader("")
			}
			return runStatusline(in, os.Stdout)
		}
	}
	if len(argv) > 0 && argv[0] == "--logout" {
		signOut()
		return nil
	}
	if !onTerminal() {
		return noTerminal(argv, queueOnly)
	}

	jql, title := parseArgs(argv)
	// The board draws at once; Jira connects on the first call, signing in through the browser if needed.
	jira := &Jira{log: func(l string) { prog.Send(statusMsg{strings.ReplaceAll(l, "\n", " "), cYellow, true}) }}
	defer jira.close()

	m := &model{
		jira:        jira,
		jql:         jql,
		title:       title,
		prFilter:    "all",
		inFlight:    map[viewKind]bool{},
		lastLoad:    map[viewKind]time.Time{},
		statusColor: cOverlay,
		details:     map[string][]string{},
		detailOK:    map[string]bool{},
		state:       loadState(),
		agents:      map[string]string{},
		repos:       listRepos(),
	}
	// The board opens on the view and the filter it was last on.
	if b := m.state.Board; b != nil {
		m.mine = b.Mine
		if b.Prs {
			m.view = prs
		}
		if slices.Contains([]string{"all", "requested", "mine"}, b.PrFilter) {
			m.prFilter = b.PrFilter
		}
	}
	q := &queueModel{details: map[string][]string{}, statusColor: cOverlay, state: m.state}
	prog = tea.NewProgram(newApp(m, q, queueOnly))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go followRex(ctx, func() { prog.Send(rexEventMsg{}) })
	_, err := prog.Run()
	fmt.Print(ansi.ResetModeLightDark)
	if q.reported != "" {
		// A done record outlives the program: without this the session and its items would stay marked.
		fmt.Print("\x1b]7501;state=clear\x1b\\")
	}
	return err
}

func main() {
	if err := run(); err != nil {
		code := 1
		var e exitError
		if errors.As(err, &e) {
			code = e.code
		}
		if err.Error() != "" {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
}
