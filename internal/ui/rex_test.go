package ui

import (
	"strings"
	"testing"

	"foreman/internal/cli"
	"foreman/internal/queue"
)

// What a blocked agent waits for is the kind it reports: y and n answer a prompt, nothing else.
func TestBlockedKinds(t *testing.T) {
	item := func(kind, doing string) queue.Item {
		return queue.Item{Kind: queue.AgentItem, Group: queue.NeedsYou, Key: "FLD-1", Agent: "blocked", Waits: kind, Doing: doing}
	}
	for _, tc := range []struct {
		kind      string
		pressable bool
		record    string
	}{
		{"", true, "kind=permission"},
		{"permission", true, "kind=permission"},
		{"question", false, "kind=question"},
		{"auth", false, "kind=auth"},
	} {
		it := item(tc.kind, "")
		if pressable(it) != tc.pressable {
			t.Errorf("kind %q: pressable = %t", tc.kind, pressable(it))
		}
		if rec := itemRecords([]queue.Item{it})["FLD-1"]; !strings.Contains(rec, tc.record) {
			t.Errorf("kind %q: record %q lacks %s", tc.kind, rec, tc.record)
		}
	}
	if pressable(queue.Item{Kind: queue.AgentItem, Agent: "working"}) {
		t.Error("a working agent has no prompt to press a key on")
	}
	// The record says why in the agent's own words, when it gives them.
	if rec := itemRecords([]queue.Item{item("question", "Which branch?")})["FLD-1"]; !strings.Contains(rec, "V2hpY2ggYnJhbmNoPw") {
		t.Errorf("record %q lacks the agent's message", rec)
	}
	if err := cli.ReplyAllowed(item("question", ""), false); err != nil {
		t.Errorf("my reply to a question: %v", err)
	}
}
