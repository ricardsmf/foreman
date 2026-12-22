package queue

import (
	"testing"

	"foreman/internal/evidence"
	"foreman/internal/github"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// Each stage is the last check the change passed, and > does what the next one takes.
func TestStageAndNext(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir() + "/reports-app"
	testkit.Git(t, "/", "init", "-q", "-b", "rf/fld-1-x", dir)
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	start := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
	head := testkit.Git(t, dir, "rev-parse", "HEAD")
	pr := func(change func(*github.Pr)) []github.Pr {
		p := github.Pr{Key: "reports-app#7", Number: 7, Mine: true, Base: "develop", Branch: "rf/fld-1-x", Checkout: dir, Head: head}
		if change != nil {
			change(&p)
		}
		return []github.Pr{p}
	}
	draft := func(p *github.Pr) { p.Draft = true }
	green := []evidence.Oracle{{Name: "a", Result: evidence.Green}}
	at := func(from string) state.Dispatched { return state.Dispatched{Dir: dir, StartedFrom: from} }
	for _, tc := range []struct {
		name    string
		key     string
		d       state.Dispatched
		oracles []evidence.Oracle
		prs     []github.Pr
		stage   Stage
		next    string
	}{
		{"nothing committed", "FLD-1", at(head), green, nil, Scoped, ""},
		{"its scope to approve", "FLD-1", state.Dispatched{Dir: dir, StartedFrom: head, Scoping: true}, nil, nil, ToScope, StepBuild},
		{"a scope on a branch with a PR", "FLD-1", state.Dispatched{Dir: dir, StartedFrom: head, Scoping: true}, nil, pr(draft), ToScope, StepBuild},
		{"built without my approving its scope here", "FLD-1", state.Dispatched{Dir: dir, StartedFrom: start, Scoping: true}, nil, nil, Built, StepCheck},
		{"committed", "FLD-1", at(start), nil, nil, Built, StepCheck},
		{"an oracle red", "FLD-1", at(start), append(green, evidence.Oracle{Name: "b", Result: evidence.Red}), nil, Built, StepCheck},
		{"an oracle that ran on other code", "FLD-1", at(start), []evidence.Oracle{{Name: "a", Result: evidence.Green, Stale: true}}, nil, Built, StepCheck},
		{"every oracle green", "FLD-1", at(start), green, nil, Checked, StepPr},
		{"a repo whose agents open no PR", "task:tool-1", at(start), green, nil, Checked, ""},
		{"a fix of someone else's PR", "fix:reports-app#7", at(start), green, nil, Checked, ""},
		{"commits its PR lacks", "FLD-1", at(start), green, pr(func(p *github.Pr) { p.Head = start }), Checked, StepPush},
		{"a draft PR", "FLD-1", at(start), nil, pr(draft), PrDraft, StepReady},
		{"a draft whose CI fails", "FLD-1", at(start), nil, pr(func(p *github.Pr) { p.Draft, p.CI = true, "failed" }), PrDraft, StepCI},
		{"in review", "FLD-1", at(start), nil, pr(nil), InReview, ""},
		{"a conflict", "FLD-1", at(start), nil, pr(func(p *github.Pr) { p.Conflict = true }), InReview, StepMergeBase},
		{"threads", "FLD-1", at(start), nil, pr(func(p *github.Pr) { p.Threads = 1 }), InReview, StepThreads},
		{"changes requested", "FLD-1", at(start), nil, pr(func(p *github.Pr) { p.Review = "changes" }), InReview, StepThreads},
		{"approved", "FLD-1", at(start), nil, pr(func(p *github.Pr) { p.Review, p.CI = "approved", "passed" }), InReview, StepMerge},
		{"approved, CI running", "FLD-1", at(start), nil, pr(func(p *github.Pr) { p.Review, p.CI = "approved", "running" }), InReview, ""},
		{"merged", "FLD-1", state.Dispatched{Dir: dir, PrEnded: "merged"}, nil, nil, Merged, StepClean},
		{"its ticket done", "FLD-1", state.Dispatched{Dir: dir, Ended: "done"}, nil, nil, Merged, StepClean},
		{"its ticket done, its PR open", "FLD-1", state.Dispatched{Dir: dir, StartedFrom: start, Ended: "done"}, nil, pr(nil), InReview, ""},
		{"its ticket done, its PR closed", "FLD-1", state.Dispatched{Dir: dir, PrEnded: "closed", Ended: "done"}, nil, nil, Merged, StepClean},
		{"its PR no longer open, how not known yet", "FLD-1", state.Dispatched{Dir: dir, StartedFrom: start, Pr: "reports-app#7"}, green, nil, InReview, ""},
		{"on main", "FLD-1", state.Dispatched{Dir: dir, PrEnded: "merged", OnMain: true}, nil, nil, OnMain, StepClean},
		{"closed", "FLD-1", state.Dispatched{Dir: dir, PrEnded: "closed"}, nil, nil, Dropped, StepClean},
		{"a review", "reports-app#7", at(start), nil, nil, NoStage, ""},
		{"a task with no repo", "task:1", at(start), nil, nil, NoStage, ""},
	} {
		stage, on := StageOf(tc.key, tc.d, tc.oracles, tc.prs)
		it := Item{Key: tc.key, Dir: dir, Stage: stage, OnPr: on, Report: "/r/report.md"}
		if next := nextOf(it, nil); stage != tc.stage || next.Do != tc.next {
			t.Errorf("%s: %q, next %q; want %q, %q", tc.name, stage, next.Do, tc.stage, tc.next)
		}
		for _, busy := range []Item{{Agent: "working"}, {Agent: "blocked"}, {Asks: "Which one?"}} {
			busy.Key, busy.Dir, busy.Stage, busy.OnPr = it.Key, it.Dir, it.Stage, it.OnPr
			// A scope's questions come with the answers it would take.
			if stage == ToScope && busy.Asks != "" {
				if next := nextOf(busy, nil); next.Do != StepBuild || !next.Twice {
					t.Errorf("a scope that asks: next %+v", next)
				}
				continue
			}
			if next := nextOf(busy, nil); next.Do != "" {
				t.Errorf("%s, %q, asking %q: next %q", tc.name, busy.Agent, busy.Asks, next.Do)
			}
		}
	}
	if next := nextOf(Item{Stage: ToScope}, nil); next.Do != "" {
		t.Errorf("no scope written: next %q", next.Do)
	}
	if next := nextOf(Item{Stage: Merged, Kept: "commits origin doesn't have"}, nil); next.Do != "" {
		t.Errorf("a worktree kept for what is in it: next %q", next.Do)
	}
	// One stacked on a PR of mine merges after it.
	if next := prNext(github.Pr{Review: "approved", CI: "passed"}, &github.Pr{}); next.Do != "" {
		t.Errorf("stacked and approved: %q", next.Do)
	}
}
