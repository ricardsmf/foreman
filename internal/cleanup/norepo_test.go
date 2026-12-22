package cleanup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"foreman/internal/paths"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// A task with no repo is a cleanup candidate once its session closes; cleaning it up removes its
// scratch directory with whatever the agent left there.
func TestCleanupRemovesATasksScratchDirectory(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	dir := state.TaskDir("task:1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Check(context.Background(), nil, "task:1", state.Dispatched{Dir: dir}, true); ok || err != nil {
		t.Errorf("open session: candidate %t, %v", ok, err)
	}
	c, ok, err := Check(context.Background(), nil, "task:1", state.Dispatched{Dir: dir}, false)
	if !ok || err != nil || c.Reason != "session closed" || !c.Scratch || c.Main || c.Dirty {
		t.Fatalf("closed session: %+v, %t, %v", c, ok, err)
	}
	if got := RemoveCandidates([]Candidate{c}); got.Removed != 1 || len(got.Errs) != 0 || paths.Exists(dir) {
		t.Errorf("removed %+v; the directory is there: %t", got, paths.Exists(dir))
	}
}
