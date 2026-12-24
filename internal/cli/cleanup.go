package cli

// foreman cleanup: the dispatches whose work is over, listed or removed from the command line.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"foreman/internal/cleanup"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/state"
)

func RunCleanup(argv []string, out io.Writer) error {
	fs := newFlags("cleanup")
	dryRun := fs.Bool("dry-run", false, "")
	asJSON := fs.Bool("json", false, "")
	keys, err := parseFlags(fs, argv, -1)
	if err != nil {
		return err
	}
	if *asJSON && len(keys) > 0 {
		return usageError(errors.New("--json lists every candidate, and takes no KEY"))
	}
	keys, onlyHosts, err := cleanup.OnHosts(keys, *dryRun, out)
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
	found := cleanup.Candidates(ctx, jira, state.Load(), states)
	if found.Err != nil {
		return found.Err
	}
	if *asJSON {
		return printJSON(out, candidatesOf(found))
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
	done := cleanup.RemoveCandidates(picked)
	fmt.Fprintf(out, "Removed %d worktrees, forgot %d dispatches without one\n", done.Removed, done.Forgotten)
	if len(done.Errs) > 0 {
		return errors.New(strings.Join(done.Errs, "; "))
	}
	return nil
}

// A candidateInfo is a dispatch cleanup can remove, as --json lists it.
type candidateInfo struct {
	Key    string   `json:"key"`
	Dir    string   `json:"dir"`
	Notes  []string `json:"notes"`  // why it is over, and what speaks against removing it
	Picked bool     `json:"picked"` // cleanup with no KEY removes it
}

type candidateList struct {
	Candidates []candidateInfo `json:"candidates"`
	Failed     []string        `json:"failed,omitempty"` // those that couldn't be checked, and why
}

func candidatesOf(found cleanup.Msg) candidateList {
	list := candidateList{Candidates: []candidateInfo{}, Failed: found.Failed}
	for _, c := range found.Candidates {
		list.Candidates = append(list.Candidates, candidateInfo{c.Key, paths.Tilde(c.Dir), candidateNotes(c), cleanup.DefaultPicked(c)})
	}
	return list
}

// pickCandidates is the candidates named by keys, or with none named, those ^x ticks unasked.
func pickCandidates(all []cleanup.Candidate, keys []string) ([]cleanup.Candidate, error) {
	var picked []cleanup.Candidate
	if len(keys) == 0 {
		for _, c := range all {
			if cleanup.DefaultPicked(c) {
				picked = append(picked, c)
			}
		}
		return picked, nil
	}
	for _, k := range keys {
		n := cleanup.IndexKey(all, k)
		if n < 0 {
			return nil, fmt.Errorf("%s isn't ready to clean up: its ticket is open, its PR open or its session running", k)
		}
		picked = append(picked, all[n])
	}
	return picked, nil
}

func containsKey(cs []cleanup.Candidate, key string) bool { return cleanup.IndexKey(cs, key) >= 0 }

func candidateNotes(c cleanup.Candidate) []string {
	notes := []string{c.Reason}
	if c.Main {
		notes = append(notes, "checkout stays")
	}
	if c.Scratch {
		notes = append(notes, "no repo: its scratch directory")
	}
	if c.Dirty {
		notes = append(notes, "uncommitted changes")
	}
	if c.Kept != "" {
		notes = append(notes, "kept: "+c.Kept)
	}
	if c.Shared != "" {
		notes = append(notes, "also "+c.Shared+"'s worktree")
	}
	if c.Agent != "" {
		notes = append(notes, "agent "+c.Agent)
	}
	return notes
}
