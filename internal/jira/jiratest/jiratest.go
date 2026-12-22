// Package jiratest is a fake Atlassian MCP, for tests.
package jiratest

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"foreman/internal/jira"
)

// fakeAtlassian is an MCP server in memory that records each call's arguments as JSON and
// answers from reply, keyed by tool, or by operation name for executeRead.
type fakeAtlassian struct {
	mu    sync.Mutex
	calls []fakeCall
	reply func(tool string, args map[string]any) (text string, isError bool)
}

type fakeCall struct {
	tool string
	args string // the arguments as sent, JSON
}

func (f *fakeAtlassian) Sent(tool string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.tool == tool {
			out = append(out, c.args)
		}
	}
	return out
}

func New(t *testing.T, reply func(tool string, args map[string]any) (string, bool)) (*jira.Jira, *fakeAtlassian) {
	t.Helper()
	f := &fakeAtlassian{reply: reply}
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-atlassian"}, nil)
	for _, name := range []string{"executeRead", "getJiraIssue", "transitionJiraIssue", "editJiraIssue", "searchJiraIssuesUsingJql"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				raw := string(req.Params.Arguments)
				f.mu.Lock()
				f.calls = append(f.calls, fakeCall{name, raw})
				f.mu.Unlock()
				var args map[string]any
				_ = json.Unmarshal(req.Params.Arguments, &args)
				text, isError := f.reply(name, args)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}, nil
			})
	}
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "foreman"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close(); _ = ss.Close() })
	return &jira.Jira{Mcp: &jira.Mcp{Session: cs}, Log: func(string) {}}, f
}

// SameJSON fails unless got and want are the same JSON value.
func SameJSON(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("sent %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Errorf("sent\n  %s\nwant\n  %s", gb, wb)
	}
}

const TransitionsReply = `{"data":{"transitions":[` +
	`{"id":"21","name":"In Progress","to":{"name":"IN PROGRESS","statusCategory":{"key":"indeterminate"}},"hasScreen":false,"isAvailable":true},` +
	`{"id":"101","name":"Send to review","to":{"name":"IN REVIEW","statusCategory":{"key":"indeterminate"}},"hasScreen":false,"isAvailable":true},` +
	`{"id":"201","name":"Blocked","to":{"name":"BLOCKED","statusCategory":{"key":"indeterminate"}},"hasScreen":false,"isAvailable":true},` +
	`{"id":"31","name":"Done","to":{"name":"DONE","statusCategory":{"key":"done"}},"hasScreen":false,"isAvailable":true}]}}`

const UsersReply = `{"data":[` +
	`{"accountId":"acc-me","displayName":"Ricardo Ferreira","emailAddress":"me@example.com","active":true},` +
	`{"accountId":"acc-ana","displayName":"Ana Lopes","emailAddress":"","active":true},` +
	`{"accountId":"acc-gone","displayName":"Old Account","emailAddress":"","active":false}]}`

const MeReply = `{"data":{"accountId":"acc-me","accountType":"atlassian","displayName":"Ricardo Ferreira","emailAddress":"me@example.com","active":true}}`
