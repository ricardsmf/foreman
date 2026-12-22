package cli

// foreman draft-review: a review's agent leaves what it found on the PR as a pending review of mine.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"foreman/internal/dispatch"
	"foreman/internal/eventlog"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/tui"
)

func RunDraftReview(argv []string, out io.Writer) error {
	fs := newFlags("draft-review")
	key := fs.String("key", "", "")
	if _, err := parseFlags(fs, argv, 0); err != nil {
		return err
	}
	s := state.Load()
	if *key == "" {
		cwd, _ := os.Getwd()
		var err error
		if *key, err = askerKey(s, os.Getenv("REX_BLOCK"), cwd); err != nil {
			return err
		}
	}
	d, ok := s.Dispatched[*key]
	if !ok || !d.Drafts {
		return fmt.Errorf("%s wasn't dispatched to draft a review", *key)
	}
	b, err := os.ReadFile(dispatch.DraftFile(*key))
	if err != nil {
		return err
	}
	var draft github.ReviewDraft
	dec := json.NewDecoder(strings.NewReader(string(b)))
	// A misspelt line would otherwise put its comment in the body without a word.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&draft); err != nil {
		return fmt.Errorf("%s: %w", dispatch.DraftFile(*key), err)
	}
	if strings.TrimSpace(draft.Body) == "" && len(draft.Comments) == 0 {
		return errors.New("the review says nothing")
	}
	pr, v, err := viewPr(*key)
	if err != nil {
		return err
	}
	diff, err := shell.Run(d.Dir, "git", "-c", "core.quotepath=off", "diff", "--no-color", "--no-ext-diff",
		"--src-prefix=a/", "--dst-prefix=b/", "-U3", "origin/"+v.BaseRefName+"...HEAD")
	if err != nil {
		return err
	}
	draft = draft.OnDiff(diff)
	url, err := github.DraftReview(pr, git.HeadCommit(d.Dir), draft)
	if err != nil {
		return err
	}
	if _, err := state.Update(func(s *state.State) {
		s.Change(*key, func(d *state.Dispatched) { d.Drafted, d.DraftedAt = url, time.Now() })
	}); err != nil {
		return err
	}
	_ = eventlog.Append(*key, eventlog.Entry{By: eventlog.ByAgent, Kind: eventlog.KindDrafted, Text: url})
	fmt.Fprintf(out, "✓ Left a pending review on %s with %s: %s\n", pr.Key, tui.Plural(len(draft.Comments), "comment"), url)
	return nil
}
