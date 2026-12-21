package browser

import (
	"strings"
	"testing"
)

// The pane waits out Rex's placeholder size before it starts the browser on the page.
func TestBrowserPaneWaitsForItsSize(t *testing.T) {
	cmd := PaneCmd("/e/fld-1/.evidence.html")
	if cmd[0] != "sh" || cmd[len(cmd)-1] != "/e/fld-1/.evidence.html" {
		t.Errorf("command %q", cmd)
	}
	for _, want := range []string{`while [ "$(stty size)" = "24 80" ]`, `exec terminal-browser open "$1"`} {
		if !strings.Contains(cmd[2], want) {
			t.Errorf("the script lacks %q: %s", want, cmd[2])
		}
	}
	if tabBrowser("not json") != "" {
		t.Error("unreadable output named a browser")
	}
}
