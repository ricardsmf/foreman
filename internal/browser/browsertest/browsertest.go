// Package browsertest puts fake browsers in the place of terminal-browser and the system's, for
// tests.
package browsertest

import (
	"testing"

	"foreman/internal/browser"
	"foreman/internal/platform"
)

const BrowserInTab = `{"self": {"tab": "window:1"}, "browsers": [
	{"key": "1-1", "inCurrentTab": false},
	{"key": "53782-1", "inCurrentTab": true, "pane": {"tab": "window:1"}, "tabs": []}]}`

// browsers is what the fakes of terminal-browser and the system browser were asked.
type browsers struct {
	Calls  [][]string // terminal-browser's, the listing left out
	Opened []string   // the system browser's
	TabErr error      // what new-tab fails with
}

// Use puts the board in the Rex pane block, with a terminal-browser that lists ls.
func Use(t *testing.T, block, ls string, lsErr error) *browsers {
	t.Helper()
	b := &browsers{}
	t.Setenv("REX_BLOCK", block)
	oldTB, oldOpen := browser.TerminalBrowser, platform.OpenURL
	browser.TerminalBrowser = func(args ...string) (string, error) {
		if args[0] == "ls" {
			return ls, lsErr
		}
		b.Calls = append(b.Calls, args)
		return "", b.TabErr
	}
	platform.OpenURL = func(u string) { b.Opened = append(b.Opened, u) }
	t.Cleanup(func() { browser.TerminalBrowser, platform.OpenURL = oldTB, oldOpen })
	return b
}
