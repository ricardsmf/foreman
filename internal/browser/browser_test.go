package browser_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"foreman/internal/browser"
	"foreman/internal/browser/browsertest"
	"foreman/internal/rex/rextest"
)

// A page opens in a new tab of the browser already in this Rex tab, or in a browser split beside
// the board; outside Rex or without terminal-browser, in the system browser.
func TestBrowse(t *testing.T) {
	const url = "https://github.com/o/app/pull/5"
	for _, tc := range []struct {
		name, block, ls string
		lsErr           error
		want            string
	}{
		{"a browser in this tab", "b0", browsertest.BrowserInTab, nil, "new-tab"},
		{"no browser yet", "b0", `{"browsers": []}`, nil, "split"},
		{"unreadable list", "b0", "terminal-browser: daemon starting", nil, "split"},
		{"no terminal-browser", "b0", "", exec.ErrNotFound, "open"},
		{"outside Rex", "", browsertest.BrowserInTab, nil, "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := rextest.Use(t)
			b := browsertest.Use(t, tc.block, tc.ls, tc.lsErr)
			if err := browser.Browse(url); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, c := range f.Calls {
				got = append(got, "rex "+c)
			}
			for _, c := range b.Calls {
				got = append(got, "terminal-browser "+strings.Join(c, " "))
			}
			for _, u := range b.Opened {
				got = append(got, "open "+u)
			}
			want := map[string]string{
				"new-tab": "terminal-browser new-tab --browser 53782-1 " + url,
				"split":   "rex split b0 " + strings.Join(browser.PaneCmd(url), "\x00"),
				"open":    "open " + url,
			}[tc.want]
			if !slices.Equal(got, []string{want}) {
				t.Errorf("got %q; want only %q", got, want)
			}
		})
	}
}

// The wait says nothing when Rex sizes the pane at once, as it does when a client shows it, and
// says what it waits on once the wait passes two seconds.
func TestBrowserWaitScript(t *testing.T) {
	const wait = "Waiting for Rex to size this pane; ctrl+c closes it."
	for _, tc := range []struct {
		name   string
		checks int // how many size checks still find the placeholder
		want   []string
	}{
		{"sized at once", 3, []string{"terminal-browser open https://x.test"}},
		{"sized late", 40, []string{wait, "terminal-browser open https://x.test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			fake := map[string]string{
				"stty":             "n=$(cat \"$FAKE_DIR/n\" 2>/dev/null || echo 0); n=$((n+1)); echo $n > \"$FAKE_DIR/n\"; if [ $n -le $FAKE_CHECKS ]; then echo 24 80; else echo 46 64; fi",
				"sleep":            ":",
				"terminal-browser": "echo terminal-browser \"$@\"",
			}
			for name, body := range fake {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			c := browser.PaneCmd("https://x.test")
			cmd := exec.Command(c[0], c[1:]...)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_DIR="+bin, "FAKE_CHECKS="+strconv.Itoa(tc.checks))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got := strings.Split(strings.TrimSpace(string(out)), "\n"); !slices.Equal(got, tc.want) {
				t.Errorf("printed %q; want %q", got, tc.want)
			}
		})
	}
}
