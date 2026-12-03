package main

// foreman watch: what looks after the watchers, the board open or not. It starts one whose session
// is gone, wakes each when a PR of its changed or its time came, and tells me what the queue would
// show if I were looking: a watcher or a dispatched agent that waits on me or failed.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	// rexWait is how often foreman watch looks for Rex while it isn't answering.
	rexWait = 15 * time.Second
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
// inside a command or a script: a watcher's status can carry what the author of a PR wrote, and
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

// A watchLoop is what foreman watch remembers between polls, so it says each thing once.
type watchLoop struct {
	note     func(text string, c color.Color)
	lastErr  map[string]string // each watcher's last failure, and the last one starting them
	rexDown  string            // why Rex didn't answer, while it doesn't
	alerted  map[string]string // what each watcher and dispatched agent, and each Inbox thread, waited on when it last told me
	jira     *Jira             // for the Board's sync, which runs while plannotatorBoard is set
	boardErr string            // the Board sync's last failure
}

// holdWatchLock takes the lock a foreman watch holds for its life, and fails when another holds
// it: two would each wake a watcher for the same change. The queue reads from the same lock
// whether one runs.
func holdWatchLock() (release func(), err error) {
	file := stateFile + ".watch.lock"
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("foreman watch already runs")
		}
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// watchRuns is whether a foreman watch holds its lock. A shared lock, so two that ask at once
// don't take each other for it.
func watchRuns() bool {
	f, err := os.Open(stateFile + ".watch.lock")
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

// runWatch is `foreman watch`, which launchd keeps running from login. It prints each start, wake
// and failure with its time, and returns only when the config names neither a watcher nor a
// Plannotator Board, or another foreman watch runs.
func runWatch(out io.Writer) error {
	if len(watchers) == 0 && plannotatorBoard == nil {
		return nil
	}
	release, err := holdWatchLock()
	if err != nil {
		return err
	}
	defer release()
	l := &watchLoop{
		note:    func(text string, _ color.Color) { fmt.Fprintln(out, time.Now().Format("2006-01-02 15:04:05"), text) },
		lastErr: map[string]string{}, alerted: map[string]string{},
	}
	l.jira = &Jira{log: func(text string) { l.note(text, cSubtext) }, noSignIn: true}
	defer l.jira.close()
	for {
		time.Sleep(l.tick())
	}
}

// tick is one poll, and returns how long to wait for the next: rexWait while Rex isn't up, as at
// login, else watchPoll.
func (l *watchLoop) tick() time.Duration {
	if _, err := agentSessions(); err != nil {
		if e := firstLine(err.Error()); e != l.rexDown {
			l.note("Waiting for Rex: "+e, cRed)
			l.rexDown = e
		}
		return rexWait
	}
	l.rexDown = ""
	// A watcher whose session is gone (Rex restarted, Claude Code exited) is started again here,
	// unless I stopped it.
	started, err := startWatchers()
	if e := errText(err); e != l.lastErr[""] {
		l.lastErr[""] = e
		if e != "" {
			l.note(e, cRed)
		}
	}
	if len(started) > 0 {
		l.note("Started "+strings.Join(started, ", "), cSubtext)
	}
	sessions, err := agentSessions()
	if err != nil {
		return rexWait
	}
	st := noteReports(loadState())
	recorded := st.WatcherSessions
	for _, w := range watchers {
		// A watcher that isn't running has the zero session, which waits on nothing.
		s, _ := findWatcher(sessions, w, recorded[w.Name])
		l.alert(w.Name, s)
	}
	inboxOpen := readInbox()
	setInbox(inboxOpen)
	asked := map[string]bool{}
	// In order, so two that stop in one poll are told the same way each time.
	for _, key := range slices.Sorted(maps.Keys(st.Dispatched)) {
		s, _ := findSession(sessions, key, st.Dispatched[key].Session)
		l.alert(key, s)
		l.alertInbox(key, inboxAsks(st.Dispatched[key].Dir), s.ID, asked)
	}
	// An Inbox that doesn't answer reads as one with nothing open: what it told of stays, so the
	// Inbox coming back doesn't tell it again.
	for name := range l.alerted {
		if inboxOpen != nil && strings.HasPrefix(name, inboxAlert) && !asked[name] {
			delete(l.alerted, name)
		}
	}
	wakeWatchers(sessions, recorded, l.note, l.lastErr)
	l.syncBoard()
	return watchPoll
}

// syncBoard puts my tickets' cards on Plannotator's Board in line with Jira, noting each change, and
// a failure once until it changes.
func (l *watchLoop) syncBoard() {
	if plannotatorBoard == nil || l.jira == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), jiraTimeout)
	defer cancel()
	did, err := syncBoard(ctx, l.jira, *plannotatorBoard)
	for _, line := range did {
		l.note("Board: "+line, cSubtext)
	}
	if e := errText(err); e != l.boardErr {
		l.boardErr = e
		if e != "" {
			l.note("Board: "+e, cRed)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return firstLine(err.Error())
}

// alert tells me, once, that a watcher or a dispatched agent, by its name or key, stopped on
// something only I can settle: a permission prompt or a question in its pane, where it stalls until
// I answer, or a failure. With the board closed nothing else would say so outside Rex. A question
// in the Inbox is alertInbox's.
func (l *watchLoop) alert(name string, s rexSession) {
	what := ""
	switch s.State {
	case "blocked":
		what = name + " waits on you: " + strings.TrimSpace(cmp.Or(s.Kind, "permission")+" "+s.Msg)
	case "error":
		what = strings.TrimSuffix(name+" failed: "+s.Msg, ": ")
	}
	if what == l.alerted[name] {
		return
	}
	l.alerted[name] = what
	if what != "" {
		l.tell(what, s.ID, cRed)
	}
}

// inboxAlert starts the alerted entry of an Inbox thread, which no key or watcher's name does.
const inboxAlert = "inbox "

// alertInbox tells me, once, of each question the dispatched agent has open in Plannotator's Inbox,
// and again of a new one in the same thread. The agent shows as done or working to Rex, so outside
// the queue only the Inbox's own window says it waits on me. Each thread goes in asked, and is told
// of as the first dispatch's that holds it: two in one worktree share its conversations.
func (l *watchLoop) alertInbox(key string, asks []inboxAsk, session string, asked map[string]bool) {
	for _, a := range asks {
		name := inboxAlert + a.Thread
		if asked[name] {
			continue
		}
		asked[name] = true
		what := key + " asks in the Inbox: " + strings.Join(strings.Fields(a.Prompt), " ")
		if seen := a.Since.String() + " " + what; seen != l.alerted[name] {
			l.alerted[name] = seen
			l.tell(what, session, cRed)
		}
	}
}

// tell notes the line and shows it as a notification, whose click shows the session.
func (l *watchLoop) tell(text, session string, c color.Color) {
	l.note(text, c)
	if err := notify("foreman", text, session); err != nil {
		l.note("Showing that as a notification: "+firstLine(err.Error()), cRed)
	}
}
