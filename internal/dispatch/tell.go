package dispatch

// Telling the agent on a PR's branch to deal with a conflict or with review threads: typed into its
// pane, or what a closed one is resumed on.

import (
	"fmt"
	"os"
	"path/filepath"

	"foreman/internal/eventlog"
	"foreman/internal/github"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
)

// PrAgent is the agent fixing the PR, else the one dispatched on its ticket, found by the Jira key in
// its title or branch. One I dropped from the queue isn't among items, but it is closed, so it is
// built from the state.
func PrAgent(s state.State, items []queue.Item, p github.Pr) (queue.Item, bool) {
	key := state.FixKey(p.Key)
	if _, fixing := s.Dispatched[key]; !fixing {
		key = github.JiraKey(p, nil)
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
	said := "✓ Told " + agent.Key + " to " + what
	if agent.Agent == "" {
		if _, err := Resume(s, agent.Key, agent.Title, agent.Dir, ask); err != nil {
			return "", err
		}
		said = "✓ Resumed " + agent.Key + " to " + what
	} else if err := rex.SendToAgent(agent.Session, agent.Block, ask); err != nil {
		return "", err
	}
	_ = eventlog.Append(agent.Key, eventlog.Entry{By: eventlog.ByMe, Kind: eventlog.KindReply, Text: what})
	return said, nil
}
