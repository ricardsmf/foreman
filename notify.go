package main

// Notifications on this Mac: a dispatch's --notify, whose click shows the agent's Rex session.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// notify shows a notification on this Mac. A click on it shows the Rex session, by ID or label, or
// foreman's own when session is "".
var notify = func(title, text, session string) error {
	notifier, _ := exec.LookPath("terminal-notifier")
	exe, _ := os.Executable()
	name, args, stdin := notifyCommand(notifier, exe, os.Getenv("PATH"), title, text, session)
	ctx, cancel := context.WithTimeout(context.Background(), shTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// rexBundle is the Rex app's bundle ID, which a click on a notification brings forward.
const rexBundle = "com.superlogical.rex"

// notifyCommand is how notify raises one: through terminal-notifier, at the path given, whose click
// runs `foreman open` on the session with the PATH foreman has, since the click's shell has
// launchd's. One osascript raises belongs to Script Editor, which a click opens; it is the fallback
// while terminal-notifier isn't installed. The text travels on stdin or as an argument, never
// inside a command or a script: it can carry an error or a task's title, quotes and all, and
// terminal-notifier reads an argument starting with [ or ( as something other than text.
func notifyCommand(notifier, exe, path, title, text, session string) (name string, args []string, stdin string) {
	if notifier == "" {
		return "osascript", []string{
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run", title, text}, ""
	}
	args = []string{"-title", title, "-activate", rexBundle}
	if exe != "" {
		click := "PATH=" + shellQuote(path) + " " + shellQuote(exe) + " open"
		if session != "" {
			click += " " + shellQuote(session)
		}
		args = append(args, "-execute", click)
	}
	return notifier, args, text
}

// shellQuote is s as one word to sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
