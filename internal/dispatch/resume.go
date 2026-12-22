package dispatch

import (
	"foreman/internal/agents"
	"foreman/internal/place"
	"foreman/internal/rex"
	"foreman/internal/state"
)

// Resume reopens a closed agent: a new Rex session in its worktree that continues its latest
// conversation, recorded as the agent's session. With a message, the agent starts on it.
func Resume(s state.State, key, title, dir, message string) (id string, err error) {
	agent, d := agents.DispatchedAgent(s, key), s.Dispatched[key]
	d.Dir = dir
	cmd, err := place.Of(d).Resume(key, d, agent, message)
	if err != nil {
		return "", err
	}
	id, _, err = rex.NewSession(d.Host, state.SessionLabel(key, title), dir, agent, cmd)
	if err != nil {
		return "", err
	}
	_, _ = state.Update(func(s *state.State) {
		s.Change(key, func(d *state.Dispatched) { d.Session, d.Agent = id, agent })
	})
	return id, nil
}
