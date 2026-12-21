package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foreman/internal/core"
	"foreman/internal/testkit"
)

// A kept worktree says why where I look: its queue row, ^x and foreman cleanup, which leave it
// unticked. A ticket whose PR ended is listed there even while the ticket is open.
func TestKeptWorktreeShows(t *testing.T) {
	if _, what := core.ItemLabel(core.QueueItem{Kind: core.AgentItem, Key: "FLD-2", Group: core.Closed, Report: "r", Kept: "uncommitted changes"}); !strings.Contains(what, "worktree kept: uncommitted changes") {
		t.Errorf("row: %q", what)
	}
	c := core.CleanupCandidate{Key: "FLD-2", Reason: "merged", Kept: "uncommitted changes"}
	if notes := candidateNotes(c); !slices.Contains(notes, "kept: uncommitted changes") || core.DefaultPicked(c) {
		t.Errorf("notes %q, ticked %t", notes, core.DefaultPicked(c))
	}
	repo := filepath.Join(t.TempDir(), "app")
	testkit.Git(t, filepath.Dir(repo), "init", "-q", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "worktree", "add", "-q", repo+"-fld-2")
	got, ok, err := core.CheckCleanup(context.Background(), nil, "FLD-2", repo+"-fld-2", "merged", false)
	if !ok || err != nil || got.Reason != "merged" || got.Main {
		t.Errorf("a ticket whose PR merged: %+v, %t, %v", got, ok, err)
	}
}
