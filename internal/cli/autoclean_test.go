package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foreman/internal/cleanup"
	"foreman/internal/queue"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// A kept worktree says why where I look: its queue row, ^x and foreman cleanup, which leave it
// unticked. A ticket whose PR ended is listed there even while the ticket is open.
func TestKeptWorktreeShows(t *testing.T) {
	if _, what := queue.ItemLabel(queue.Item{Kind: queue.AgentItem, Key: "FLD-2", Group: queue.Closed, Report: "r", Kept: "uncommitted changes"}); !strings.Contains(what, "worktree kept: uncommitted changes") {
		t.Errorf("row: %q", what)
	}
	c := cleanup.Candidate{Key: "FLD-2", Reason: "merged", Kept: "uncommitted changes"}
	if notes := candidateNotes(c); !slices.Contains(notes, "kept: uncommitted changes") || cleanup.DefaultPicked(c) {
		t.Errorf("notes %q, ticked %t", notes, cleanup.DefaultPicked(c))
	}
	repo := filepath.Join(t.TempDir(), "app")
	testkit.Git(t, filepath.Dir(repo), "init", "-q", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", repo+"-fld-2")
	got, ok, err := cleanup.Check(context.Background(), nil, "FLD-2", state.Dispatched{Dir: repo + "-fld-2", PrEnded: "merged"}, false)
	if !ok || err != nil || got.Reason != "merged" || got.Main {
		t.Errorf("a ticket whose PR merged: %+v, %t, %v", got, ok, err)
	}
}
