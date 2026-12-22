package cli

import (
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"foreman/internal/git"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// wait gives an agent just started on a host, which has said nothing yet, longer to start.
func TestWaitSettleFor(t *testing.T) {
	host := state.Dispatched{Host: "vps"}
	for _, c := range []struct {
		it   queue.Item
		d    state.Dispatched
		want time.Duration
	}{
		{queue.Item{Agent: "open"}, host, place.HostWaitSettle},
		{queue.Item{Agent: "open", Report: "/r.md"}, host, place.WaitSettle},
		{queue.Item{Agent: "done"}, host, place.WaitSettle},
		{queue.Item{Agent: "open"}, state.Dispatched{}, place.WaitSettle},
	} {
		if got := waitSettleFor(c.it, c.d); got != c.want {
			t.Errorf("%+v on %q: %s, want %s", c.it, c.d.Host, got, c.want)
		}
	}
}

// --base starts a task's worktree from another branch: origin's, else a local one.
func TestTaskStartsFromBase(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	testkit.Git(t, root, "init", "-q", "-b", "develop", origin)
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, origin, "checkout", "-q", "-b", "rf/stack-1")
	testkit.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "first of the stack")
	testkit.Git(t, origin, "checkout", "-q", "develop")
	testkit.Git(t, root, "clone", "-q", origin, repo)
	testkit.Git(t, repo, "checkout", "-q", "-b", "local-only")
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "unpushed")
	testkit.Git(t, repo, "checkout", "-q", "develop")

	for n, c := range []struct{ base, want string }{
		{"rf/stack-1", "origin/rf/stack-1"},
		{"origin/rf/stack-1", "origin/rf/stack-1"},
		{"local-only", "local-only"},
	} {
		cwd := filepath.Join(root, "task-"+string(rune('a'+n)))
		if _, err := git.PrepareTaskWorktree(repo, cwd, "Next", n+1, c.base, func(string) {}); err != nil {
			t.Fatal(err)
		}
		if got, want := testkit.Git(t, cwd, "rev-parse", "HEAD"), testkit.Git(t, repo, "rev-parse", c.want); got != want {
			t.Errorf("--base %s starts at %s, want %s", c.base, got, want)
		}
	}
	if _, err := git.PrepareTaskWorktree(repo, filepath.Join(root, "task-x"), "Next", 9, "nope", func(string) {}); err == nil || !strings.Contains(err.Error(), "no branch nope") {
		t.Errorf("an unknown base: %v", err)
	}
	for _, args := range [][]string{{"--ticket", "FLD-1", "--base", "x"}, {"--base", "x", "a task with no repo"}, {"--repo", "r", "--no-worktree", "--base", "x", "t"}} {
		if _, err := parseDispatchArgs(args, nil); err == nil {
			t.Errorf("%q took --base", args)
		}
	}
	if a, err := parseDispatchArgs([]string{"--repo", "r", "--base", "rf/stack-1", "t"}, nil); err != nil || a.base != "rf/stack-1" {
		t.Errorf("a task's --base: %+v, %v", a, err)
	}
}

// --effort is what the agent starts at and is resumed at; without it, Claude Code's own setting
// decides.
func TestDispatchEffort(t *testing.T) {
	f := rextest.Use(t)
	testkit.TempState(t)
	effort := func(cmd []string) string {
		if n := slices.Index(cmd, "--effort"); n >= 0 {
			return cmd[n+1]
		}
		return ""
	}
	started := func() string {
		t.Helper()
		if len(f.Cmds) != 1 {
			t.Fatalf("sessions started: %v", f.Cmds)
		}
		for name, cmd := range f.Cmds {
			delete(f.Cmds, name)
			return effort(cmd)
		}
		return ""
	}
	for _, c := range []struct {
		key  string
		args []string
		want string
	}{
		{"task:1", []string{"--effort", "low", "a question"}, "low"},
		{"task:2", []string{"another question"}, ""},
	} {
		if err := RunDispatch(c.args); err != nil {
			t.Fatal(err)
		}
		if got, d := started(), state.Load().Dispatched[c.key]; got != c.want || d.Effort != c.want {
			t.Errorf("%s started at effort %q, recorded %+v; want %q", c.key, got, d, c.want)
		}
		if err := RunResume([]string{c.key}, io.Discard); err != nil {
			t.Fatal(err)
		}
		if got := started(); got != c.want {
			t.Errorf("%s resumed at effort %q, want %q", c.key, got, c.want)
		}
	}
	for _, args := range [][]string{{"--ticket", "FLD-1"}, {"--pr", "app#1"}, {"--pr", "app#1", "--fix"}, {"--review", "FLD-1"}} {
		if a, err := parseDispatchArgs(append([]string{"--effort", "high"}, args...), nil); err != nil || a.effort != "high" {
			t.Errorf("%q with --effort: %+v, %v", args, a, err)
		}
	}
	if _, err := parseDispatchArgs([]string{"--effort", "huge", "t"}, nil); err == nil || !strings.Contains(err.Error(), "low, medium, high, xhigh, max") {
		t.Errorf("an unknown effort: %v", err)
	}
}
