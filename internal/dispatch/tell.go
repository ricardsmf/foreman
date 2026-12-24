package dispatch

// Telling the agent on a PR's branch to deal with a conflict or with review threads: typed into its
// pane, or what a closed one is resumed on.

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
)

// PrAgent is the agent fixing the PR, else the one whose dispatch opened it, else the one dispatched on
// its ticket, found by the Jira key in its title or branch. One I dropped from the queue isn't among items, but it is closed, so it is
// built from the state.
func PrAgent(s state.State, items []queue.Item, p github.Pr) (queue.Item, bool) {
	key := state.FixKey(p.Key)
	if _, fixing := s.Dispatched[key]; !fixing {
		// Two dispatches in one directory have the same PR: its ticket's comes first.
		if key = github.JiraKey(p, nil); s.Dispatched[key].Pr != p.Key {
			for _, k := range slices.Sorted(maps.Keys(s.Dispatched)) {
				if s.Dispatched[k].Pr == p.Key {
					key = k
					break
				}
			}
		}
	}
	d, ok := s.Dispatched[key]
	if key == "" || !ok {
		return queue.Item{}, false
	}
	for _, it := range items {
		if it.Kind == queue.AgentItem && it.Key == key {
			return it, true
		}
	}
	return queue.Item{Kind: queue.AgentItem, Key: key, Title: d.Title, Session: d.Session, Dir: d.Dir}, true
}

// BranchAgent is the PR's agent while its worktree is on the PR's branch.
func BranchAgent(s state.State, items []queue.Item, p github.Pr) (queue.Item, bool) {
	agent, ok := PrAgent(s, items, p)
	if !ok {
		return queue.Item{}, false
	}
	d := s.Dispatched[agent.Key]
	d.Dir = agent.Dir
	if _, branch, _ := place.Of(d).Work(agent.Key, d); branch != p.Branch {
		return queue.Item{}, false
	}
	return agent, true
}

// DeliverConflict has the agent on a conflicting PR's branch merge the PR's base in.
func DeliverConflict(s state.State, agent queue.Item, p github.Pr) (string, error) {
	return tellAgent(s, agent, ConflictAsk(p), fmt.Sprintf("merge %s into #%d", p.Base, p.Number))
}

// DeliverCI has the agent on a PR's branch fix what CI fails on.
func DeliverCI(s state.State, agent queue.Item, p github.Pr) (string, error) {
	return deliverCI(eventlog.ByMe, s, agent, p)
}

// ReturnCI is DeliverCI by foreman itself.
func ReturnCI(s state.State, agent queue.Item, p github.Pr) (string, error) {
	return deliverCI(eventlog.ByForeman, s, agent, p)
}

// deliverCI keeps the commit the agent was told of, so that the upkeep doesn't tell it again.
func deliverCI(by string, s state.State, agent queue.Item, p github.Pr) (string, error) {
	said, err := tellAgentAs(by, s, agent, CIAsk(p), fmt.Sprintf("fix #%d's CI", p.Number))
	if err == nil {
		_, err = state.Update(func(s *state.State) { s.Change(agent.Key, func(d *state.Dispatched) { d.CIAsked = p.Head }) })
	}
	return said, err
}

// CIAsk is what the agent on a PR's branch is told when its CI fails.
func CIAsk(p github.Pr) string {
	ask := fmt.Sprintf("CI fails on PR #%d, on this branch: %s. Read why (`gh pr checks %[1]d`, `gh run view --log-failed`) and fix the cause, keeping to the PR's scope: never by skipping or loosening a check. "+
		"A failure this branch didn't cause, as a flaky test or a broken base, leave as it is and say so in your report. "+
		"Then run here what failed there, and commit. ", p.Number, strings.Join(p.Failing, ", "))
	if !PublishesFix(p.Mine, p.Branch) {
		return ask + "Don't push. Say in your report what failed and why."
	}
	return ask + "Once it is green, push the branch with a plain `git push`, never with force; with one still red, don't push, and say in your report which one and why. " +
		AskFirst + " Say in your report what failed, why, and what you pushed."
}

// DeliverBuild approves the scope the agent stopped on, and has it build that.
func DeliverBuild(s state.State, agent queue.Item) (string, error) {
	ask := "Your scope is approved. Build it, from step 2 of the workflow on, with the oracles it names. "
	if agent.Asks != "" {
		ask += "Where it asks me something, go with the choice you said you would take. "
	}
	said, err := tellAgent(s, agent, ask+"If what you find changes the scope, stop and ask me in your report.", "build its scope")
	if err == nil {
		_, err = state.Update(func(s *state.State) { s.Change(agent.Key, func(d *state.Dispatched) { d.Scoping = false }) })
	}
	return said, err
}

