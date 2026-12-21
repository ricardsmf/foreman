package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Dispatches started in the same millisecond, as a test or a script starts them, keep apart.
func TestDispatchIDsAreUnique(t *testing.T) {
	var ids []string
	for range 200 {
		ids = append(ids, newDispatchID())
	}
	if !slices.IsSorted(ids) || len(slices.Compact(slices.Clone(ids))) != len(ids) {
		t.Errorf("ids repeat or go back: %v", ids[:5])
	}
}

// wait gives an agent just started on a host, which has said nothing yet, longer to start.
func TestWaitSettleFor(t *testing.T) {
	host := Dispatched{Host: "vps"}
	for _, c := range []struct {
		it   queueItem
		d    Dispatched
		want time.Duration
	}{
		{queueItem{Agent: "open"}, host, hostWaitSettle},
		{queueItem{Agent: "open", Report: "/r.md"}, host, waitSettle},
		{queueItem{Agent: "done"}, host, waitSettle},
		{queueItem{Agent: "open"}, Dispatched{}, waitSettle},
	} {
		if got := waitSettleFor(c.it, c.d); got != c.want {
			t.Errorf("%+v on %q: %s, want %s", c.it, c.d.Host, got, c.want)
		}
	}
}

// config.json's roots replace where the repos are looked for, and its prRoots which of them have
// their PRs listed.
func TestRootsFromConfig(t *testing.T) {
	oldConfig, oldRoots, oldPrRoots, oldHosts := configFile, repoRoots, prRoots, agentHosts
	t.Cleanup(func() { configFile, repoRoots, prRoots, agentHosts = oldConfig, oldRoots, oldPrRoots, oldHosts })
	configFile = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configFile, []byte(`{"roots": ["~/code", "/srv/repos"], "prRoots": ["~/code"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(home, "code"), "/srv/repos"}; !slices.Equal(repoRoots, want) {
		t.Errorf("roots %q, want %q", repoRoots, want)
	}
	if want := []string{filepath.Join(home, "code")}; !slices.Equal(prRoots, want) {
		t.Errorf("prRoots %q, want %q", prRoots, want)
	}
}

// --base starts a task's worktree from another branch: origin's, else a local one.
func TestTaskStartsFromBase(t *testing.T) {
	root := t.TempDir()
	origin, repo := filepath.Join(root, "origin"), filepath.Join(root, "repo")
	git(t, root, "init", "-q", "-b", "develop", origin)
	git(t, origin, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, origin, "checkout", "-q", "-b", "rf/stack-1")
	git(t, origin, "commit", "-q", "--allow-empty", "-m", "first of the stack")
	git(t, origin, "checkout", "-q", "develop")
	git(t, root, "clone", "-q", origin, repo)
	git(t, repo, "checkout", "-q", "-b", "local-only")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "unpushed")
	git(t, repo, "checkout", "-q", "develop")

	for n, c := range []struct{ base, want string }{
		{"rf/stack-1", "origin/rf/stack-1"},
		{"origin/rf/stack-1", "origin/rf/stack-1"},
		{"local-only", "local-only"},
	} {
		cwd := filepath.Join(root, "task-"+string(rune('a'+n)))
		if _, err := prepareTaskWorktree(repo, cwd, "Next", n+1, c.base, func(string) {}); err != nil {
			t.Fatal(err)
		}
		if got, want := git(t, cwd, "rev-parse", "HEAD"), git(t, repo, "rev-parse", c.want); got != want {
			t.Errorf("--base %s starts at %s, want %s", c.base, got, want)
		}
	}
	if _, err := prepareTaskWorktree(repo, filepath.Join(root, "task-x"), "Next", 9, "nope", func(string) {}); err == nil || !strings.Contains(err.Error(), "no branch nope") {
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
