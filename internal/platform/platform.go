package platform

// What foreman asks of the machine it runs on that isn't one command everywhere: opening a page or
// a file for me, and raising a notification. Everything else it runs (rex, git, gh, the agent) is
// the same on each.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"foreman/internal/shell"
)

// OpenURL opens the URL in my browser; tests put a fake here. A $BROWSER that doesn't start leaves
// it to the system's opener.
var OpenURL = func(url string) {
	if startDetached(urlOpener(runtime.GOOS, os.Getenv), url) != nil {
		_ = startDetached(fileOpener(runtime.GOOS, os.Getenv), url)
	}
}

// OpenFiles opens files in their default apps; tests put a fake here.
var OpenFiles = func(paths ...string) error {
	cmd := fileOpener(runtime.GOOS, os.Getenv)
	if cmd[0] != "xdg-open" {
		return startDetached(cmd, paths...)
	}
	// xdg-open takes one file.
	for _, p := range paths {
		if err := startDetached(cmd, p); err != nil {
			return err
		}
	}
	return nil
}

// urlOpener is the command that opens a URL for me. $BROWSER comes first, when the terminal or I
// set it, the first where it lists several: a Rex terminal sets it to rex-open, which opens the
// page on the machine I sit at and forwards a link to this machine's localhost, a sign-in's
// callback included. Without it, the system's opener.
func urlOpener(goos string, env func(string) string) []string {
	first, _, _ := strings.Cut(env("BROWSER"), ":")
	if b := strings.Fields(first); len(b) > 0 {
		return b
	}
	return fileOpener(goos, env)
}

// fileOpener is the command that opens a file in its default app, or a URL in the browser: macOS's
// open. Elsewhere it is rex open inside Rex, which opens on the machine I sit at what the machine
// foreman runs on may have no screen for, else xdg-open.
func fileOpener(goos string, env func(string) string) []string {
	switch {
	case goos == "darwin":
		return []string{"open"}
	case env("REX_BLOCK") != "":
		return []string{"rex", "open"}
	}
	return []string{"xdg-open"}
}

// startDetached starts cmd with args after it and doesn't wait for it, beyond reaping it when it
// ends.
func startDetached(cmd []string, args ...string) error {
	c := exec.Command(cmd[0], append(cmd[1:len(cmd):len(cmd)], args...)...)
	if err := c.Start(); err != nil {
		return err
	}
	go func() { _ = c.Wait() }()
	return nil
}

// Offline keeps foreman from signing in to anything as me: a test's run sets it.
var Offline bool

// Notify shows a notification on this machine: a dispatch's --notify. On macOS a click on it
// shows the Rex session, by ID or label, or foreman's own when session is "". Elsewhere it goes
// through notify-send, where a desktop has it, and a click does nothing.
var Notify = func(title, text, session string) error {
	name, args, stdin := "notify-send", []string{"--app-name", "foreman", "--", title, text}, ""
	if runtime.GOOS == "darwin" {
		notifier, _ := exec.LookPath("terminal-notifier")
		exe, _ := os.Executable()
		name, args, stdin = notifyCommand(notifier, exe, os.Getenv("PATH"), title, text, session)
	}
	ctx, cancel := context.WithTimeout(context.Background(), shell.RunTimeout)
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

// notifyCommand is how notify raises one on macOS: through terminal-notifier, at the path given,
// whose click runs `foreman open` on the session with the PATH foreman has, since the click's
// shell has launchd's. One osascript raises belongs to Script Editor, which a click opens; it is
// the fallback while terminal-notifier isn't installed. The text travels on stdin or as an
// argument, never inside a command or a script: it can carry an error or a task's title, quotes
// and all, and terminal-notifier reads an argument starting with [ or ( as something other than
// text.
func notifyCommand(notifier, exe, path, title, text, session string) (name string, args []string, stdin string) {
	if notifier == "" {
		return "osascript", []string{
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run", title, text}, ""
	}
	args = []string{"-title", title, "-activate", rexBundle}
	if exe != "" {
		click := "PATH=" + ShellQuote(path) + " " + ShellQuote(exe) + " open"
		if session != "" {
			click += " " + ShellQuote(session)
		}
		args = append(args, "-execute", click)
	}
	return notifier, args, text
}

// ShellQuote is s as one word to sh.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
