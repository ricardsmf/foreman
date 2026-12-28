// foreman: starts coding agents on Jira tickets, PRs and tasks, each in a git worktree and a Rex
// session of its own, and reads and steers them. What shows them is the Rex block in rex/, over the
// commands here. This file is the command line.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"

	"foreman/internal/cli"
	"foreman/internal/config"
	"foreman/internal/jira"
)

const usage = `usage: foreman [open [--print]]   go to the foreman Rex session, its block of the queue, the tickets,
                          the PRs, today and the stats, starting it when it isn't running
       foreman dispatch   start an agent on a task, a ticket or a PR
       foreman agents | repos | report | screen | reply | answer | reviewed | resume | close | wait | cleanup
                          read and steer the agents from scripts
       foreman tickets | prs | show   what the block lists, and one of its rows whole
       foreman status | assign   change a ticket in Jira
       foreman diff | codiff | evidence | log | tell   an agent's work, and what its PR needs
       foreman today | stats   what is in progress, up next and done; what the agents used
       foreman stack sync PR   merge each PR of PR's stack into the one on top of it, and push
       foreman --logout   forget the Atlassian sign-in`

// onTerminal is whether foreman's output goes to a terminal: where it doesn't, in a script or an
// agent's shell, foreman alone doesn't take the Rex app to another session.
var onTerminal = func() bool { return term.IsTerminal(os.Stdout.Fd()) }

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
	if len(argv) == 0 {
		if !onTerminal() {
			return errors.New(usage)
		}
		return cli.RunOpen(nil, os.Stdout)
	}
	rest := argv[1:]
	if len(rest) > 0 && (rest[0] == "--help" || rest[0] == "-h") && argv[0] != "dispatch" && argv[0] != "open" {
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
	case "answer":
		return cli.RunAnswer(rest, os.Stdout)
	case "wait":
		return cli.RunWait(rest, os.Stdout)
	case "cleanup":
		return cli.RunCleanup(rest, os.Stdout)
	case "oracle":
		return cli.RunOracle(rest, os.Stdout)
	case "draft-review":
		return cli.RunDraftReview(rest, os.Stdout)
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
	case "next":
		return cli.RunNext(rest, os.Stdout)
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
	case "statusline":
		// Run by hand, there is nothing to read: a terminal would be waited on.
		var in io.Reader = os.Stdin
		if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			in = strings.NewReader("")
		}
		return cli.RunStatusline(in, os.Stdout)
	case "--logout":
		jira.SignOut()
		return nil
	}
	return fmt.Errorf("no command %q\n\n%s", argv[0], usage)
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