// DeliverCheck has the agent run its oracles on what it has committed.
func DeliverCheck(s state.State, agent queue.Item) (string, error) {
	return tellAgent(s, agent, checkAsk, "run its oracles")
}

const checkAsk = "Commit what is left of your change, then run every oracle again on it with `foreman oracle run \"<name>\" -- <command>`, or `foreman oracle claim` for a check that is no command, until each is green. " +
	"Where you named none, name one for each thing the change must do. Fix the code where one fails, never the oracle, and commit. Don't push. Then bring your report up to date."

// DeliverPr has the agent take its change to a draft PR.
func DeliverPr(s state.State, agent queue.Item) (string, error) {
	said, err := tellAgent(s, agent, "The change is ready to be a PR, so the workflow's limit on pushing and opening one no longer holds: "+shipAsk(cmp.Or(s.Dispatched[agent.Key].Repo, agent.Dir))+
		" Don't change the Jira ticket or post to Slack. Then put the PR's link in your report.", "open a draft PR")
	if err == nil {
		_, err = state.Update(func(s *state.State) { s.Change(agent.Key, func(d *state.Dispatched) { d.OpensPr = true }) })
	}
	return said, err
}

// DeliverPush has the agent push what its open PR p lacks.
func DeliverPush(s state.State, agent queue.Item, p github.Pr) (string, error) {
	return tellAgent(s, agent, fmt.Sprintf("Push your commits to PR #%d, on this branch, with a plain `git push`, never with force, and update the PR's description where they make it wrong. %s Then bring your report up to date.", p.Number, AskFirst),
		fmt.Sprintf("push to #%d", p.Number))
}

// ThreadsFile is where a PR's review threads are written for the agent on its branch to read.
func ThreadsFile(key string) string { return filepath.Join(state.EvidenceDir(key), "threads.md") }

// ThreadsAsk is what the agent on a PR's branch is told when the PR has review threads to answer,
// which file holds. One line, as a pane takes it.
func ThreadsAsk(p github.Pr, file string) string {
	address := fmt.Sprintf("PR #%d, on this branch, has review threads to answer: they are in %s, with the PR's reviews and conversation. "+
		"Address each unresolved thread, and each review comment that asks for a change, keeping to the PR's scope; one you think is wrong or already handled, leave the code as it is and say why. "+
		"Then build, run the tests and linters that cover what you touched, and commit. ", p.Number, file)
	if !PublishesFix(p.Mine, p.Branch) {
		return address + "Don't push, reply to or resolve comments. Say in your report what you did about each thread."
	}
	return address + "Once they are green, push the branch with a plain `git push`, never with force; reply on each thread you addressed with what changed, or why you left the code as it is; resolve the threads you fixed; and update the PR description where your change makes it wrong (`gh api graphql` has `addPullRequestReviewThreadReply` and `resolveReviewThread`). " +
		"With one still red, don't push, reply or resolve, and say in your report which one and why. " + AskFirst + " Say in your report what you did about each thread, and what you pushed and posted."
}

// DeliverThreads writes the PR's discussion, as a fix's prompt has it, beside the agent's report,
// and tells the agent to address its threads.
func DeliverThreads(s state.State, agent queue.Item, p github.Pr) (string, error) {
	d, err := github.Discussion(p)
	if err != nil {
		return "", err
	}
	file := ThreadsFile(agent.Key)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	text := fmt.Sprintf("# Review threads on %s#%d\n\n%s", p.Repo, p.Number, github.DiscussionMarkdown(d))
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		return "", err
	}
	on := s.Dispatched[agent.Key]
	if file, err = place.Of(on).Hand(on, file); err != nil {
		return "", err
	}
	return tellAgent(s, agent, ThreadsAsk(p, file), fmt.Sprintf("address #%d's review threads", p.Number))
}

// tellAgent types the ask into the agent's pane, or resumes a closed agent on it, and logs what it
// was told.
func tellAgent(s state.State, agent queue.Item, ask, what string) (string, error) {
	return tellAgentAs(eventlog.ByMe, s, agent, ask, what)
}

func tellAgentAs(by string, s state.State, agent queue.Item, ask, what string) (string, error) {
	said := "✓ Told " + agent.Key + " to " + what
	if agent.Agent == queue.Unreachable {
		return "", fmt.Errorf("%s doesn't answer, so %s can't be told", agent.Host, agent.Key)
	}
	if agent.Agent == "" {
		if _, err := Resume(s, agent.Key, agent.Title, agent.Dir, ask); err != nil {
			return "", err
		}
		said = "✓ Resumed " + agent.Key + " to " + what
	} else if err := rex.SendToAgent(agent.Session, agent.Block, ask); err != nil {
		return "", err
	}
	_ = eventlog.Append(agent.Key, eventlog.Entry{By: by, Kind: eventlog.KindReply, Text: what})
	return said, nil
}
