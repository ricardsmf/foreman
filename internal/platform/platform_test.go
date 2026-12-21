package platform

import (
	"slices"
	"testing"
)

// A page opens with $BROWSER where the terminal sets one, as Rex's do, else with the system's
// opener: macOS's open, and elsewhere rex open inside Rex, since the machine may have no screen.
func TestOpeners(t *testing.T) {
	env := func(vars map[string]string) func(string) string {
		return func(name string) string { return vars[name] }
	}
	rex := map[string]string{"REX_BLOCK": "block:1"}
	for _, c := range []struct {
		name      string
		goos      string
		vars      map[string]string
		url, file []string
	}{
		{"macOS", "darwin", nil, []string{"open"}, []string{"open"}},
		{"macOS in Rex", "darwin", rex, []string{"open"}, []string{"open"}},
		{"Linux in Rex", "linux", rex, []string{"rex", "open"}, []string{"rex", "open"}},
		{"Linux outside Rex", "linux", nil, []string{"xdg-open"}, []string{"xdg-open"}},
		{"$BROWSER", "linux", map[string]string{"BROWSER": "rex-open", "REX_BLOCK": "block:1"}, []string{"rex-open"}, []string{"rex", "open"}},
		{"$BROWSER with arguments", "darwin", map[string]string{"BROWSER": "open -a Helium"}, []string{"open", "-a", "Helium"}, []string{"open"}},
		{"$BROWSER with several", "linux", map[string]string{"BROWSER": "firefox:w3m"}, []string{"firefox"}, []string{"xdg-open"}},
	} {
		if got := urlOpener(c.goos, env(c.vars)); !slices.Equal(got, c.url) {
			t.Errorf("%s: a URL opens with %q, want %q", c.name, got, c.url)
		}
		if got := fileOpener(c.goos, env(c.vars)); !slices.Equal(got, c.file) {
			t.Errorf("%s: a file opens with %q, want %q", c.name, got, c.file)
		}
	}
}
