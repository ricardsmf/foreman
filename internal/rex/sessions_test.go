package rex

import (
	"encoding/json"
	"testing"

	"foreman/internal/state"
)

func TestMostUrgent(t *testing.T) {
	for want, in := range map[string][]string{
		"blocked": {"working", "blocked", "idle"},
		"working": {"idle", "working"},
		"open":    nil,
	} {
		if got := mostUrgent(in); got != want {
			t.Errorf("mostUrgent(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestTaskSession(t *testing.T) {
	label := state.SessionLabel("task:my-long-repo-name-here-1", "Add a flag to it")
	if label != "task-my-long-repo-name-here-1-add-a-flag" {
		t.Errorf("sessionLabel = %q", label)
	}
	sessions := []Session{{ID: "a", Label: "task-my-long-repo-name-here-10-other"}, {ID: "b", Label: label}}
	if s, ok := FindSession(sessions, "task:my-long-repo-name-here-1", ""); !ok || s.ID != "b" {
		t.Errorf("findSession = %+v, %t", s, ok)
	}
}

func TestPickApp(t *testing.T) {
	parse := func(s string) []rexClient {
		var data struct {
			Clients []rexClient `json:"clients"`
		}
		if err := json.Unmarshal([]byte(s), &data); err != nil {
			t.Fatal(err)
		}
		return data.Clients
	}
	clients := parse(`{"clients": [
		{"client_id": "cli", "info": {"kind": "cli"}, "principal": {"transport": "unix"}, "connected_at": "2026-11-12T18:10:00Z"},
		{"client_id": "mac-old", "info": {"kind": "app"}, "principal": {"transport": "unix"}, "connected_at": "2026-11-12T17:00:00Z"},
		{"client_id": "mac", "info": {"kind": "app"}, "principal": {"transport": "unix"}, "connected_at": "2026-11-12T18:00:00Z"},
		{"client_id": "phone", "info": {"kind": "app"}, "principal": {"transport": "tcp"}, "connected_at": "2026-11-12T18:05:00Z"},
		{"client_id": "pending", "principal": {"transport": "unix"}, "connected_at": "2026-11-12T18:06:00Z"}
	]}`)
	if got, err := pickApp(clients); err != nil || got != "mac" {
		t.Errorf("pickApp = %q, %v; want mac", got, err)
	}
	if got, err := pickApp(clients[3:]); err != nil || got != "phone" {
		t.Errorf("pickApp(phone only) = %q, %v; want phone", got, err)
	}
	if _, err := pickApp(clients[:1]); err == nil {
		t.Error("pickApp with no app: want an error")
	}
}
