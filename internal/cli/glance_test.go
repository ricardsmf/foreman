package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"foreman/internal/queue"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
	"foreman/internal/tui"
)

func TestStatusLine(t *testing.T) {
	g := &queue.Glance{Needs: []string{"FLD-1", "pr:app#7", "FLD-3"}, Review: []string{"FLD-2", "pr:app#9"},
		Prs: map[string]queue.GlancePr{
			"FLD-1": {Key: "app#7", Number: 7, Says: "conflicts with develop", Group: queue.NeedsYou},
			"FLD-2": {Key: "app#9", Number: 9, Says: "ready to merge", Group: queue.ToReview},
			"FLD-4": {Key: "app#4", Number: 4, Says: "with ana", Group: queue.Waiting},
		}, Stages: map[string]string{"FLD-4": "built", "FLD-5": "checked"}}
	for _, tc := range []struct {
		name, key string
		g         *queue.Glance
		want      string
	}{
		{"its own row and its PR's aren't elsewhere", "FLD-1", g, "FLD-1 · #7 conflicts with develop · elsewhere 1 needs you, 2 to review"},
		{"a PR to merge", "FLD-2", g, "FLD-2 · #9 ready to merge · elsewhere 3 need you"},
		{"one that lacks its last commits", "FLD-4", g, "FLD-4 · built · #4 with ana · elsewhere 3 need you, 2 to review"},
		{"no PR yet", "FLD-5", g, "FLD-5 · checked · elsewhere 3 need you, 2 to review"},
		{"nothing to ship", "task:app-1", g, "task:app-1 · elsewhere 3 need you, 2 to review"},
		{"nothing waits", "FLD-1", &queue.Glance{}, "FLD-1"},
		{"no foreman runs", "FLD-1", nil, "FLD-1"},
		{"not a dispatch", "", g, "elsewhere 3 need you, 2 to review"},
		{"neither", "", nil, ""},
	} {
		if got := ansi.Strip(statusLine(tc.key, tc.g)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// Red asks for me and green is to review, as in the queue.
	line := statusLine("FLD-1", g)
	if !strings.Contains(line, tui.Fg(tui.Red, "#7 conflicts with develop")) || !strings.Contains(line, tui.Fg(tui.Red, "1 needs you")) || !strings.Contains(line, tui.Fg(tui.Green, "2 to review")) {
		t.Errorf("colours: %q", line)
	}
}

// The status line's dispatch is its pane's: two dispatches may share a worktree, a ticket's and
// the fix of its PR.
func TestStatusLineFindsItsDispatch(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	dir, other := filepath.Join(t.TempDir(), "app-fld-1"), filepath.Join(t.TempDir(), "app-fld-5")
	s, err := state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"] = state.Dispatched{Dir: dir, Session: "s1"}
		s.Dispatched["fix:app#7"] = state.Dispatched{Dir: dir, Session: "s2"}
		s.Dispatched["FLD-5"] = state.Dispatched{Dir: other, Session: "s5"}
		s.Panes["s1"], s.Panes["s2"] = "block:1", "block:2"
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ block, dir, want string }{
		{"block:2", dir, "fix:app#7"},
		{"block:1", dir, "FLD-1"},
		{"block:9", filepath.Join(other, "sub"), "FLD-5"},
		{"", "/elsewhere", ""},
	} {
		if got, _ := askerKey(s, tc.block, tc.dir); got != tc.want {
			t.Errorf("pane %q in %s: %q, want %q", tc.block, tc.dir, got, tc.want)
		}
	}

	// The command, as Claude Code runs it: the directory it started in is on stdin.
	b, _ := json.Marshal(queue.Glance{At: time.Now(), Needs: []string{"FLD-9"}})
	if err := os.WriteFile(queue.GlanceFile(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BLOCK", "block:9")
	in := `{"cwd":"/moved/to","workspace":{"current_dir":"/moved/to","project_dir":"` + other + `"}}`
	var out bytes.Buffer
	if err := RunStatusline(strings.NewReader(in), &out); err != nil || ansi.Strip(out.String()) != "FLD-5 · elsewhere 1 needs you\n" {
		t.Errorf("printed %q, %v", out.String(), err)
	}
	// Outside a dispatch with nothing waiting, it prints nothing rather than an empty line.
	if err := os.Remove(queue.GlanceFile()); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := RunStatusline(strings.NewReader(`{"cwd":"/elsewhere"}`), &out); err != nil || out.Len() != 0 {
		t.Errorf("printed %q, %v", out.String(), err)
	}
}
