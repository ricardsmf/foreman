package core

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A dispatched Claude Code gets foreman's status line over my settings.
func TestDispatchedClaudeShowsTheStatusLine(t *testing.T) {
	for _, agent := range []string{AgentClaude, AgentAuto, "Claude (yolo)"} {
		for name, cmd := range map[string][]string{"start": AgentArgs(agent), "resume": resumeCommand(agent, "go on")} {
			at := slices.Index(cmd, "--settings")
			if at < 0 {
				t.Fatalf("%s, %s: no --settings in %q", agent, name, cmd)
			}
			var got struct {
				StatusLine struct {
					Type, Command   string
					RefreshInterval int
				}
			}
			if err := json.Unmarshal([]byte(cmd[at+1]), &got); err != nil {
				t.Fatalf("%s, %s: %v in %s", agent, name, err, cmd[at+1])
			}
			if sl := got.StatusLine; sl.Type != "command" || !strings.HasSuffix(sl.Command, "foreman' statusline") || sl.RefreshInterval != statusLineEvery {
				t.Errorf("%s, %s: status line %+v", agent, name, sl)
			}
		}
	}
}
