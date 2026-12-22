package place

import (
	"path/filepath"
	"strings"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// What the queue and the commands do differently for an agent on a host, they ask of its place.
func TestPlaceOfADispatch(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir()
	local, away := state.Dispatched{Dir: dir}, state.Dispatched{Host: "vps", Dir: "/home/u/tool-task-1", Repo: "/r/tool", Branch: "rf/x", HostEvidence: "/home/u/evidence/task-tool-1"}
	if at := Of(local); at.Label() != "" || at.Settle() != WaitSettle {
		t.Errorf("a dispatch with no host is at %q", at.Label())
	}
	if at := Of(away); at.Label() != "vps" || at.Settle() != HostWaitSettle {
		t.Errorf("a dispatch on vps is at %q", at.Label())
	}
	// Here, a file is where the agent reads it already, and a worktree that is gone resumes nothing.
	if got, err := Of(local).Hand(local, "/e/threads.md"); err != nil || got != "/e/threads.md" {
		t.Errorf("handed %q, %v", got, err)
	}
	if _, err := Of(state.Dispatched{Dir: filepath.Join(dir, "gone")}).Resume("FLD-1", state.Dispatched{Dir: filepath.Join(dir, "gone")}, agents.Claude, ""); err == nil {
		t.Error("resumed in a directory that is gone")
	}
	if _, err := Of(local).Diff("FLD-1", state.Dispatched{Dir: filepath.Join(dir, "gone")}, false); err == nil {
		t.Error("a diff of a directory that is gone")
	}
	// On a host, its work is the branch it was given, in the repo here.
	if repo, branch, head := Of(away).Work("task:tool-1", away); repo != "/r/tool" || branch != "rf/x" || head != "" {
		t.Errorf("work in %q on %q at %q", repo, branch, head)
	}
	cmd, err := Of(away).Resume("task:tool-1", away, agents.Claude, "go on")
	if got := strings.Join(cmd, " "); err != nil || !strings.Contains(got, "FOREMAN_KEY=task:tool-1") || !strings.Contains(got, "--continue") || !strings.HasSuffix(got, "-- go on") {
		t.Errorf("resumes with %q, %v", got, err)
	}
	away.Effort = "high"
	cmd, err = Of(away).Resume("task:tool-1", away, agents.Claude, "go on")
	if got := strings.Join(cmd, " "); err != nil || !strings.Contains(got, " claude --continue --effort high ") {
		t.Errorf("a dispatch at high effort resumes with %q, %v", got, err)
	}
}
