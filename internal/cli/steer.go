package cli

// What the queue's x, enter and K do to an agent, as commands: foreman reviewed, resume and close.
// The queue drawn in Lua (rex/foreman_queue.lua) runs them.

import (
	"fmt"
	"io"
	"strings"

	"foreman/internal/dispatch"
	"foreman/internal/github"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
)

// myPrs lists the open PRs; tests put a fake here.
var myPrs = func() ([]github.Pr, error) {
	prs, _, err := github.OpenPrs()
	return prs, err
}

// RunReviewed takes an agent, or with --pr a PR, out of what waits on me until it has something new.
func RunReviewed(argv []string, out io.Writer) error {
	fs := newFlags("reviewed")
	pr := fs.Bool("pr", false, "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	var it queue.Item
	if *pr {
		prs, err := myPrs()
		if err != nil {
			return fmt.Errorf("PRs: %w", err)
		}
		found := false
		for _, i := range queue.Items(state.Load(), nil, prs) {
			if i.Kind == queue.PrItem && strings.EqualFold(i.Key, args[0]) {
				it, found = i, true
			}
		}
		if !found {
			return fmt.Errorf("%s is no open PR of yours, nor one that asks for your review", args[0])
		}
	} else if _, it, err = lookup(args[0]); err != nil {
		return err
	}
	if !it.Pending() {
		return fmt.Errorf("%s has nothing waiting for you", it.Key)
	}
	if _, err := state.Update(func(s *state.State) { s.Dismissed[it.DismissKey()] = it.Sig }); err != nil {
		return err
	}
	fmt.Fprintln(out, "✓ Marked "+it.Key+" reviewed")
	return nil
}

// RunResume reopens a closed agent on its latest conversation, and prints its new session's ID.
func RunResume(argv []string, out io.Writer) error {
	args, err := parseFlags(newFlags("resume"), argv, 1)
	if err != nil {
		return err
	}
	s, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	if it.Agent != "" && it.Agent != queue.Unreachable {
		return fmt.Errorf("%s's session is open", it.Key)
	}
	id, err := dispatch.Resume(s, it.Key, it.Title, it.Dir, "")
	if err != nil {
		return fmt.Errorf("resuming %s: %w", it.Key, err)
	}
	fmt.Fprintln(out, id)
	return nil
}

// RunClose closes an agent's session, or with --drop takes a closed agent off the queue. Each
// refuses the other's case: what a caller saw open may have closed since.
func RunClose(argv []string, out io.Writer) error {
	fs := newFlags("close")
	now, drop := fs.Bool("now", false, ""), fs.Bool("drop", false, "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	_, it, err := lookup(args[0])
	switch {
	case err != nil:
		return err
	case it.Agent == queue.Unreachable:
		return unreachable(it)
	case *drop && it.Agent != "":
		return fmt.Errorf("%s's session is open; foreman close %s closes it", it.Key, it.Key)
	case *drop:
		if _, err := state.Update(func(s *state.State) {
			s.Change(it.Key, func(d *state.Dispatched) { d.Hidden = true })
		}); err != nil {
			return err
		}
		fmt.Fprintln(out, "✓ Dropped "+it.Key+"; its worktree and report stay")
		return nil
	case it.Agent == "":
		return fmt.Errorf("%s's session is closed; foreman close --drop %s takes it off the queue", it.Key, it.Key)
	case it.Agent == "working" && !*now:
		return fmt.Errorf("%s is still working; --now closes it anyway", it.Key)
	}
	if err := rex.Client.Kill(it.Session); err != nil {
		return fmt.Errorf("closing %s's session: %w", it.Key, err)
	}
	fmt.Fprintln(out, "✓ Closed "+it.Key+"'s session")
	return nil
}
