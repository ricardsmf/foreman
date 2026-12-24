package agents

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"foreman/internal/paths"
	"foreman/internal/state"
)

// The prompt reaches the agent as one argument, whatever it holds, from a file larger than the
// 64 KB an older Rex server takes in a request. One larger than an argument can be on this system,
// which is 128 KB on Linux, stays in its file, and the agent is told to read it.
func TestAgentCommandPassesThePrompt(t *testing.T) {
	head := "# FLD-1: \"x\" $HOME `y`\n\n"
	for _, size := range []int{100_000, 200_000, 1_000_000} {
		file := filepath.Join(t.TempDir(), "prompt.md")
		prompt := head + strings.Repeat("a", size)
		if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := agentCommand(Claude, "", file)
		// Stand in for the agent: print the last argument. The shell, its script and the file come first.
		cmd = append(cmd[:4:4], "/usr/bin/printf", "%s")
		out, err := exec.Command(cmd[0], cmd[1:]...).Output()
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		whole := size < 120_000 || (runtime.GOOS != "linux" && size < 900_000)
		switch got := string(out); {
		case whole && got != prompt:
			t.Errorf("got %d bytes, want the %d-byte prompt", len(got), len(prompt))
		case !whole && (len(got) > 1000 || !strings.Contains(got, file)):
			t.Errorf("a %d-byte prompt: got %d bytes, want the agent told to read %s", size, len(got), file)
		}
	}
}

// Claude's --add-dir and --mcp-config take lists: the prompt after them would be read as one more.
func TestAgentCommandEndsClaudeOptions(t *testing.T) {
	for _, agent := range []string{Claude, Auto, "Claude (yolo)"} {
		cmd := agentCommand(agent, "", "prompt.md")
		if cmd[len(cmd)-1] != "--" {
			t.Errorf("%s: %q should end with --", agent, cmd)
		}
	}
}

// A repo starts on the agent last dispatched there, else on Claude.
func TestDefaultAgentFollowsTheRepo(t *testing.T) {
	used, fresh := t.TempDir(), t.TempDir()
	s := state.State{AgentByRepo: map[string]string{used: Auto, "/gone": "gone"}}
	if a := Default(s, fresh); a != Claude {
		t.Errorf("a repo never dispatched in starts on %s", a)
	}
	if a := Default(s, used); a != Auto {
		t.Errorf("the last agent used there lost to %s", a)
	}
	if a := Default(s, "/gone"); a != Claude {
		t.Errorf("an agent that no longer exists gave %s", a)
	}
	// A task with no repo is no different.
	if a := Default(s, ""); a != Claude {
		t.Errorf("no repo starts on %s", a)
	}
}

// --add-dir takes a list, so --continue must come before it.
func TestResumeCommandContinuesBeforeAddDir(t *testing.T) {
	for _, agent := range []string{Claude, Auto, "Claude (yolo)"} {
		cmd := ResumeCommand(agent, "", "")
		if cmd[1] != "--continue" {
			t.Errorf("%s: %q should continue right after the binary", agent, cmd)
		}
		if cmd[len(cmd)-1] != paths.EvidenceRoot {
			t.Errorf("%s: %q should end with the evidence directory", agent, cmd)
		}
	}
}

func TestDispatchedAgent(t *testing.T) {
	s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/x", Agent: "Claude (yolo)"}, "FLD-2": {Dir: "/w/y"}}}
	if got := DispatchedAgent(s, "FLD-1"); got != "Claude (yolo)" {
		t.Errorf("recorded agent: got %q", got)
	}
	if got := DispatchedAgent(s, "FLD-2"); got != Claude {
		t.Errorf("none recorded: got %q", got)
	}
}
