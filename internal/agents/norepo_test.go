package agents

import (
	"testing"

	"foreman/internal/state"
)

// A task with no repo starts on Claude until an agent is picked for it, whatever the repos start on.
func TestNoRepoAgentIsClaude(t *testing.T) {
	if got := Default(state.State{AgentByRepo: map[string]string{"/r/app": Auto}}, ""); got != Claude {
		t.Errorf("defaultAgent with no repo = %q, want %q", got, Claude)
	}
	if got := Default(state.State{AgentByRepo: map[string]string{"": Auto}}, ""); got != Auto {
		t.Errorf("a picked agent for no repo: %q", got)
	}
}
