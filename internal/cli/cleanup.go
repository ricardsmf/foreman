package cli

// foreman cleanup: the dispatches whose work is over, listed or removed from the command line.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"foreman/internal/core"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/state"
)

func RunCleanup(argv []string, out io.Writer) error {
	fs := newFlags("cleanup")
	dryRun := fs.Bool("dry-run", false, "")
	keys, err := parseFlags(fs, argv, -1)
	if err != nil {
		return err
	}
	keys, onlyHosts, err := core.CleanupOnHosts(keys, *dryRun, out)
	if err != nil || onlyHosts {
		return err
	}
	states, err := rex.AgentStates()
	if err != nil {
		return fmt.Errorf("listing Rex sessions: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
	defer cancel()
	jira := &jira.Jira{Log: func(l string) { fmt.Fprintln(os.Stderr, l) }}
	defer jira.Close()
	found := core.CleanupCandidates(ctx, jira, state.Load(), states)
	if found.Err != nil {
		return found.Err
	}
	for _, f := range found.Failed {
		fmt.Fprintln(os.Stderr, "couldn't check "+f)
	}
	picked, err := pickCandidates(found.Candidates, keys)
	if err != nil {
		return err
	}
	for _, c := range found.Candidates {
		mark := "  "
		if containsKey(picked, c.Key) {
			mark = "✓ "
		}
		fmt.Fprintf(out, "%s%s  %s  %s\n", mark, c.Key, paths.Tilde(c.Dir), strings.Join(candidateNotes(c), " · "))
	}
	if len(found.Candidates) == 0 {
		fmt.Fprintln(out, "Nothing to clean up: every dispatched ticket, PR and task is still open")
	}
	if *dryRun || len(picked) == 0 {
		return nil
	}
	done := core.RemoveCandidates(picked)
	fmt.Fprintf(out, "Removed %d worktrees, forgot %d dispatches without one\n", done.Removed, done.Forgotten)
	if len(done.Errs) > 0 {
		return errors.New(strings.Join(done.Errs, "; "))
	}
	return nil
}

// pickCandidates is the candidates named by keys, or with none named, those ^x ticks unasked.
func pickCandidates(all []core.CleanupCandidate, keys []string) ([]core.CleanupCandidate, error) {
	var picked []core.CleanupCandidate
	if len(keys) == 0 {
		for _, c := range all {
			if core.DefaultPicked(c) {
				picked = append(picked, c)
			}
		}
		return picked, nil
	}
	for _, k := range keys {
		n := core.IndexKey(all, k)
		if n < 0 {
			return nil, fmt.Errorf("%s isn't ready to clean up: its ticket is open, its PR open or its session running", k)
		}
		picked = append(picked, all[n])
	}
	return picked, nil
}

func containsKey(cs []core.CleanupCandidate, key string) bool { return core.IndexKey(cs, key) >= 0 }

func candidateNotes(c core.CleanupCandidate) []string {
	notes := []string{c.Reason}
	if c.Main {
		notes = append(notes, "checkout stays")
	}
	if c.Dirty {
		notes = append(notes, "uncommitted changes")
	}
	if c.Kept != "" {
		notes = append(notes, "kept: "+c.Kept)
	}
	if c.Agent != "" {
		notes = append(notes, "agent "+c.Agent)
	}
	return notes
}
