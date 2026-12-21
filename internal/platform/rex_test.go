package platform

import (
	"slices"
	"testing"
)

// A notification goes through terminal-notifier, whose click runs foreman open on its session with
// foreman's PATH; osascript's would open Script Editor, so it is only the fallback.
func TestNotifyCommand(t *testing.T) {
	name, args, stdin := notifyCommand("/opt/homebrew/bin/terminal-notifier", "/Users/me/bin/foreman", "/a b:/c", "foreman", "[FLD-1] asks: it's?", "session:1")
	want := []string{"-title", "foreman", "-activate", "com.superlogical.rex", "-execute", `PATH='/a b:/c' '/Users/me/bin/foreman' open 'session:1'`}
	if name != "/opt/homebrew/bin/terminal-notifier" || !slices.Equal(args, want) || stdin != "[FLD-1] asks: it's?" {
		t.Errorf("terminal-notifier: %s %q, stdin %q", name, args, stdin)
	}
	if _, args, _ := notifyCommand("tn", "/f", "/p", "t", "x", ""); args[len(args)-1] != `PATH='/p' '/f' open` {
		t.Errorf("no session: %q; want foreman's own opened", args)
	}
	if got := ShellQuote("it's"); got != `'it'\''s'` {
		t.Errorf("shellQuote = %s", got)
	}
	name, args, _ = notifyCommand("", "/f", "/p", "foreman", "x", "s1")
	if name != "osascript" || args[len(args)-1] != "x" || args[len(args)-2] != "foreman" {
		t.Errorf("without terminal-notifier: %s %q", name, args)
	}
}
