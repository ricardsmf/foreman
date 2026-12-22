package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foreman/internal/browser"
	"foreman/internal/evidence"
	"foreman/internal/platform"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// evidence shows the page: in a new tab of the browser already in this Rex tab, or a browser split
// beside the pane, or outside Rex or without terminal-browser, the media in their apps.
func TestEvidence(t *testing.T) {
	const inTab = `{"self": {"tab": "window:1"}, "browsers": [
		{"key": "1-1", "inCurrentTab": false},
		{"key": "53782-1", "inCurrentTab": true, "pane": {"tab": "window:1"}, "tabs": []}]}`
	for _, tc := range []struct {
		name, block, ls string
		lsErr           error
		files           []string
		want            string // the call that shows it, or nothing
		status          string
	}{
		{"no browser yet", "b0", `{"browsers": []}`, nil, []string{"a.png"}, "split", "evidence beside"},
		{"unreadable list", "b0", "terminal-browser: daemon starting", nil, []string{"a.png"}, "split", "evidence beside"},
		{"a browser in this tab", "b0", inTab, nil, []string{"a.png"}, "new-tab", "new tab"},
		{"no terminal-browser", "b0", "", exec.ErrNotFound, []string{"a.png"}, "open", ""},
		{"outside Rex", "", inTab, nil, []string{"a.png"}, "open", ""},
		{"captures alone, outside Rex", "", inTab, nil, []string{"screen.txt"}, "", "No screenshots or video"},
		{"nothing saved", "b0", inTab, nil, []string{"report.md"}, "", "left no screenshots or video"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testkit.TempState(t)
			f := rextest.Use(t)
			t.Setenv("REX_BLOCK", tc.block)
			var browserCalls [][]string
			var opened []string
			oldTB, oldOpen := browser.TerminalBrowser, platform.OpenFiles
			browser.TerminalBrowser = func(args ...string) (string, error) {
				browserCalls = append(browserCalls, args)
				if args[0] == "ls" {
					return tc.ls, tc.lsErr
				}
				return "", nil
			}
			platform.OpenFiles = func(paths ...string) error { opened = append(opened, paths...); return nil }
			t.Cleanup(func() { browser.TerminalBrowser, platform.OpenFiles = oldTB, oldOpen })

			dir := state.EvidenceDir("FLD-1")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			testkit.MarkDispatched(t, "FLD-1", "/w/1")
			said, err := run(t, func(a []string, out *bytes.Buffer) error { return RunEvidence(a, out) }, "FLD-1")
			if err != nil {
				said = err.Error()
			}
			if !strings.Contains(said, tc.status) {
				t.Errorf("said %q; want %q", said, tc.status)
			}

			page := filepath.Join(dir, evidence.PageName)
			_, err = os.Stat(page)
			if written := err == nil; written != (tc.want == "split" || tc.want == "new-tab") {
				t.Errorf("the page written: %t", written)
			}
			split := slices.ContainsFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, "split ") })
			newTab := slices.ContainsFunc(browserCalls, func(c []string) bool { return c[0] == "new-tab" })
			switch tc.want {
			case "split":
				want := "split b0 " + strings.Join([]string{"sh", "-c", browser.WaitScript, "sh", page}, "\x00")
				if !slices.Contains(f.Calls, want) || newTab || opened != nil {
					t.Errorf("rex calls %q, browser calls %q, opened %q; want only %q", f.Calls, browserCalls, opened, want)
				}
			case "new-tab":
				if want := []string{"new-tab", "--browser", "53782-1", page}; !slices.ContainsFunc(browserCalls, func(c []string) bool { return slices.Equal(c, want) }) || split || opened != nil {
					t.Errorf("rex calls %q, browser calls %q, opened %q; want only %q", f.Calls, browserCalls, opened, want)
				}
			case "open":
				if want := []string{filepath.Join(dir, "a.png")}; !slices.Equal(opened, want) || split || newTab {
					t.Errorf("rex calls %q, browser calls %q, opened %q; want only %q", f.Calls, browserCalls, opened, want)
				}
			default:
				if split || newTab || opened != nil {
					t.Errorf("rex calls %q, browser calls %q, opened %q; want none", f.Calls, browserCalls, opened)
				}
			}
		})
	}
}
