package queue

// How far a dispatch's change has come on its way to main, and what brings it further. The rows,
// today, the agents' status line and cleanup all go by StageOf.

import (
	"fmt"
	"slices"

	"foreman/internal/config"
	"foreman/internal/eventlog"
	"foreman/internal/evidence"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/place"
	"foreman/internal/state"
)

// A Stage is the last check a change has passed.
type Stage int

const (
	NoStage  Stage = iota // nothing on its way: a review, a task with no repo
	Scoped                // what to build is agreed
	Built                 // its branch has commits made since the dispatch
	Checked               // every oracle is green on what is committed
	PrDraft               // a draft PR of mine holds it
	InReview              // that PR is out of draft
	Merged                // the PR was merged, or the ticket is done
	OnMain                // the merge has reached the repo's main branch
	Dropped               // the PR was closed without merging
)

var stageNames = [...]string{"", "scoped", "built", "checked", "PR", "in review", "merged", "on main", "dropped"}

func (s Stage) String() string { return stageNames[s] }

// Over is whether nothing is left to do on the change but to clean up after it.
func (s Stage) Over() bool { return s >= Merged }

// inPr is whether a PR of mine holds the change as it stands.
func (s Stage) inPr() bool { return s == PrDraft || s == InReview }

// StageOf is how far the change of key's dispatch has come, and the open PR of mine on its branch,
// nil without one. A PR holds the change only while its head is the commit the agent has reached:
// with something still to push, the stage is that of the work here.
func StageOf(key string, d state.Dispatched, oracles []evidence.Oracle, prs []github.Pr) (Stage, *github.Pr) {
	switch {
	case d.OnMain:
		return OnMain, nil
	case d.PrEnded == "merged" || d.Ended == "merged" || d.Ended == "done":
		return Merged, nil
	case d.PrEnded != "" || d.Ended != "":
		return Dropped, nil
	case state.IsReview(key) || state.NoRepoTask(key):
		return NoStage, nil
	}
	repo, branch, head := place.Of(d).Work(key, d)
	var pr *github.Pr
	if p, ok := eventlog.PrOnBranch(prs, repo, branch); ok {
		pr = &p
	}
	switch {
	case pr != nil && head != "" && pr.Head == head && pr.Draft:
		return PrDraft, pr
	case pr != nil && head != "" && pr.Head == head:
		return InReview, pr
	case head == "" || d.StartedFrom == "" || head == d.StartedFrom:
		return Scoped, pr
	case passed(oracles):
		return Checked, pr
	}
	return Built, pr
}

// passed is whether there are oracles and each is green on what is committed.
func passed(oracles []evidence.Oracle) bool {
	for _, o := range oracles {
		if !o.Passes() {
			return false
		}
	}
	return len(oracles) > 0
}

// The steps that bring a change further. The first three are for its agent, the next three for the
// agent on a PR's branch.
const (
	StepCheck     = "check"
	StepPr        = "pr"
	StepPush      = "push"
	StepCI        = "ci"
	StepMergeBase = "merge-base"
	StepThreads   = "threads"
	StepReady     = "ready"
	StepMerge     = "merge"
	StepClean     = "clean"
)

// A Step is what > does on a row: the one thing that brings its change to the next stage.
type Step struct {
	Do   string `json:"do"`
	Says string `json:"says"` // as the block's foot has it
	// Twice is whether > is asked for again first: others see what it does, or it removes something.
	Twice bool `json:"twice,omitempty"`
}

// nextOf is the agent's next step, none while it works, waits on me or has nothing committed.
func nextOf(it Item, on *github.Pr) Step {
	if it.Urgent() || it.Agent == "working" || it.Asks != "" {
		return Step{}
	}
	switch {
	case it.Stage.Over():
		return Step{StepClean, "remove its worktree", true}
	case it.Stage.inPr():
		return prNext(*it.OnPr, on)
	case it.Stage == Built:
		return Step{Do: StepCheck, Says: "have it run its oracles"}
	case it.Stage == Checked && it.OnPr != nil:
		return Step{Do: StepPush, Says: fmt.Sprintf("have it push to #%d", it.OnPr.Number)}
	// With no PR of mine on its branch, a fix is of someone else's, whose branch is theirs to push to.
	case it.Stage == Checked && !state.IsFix(it.Key) && slices.Contains(config.DraftPrs, git.RepoOf(it.Key, it.Dir)):
		return Step{Do: StepPr, Says: "have it open a draft PR"}
	}
	return Step{}
}

// prNext is my PR's next step, none while it waits on others. on is the PR it is stacked on.
func prNext(p github.Pr, on *github.Pr) Step {
	switch {
	case p.CI == "failed":
		return Step{Do: StepCI, Says: "have its CI fixed"}
	case p.Conflict:
		return Step{Do: StepMergeBase, Says: "have " + p.Base + " merged in"}
	case p.Draft:
		return Step{StepReady, fmt.Sprintf("mark #%d ready for review", p.Number), true}
	case p.Review == "changes" || p.Threads > 0:
		return Step{Do: StepThreads, Says: "have its review answered"}
	case p.Review == "approved" && p.CI != "running" && on == nil:
		return Step{Do: StepMerge, Says: fmt.Sprintf("open #%d to merge it", p.Number)}
	}
	return Step{}
}
