package main

// foreman wait: until an agent stops, and what it stopped on.

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

func runWait(argv []string, out io.Writer) error {
	fs := newFlags("wait")
	timeout := fs.Duration("timeout", 30*time.Minute, "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	key := args[0]
	look := func() (queueItem, error) {
		_, it, err := lookup(key)
		return it, err
	}
	settle := waitSettle
	if s, it, err := lookup(key); err == nil {
		settle = waitSettleFor(it, s.Dispatched[it.Key])
	}
	it, err := waitIdle(look, *timeout, settle, waitPoll, time.Sleep)
	if err != nil {
		return err
	}
	if code := writeStopped(out, it, capturePane); code != waitDone {
		return exitError{code: code}
	}
	return nil
}

// foreman wait's exit codes, one for each way it returns; 1 stays a failure to wait at all.
const (
	waitDone    = 0
	waitBlocked = 2
	waitTimeout = 4
)

// writeStopped prints the agent's key and state, the line wait has always printed, then why it
// stopped, and returns wait's exit code for that.
func writeStopped(out io.Writer, it queueItem, capture func(queueItem) (string, error)) int {
	switch {
	case it.Agent == "blocked" || it.Agent == "error":
		fmt.Fprintf(out, "%s %s\n", it.Key, it.Agent)
		screen, err := capture(it)
		if err != nil {
			fmt.Fprintf(out, "blocked: its pane can't be read: %s\n", firstLine(err.Error()))
			return waitBlocked
		}
		if it.Agent == "error" {
			fmt.Fprintln(out, "blocked: it failed; its pane shows")
		} else {
			fmt.Fprintln(out, "blocked: its pane asks")
		}
		for _, l := range paneAsks(screen) {
			fmt.Fprintln(out, "  "+l)
		}
		fmt.Fprintln(out, seenHint(it, screen))
		return waitBlocked
	}
	fmt.Fprintf(out, "%s %s\n", it.Key, cmp.Or(it.Agent, "closed"))
	if line := reportLine(it.Report); line != "" {
		fmt.Fprintln(out, "done: "+line)
	} else {
		fmt.Fprintln(out, "done: no report")
	}
	return waitDone
}

// reportLine is the report's first non-blank line without its heading marks: the outcome, as the
// agent is told to start it. Empty when there is no report.
func reportLine(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if lines := nonBlank(string(b)); len(lines) > 0 {
		return strings.TrimSpace(strings.TrimLeft(lines[0], "#"))
	}
	return ""
}

const (
	waitPoll = 2 * time.Second
	// waitSettle is how long wait gives an agent that isn't working to start: a reply sent just
	// before takes a moment to show as working.
	waitSettle = 10 * time.Second
)

// waitSettleFor is how long wait gives the agent to start working: what its place gives one just
// started, open with no state of its own yet and no report, which is longer on another machine.
func waitSettleFor(it queueItem, d Dispatched) time.Duration {
	if it.Agent == "open" && it.Report == "" {
		return placeOf(d).settle()
	}
	return waitSettle
}

// waitIdle polls look until the agent stops working: it is blocked, fails, finishes or its
// session closes. An agent not working at the start gets settle to begin.
func waitIdle(look func() (queueItem, error), timeout, settle, poll time.Duration, sleep func(time.Duration)) (queueItem, error) {
	started := false
	for waited := time.Duration(0); ; waited += poll {
		it, err := look()
		if err != nil {
			return it, err
		}
		switch {
		case it.Agent == "working":
			started = true
		case started || waited >= settle:
			return it, nil
		}
		if waited >= timeout {
			return it, exitError{waitTimeout, fmt.Sprintf("%s is still working after %s", it.Key, timeout)}
		}
		sleep(poll)
	}
}
