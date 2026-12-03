package main

// foreman watch keeps my Jira tickets on Plannotator's Board: one card per ticket, in the column its
// Jira status says. Jira leads, one way: a card moves only when its ticket's status changes, so a
// card I move by hand stays until Jira moves on, and nothing here writes to Jira.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// PlannotatorBoard is the config's plannotatorBoard: which tickets go on the Board and which
// Plannotator project (a folder the Inbox knows) holds their cards.
type PlannotatorBoard struct {
	Dir string `json:"dir"`
	// JQL picks the tickets; open ones of mine in the default project when "".
	JQL string `json:"jql,omitempty"`
}

// plannotatorBoard is nil while the config has none, and then nothing syncs.
var plannotatorBoard *PlannotatorBoard

func (b PlannotatorBoard) jql() string {
	return cmp.Or(b.JQL, "project = "+defaultProject+" AND assignee = currentUser() AND statusCategory != Done")
}

// boardColumn is the Board column a ticket's status puts its card in. Staging is deployed to dev,
// which is done as far as the Board goes; a blocked ticket waits in the backlog.
func boardColumn(status, category string) string {
	s := strings.ToLower(status)
	switch {
	case strings.Contains(s, "blocked"):
		return "backlog"
	case strings.Contains(s, "staging"), strings.Contains(s, "release"), category == "Done":
		return "done"
	case strings.Contains(s, "review"):
		return "in_review"
	case category == "In Progress":
		return "in_progress"
	}
	return "todo"
}

// plannotator runs the plannotator CLI and returns its stdout, or an error with the first line it
// printed. launchd's PATH may not hold ~/.local/bin, where Plannotator installs it.
var plannotator = func(ctx context.Context, args ...string) ([]byte, error) {
	bin, err := exec.LookPath("plannotator")
	if err != nil {
		bin = filepath.Join(home, ".local", "bin", "plannotator")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := firstLine(strings.TrimSpace(cmp.Or(stderr.String(), string(out))))
		what := args[0]
		if what == "card" {
			what += " " + args[1]
		}
		return nil, fmt.Errorf("plannotator %s: %s", what, cmp.Or(msg, err.Error()))
	}
	return out, nil
}

// A boardCard is what the sync reads of a card: the Jira ticket it links to and where it sits.
type boardCard struct {
	ID     string
	Column string
}

// jiraCards are the project's cards that link a Jira ticket, by its key. A dropped card counts, so
// a ticket I dropped from the Board doesn't come back as a new card.
func jiraCards(ctx context.Context, dir string) (map[string]boardCard, error) {
	out, err := plannotator(ctx, "card", "list", "--anyone", "--all", "--project", dir, "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Cards []struct {
			ID     string `json:"id"`
			Column string `json:"column"`
			Refs   []struct {
				Source string `json:"source"`
				Ref    string `json:"ref"`
			} `json:"refs"`
		} `json:"cards"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("plannotator card list: %w", err)
	}
	cards := map[string]boardCard{}
	for _, c := range list.Cards {
		for _, r := range c.Refs {
			if r.Source == "jira" && r.Ref != "" {
				cards[r.Ref] = boardCard{c.ID, c.Column}
			}
		}
	}
	return cards, nil
}

// cardTitle is the ticket's summary, cut to fit a Board card.
func cardTitle(summary string) string {
	const most = 60
	if len([]rune(summary)) <= most {
		return summary
	}
	cut := string([]rune(summary)[:most])
	if at := strings.LastIndex(cut, " "); at > most/2 {
		cut = cut[:at]
	}
	return strings.TrimRight(cut, " ,;:-") + "…"
}

// syncBoard brings the Board in line with the tickets' Jira statuses, and returns what it did, one
// line each. A ticket the search no longer finds is read alone: done, its card goes to done;
// assigned to someone else, its card is dropped; either way foreman stops following it.
func syncBoard(ctx context.Context, jira *Jira, b PlannotatorBoard) ([]string, error) {
	issues, _, err := jira.issues(ctx, b.jql())
	if err != nil {
		return nil, err
	}
	cards, err := jiraCards(ctx, b.Dir)
	if err != nil {
		return nil, err
	}
	synced := loadState().BoardSynced
	listed := map[string]bool{}
	var did []string
	var errs []error
	record := map[string]string{} // key → status now on the Board, "" to stop following it

	for _, i := range issues {
		listed[i.Key] = true
		line, err := placeCard(ctx, b, i, cards, synced)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		record[i.Key] = i.Status
		if line != "" {
			did = append(did, line)
		}
	}

	var gone []string
	for key := range synced {
		if !listed[key] {
			gone = append(gone, key)
		}
	}
	slices.Sort(gone)
	if len(gone) > 0 {
		now, _, err := jira.issues(ctx, "key in ("+strings.Join(gone, ", ")+")")
		if err != nil {
			errs = append(errs, err)
		} else {
			found := map[string]Issue{}
			for _, i := range now {
				found[i.Key] = i
			}
			for _, key := range gone {
				i, ok := found[key]
				c, has := cards[key]
				switch {
				case !ok || !has || c.Column == "dropped":
				case !i.Mine:
					if _, err := plannotator(ctx, "card", "drop", c.ID, "Assigned to someone else in Jira", "--project", b.Dir); err != nil {
						errs = append(errs, err)
						continue
					}
					did = append(did, key+" dropped: assigned to someone else")
				default:
					line, err := placeCard(ctx, b, i, cards, synced)
					if err != nil {
						errs = append(errs, err)
						continue
					}
					if line != "" {
						did = append(did, line)
					}
				}
				record[key] = ""
			}
		}
	}

	if len(record) > 0 {
		if _, err := updateState(func(s *State) {
			for key, status := range record {
				if status == "" {
					delete(s.BoardSynced, key)
				} else {
					s.BoardSynced[key] = status
				}
			}
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return did, errors.Join(errs...)
}

// placeCard makes the ticket's card, or moves it when its Jira status changed since the last sync,
// or when foreman hasn't followed the ticket before. A card I dropped stays dropped.
func placeCard(ctx context.Context, b PlannotatorBoard, i Issue, cards map[string]boardCard, synced map[string]string) (string, error) {
	column := boardColumn(i.Status, i.Category)
	say := "Jira: " + i.Status
	c, has := cards[i.Key]
	if !has {
		_, err := plannotator(ctx, "card", "create", cardTitle(i.Summary), "--column", column,
			"--ref", site+"/browse/"+i.Key, "--say", say, "--project", b.Dir)
		if err != nil {
			return "", err
		}
		return i.Key + " added to " + column, nil
	}
	last, followed := synced[i.Key]
	if c.Column == "dropped" || (followed && last == i.Status) || c.Column == column {
		return "", nil
	}
	if _, err := plannotator(ctx, "card", "move", c.ID, column, "--say", say, "--project", b.Dir); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s moved to %s (%s)", i.Key, column, i.Status), nil
}

// Each dispatch has a card on the Board too, in progress from its start, that follows its PR to
// review and its end to done. A ticket's is the sync's own card; anything else gets one of its own
// in its repo's main checkout, the project Plannotator folds a worktree into.

// cardTimeout bounds each card command: the Board mirrors the work, and neither a dispatch nor a
// poll waits long on it.
const cardTimeout = 5 * time.Second

// A cardFrom is what a dispatch's card is made from beyond its record: the ticket, for a ticket's
// dispatch, and the PR's URL, for a review's or a fix's.
type cardFrom struct {
	Issue *Issue
	PrURL string
}

// cardCommand runs plannotator card op in dir's project.
func cardCommand(ctx context.Context, dir, op string, args ...string) ([]byte, error) {
	return plannotator(ctx, append(append([]string{"card", op}, args...), "--project", dir)...)
}

// noProject is whether the card command failed because the Inbox doesn't know its folder: there is
// no Board there, which is no failure.
func noProject(err error) bool { return err != nil && strings.Contains(err.Error(), "card_no_project") }

// createCard makes a card in dir's project and returns its ID.
func createCard(ctx context.Context, dir, title, column string, flags ...string) (string, error) {
	out, err := cardCommand(ctx, dir, "create", append([]string{title, "--column", column, "--json"}, flags...)...)
	if err != nil {
		return "", err
	}
	var v struct {
		Card struct {
			ID string `json:"id"`
		} `json:"card"`
	}
	if json.Unmarshal(out, &v) != nil || v.Card.ID == "" {
		return "", fmt.Errorf("plannotator card create: no card in %q", firstLine(string(out)))
	}
	return v.Card.ID, nil
}

// dispatchCard puts key's dispatch, id, on the Board in progress and keeps its card on the record.
// A ticket's card, in plannotatorBoard's project, is the sync's own: its status is recorded as
// synced, so the next sync leaves the card where the dispatch put it. Without plannotatorBoard a
// ticket gets a card of its own, as a task does. A task with no repo has no checkout to hold one.
// It returns what went wrong, in a line, or "".
func dispatchCard(key, id, title, cwd string, from cardFrom) string {
	ctx, cancel := context.WithTimeout(context.Background(), cardTimeout)
	defer cancel()
	ticket := isTicket(key) && plannotatorBoard != nil && from.Issue != nil
	var dir, card string
	var err error
	switch {
	case ticket:
		dir = plannotatorBoard.Dir
		card, err = ticketCard(ctx, dir, *from.Issue)
	case noRepoTask(key):
		return ""
	default:
		if dir = mainCheckout(cwd); dir == "" {
			return ""
		}
		// The key makes a retried create return the card the first one made.
		flags := []string{"--key", "foreman:" + key + ":" + id}
		if from.PrURL != "" {
			flags = append(flags, "--pr", from.PrURL)
		}
		card, err = createCard(ctx, dir, cardTitle(title), "in_progress", flags...)
	}
	if noProject(err) {
		return ""
	}
	if err == nil {
		_, err = updateState(func(s *State) {
			if ticket && from.Issue.Status != "" {
				s.BoardSynced[key] = from.Issue.Status
			}
			if card != "" && s.Dispatched[key].ID == id {
				s.change(key, func(d *Dispatched) { d.Card, d.CardDir = card, dir })
			}
		})
	}
	if err != nil {
		return "Board: " + firstLine(err.Error())
	}
	return ""
}

// ticketCard is the ticket's card in dir's project, made or moved to in progress. A card I dropped
// stays dropped, and isn't the dispatch's: "".
func ticketCard(ctx context.Context, dir string, i Issue) (string, error) {
	cards, err := jiraCards(ctx, dir)
	if err != nil {
		return "", err
	}
	c, has := cards[i.Key]
	switch {
	case !has:
		return createCard(ctx, dir, cardTitle(i.Summary), "in_progress", "--ref", site+"/browse/"+i.Key)
	case c.Column == "dropped":
		return "", nil
	case c.Column != "in_progress":
		if _, err := cardCommand(ctx, dir, "move", c.ID, "in_progress"); err != nil {
			return "", err
		}
	}
	return c.ID, nil
}

// cardOp runs a card command on the dispatch's card, when it has one. Nothing waits on it and
// nothing reports its failure: the Board catches up at the dispatch's next change, or I move it.
func cardOp(d Dispatched, op string, args ...string) {
	if d.Card == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cardTimeout)
	defer cancel()
	_, _ = cardCommand(ctx, d.CardDir, op, append([]string{d.Card}, args...)...)
}

// endCard ships the dispatch's card when its work merged, its ticket is done or its task cleaned
// up, and drops it when its PR closed. One already shipped or dropped, as its record's ends tell,
// stays.
func endCard(d Dispatched, how string) {
	if d.PrEnded != "" || d.Ended != "" {
		return
	}
	switch how {
	case "merged", "done":
		cardOp(d, "ship")
	case "cleaned up":
		cardOp(d, "ship", "--say", "Cleaned up")
	case "closed":
		cardOp(d, "drop", "PR closed")
	}
}

// expandHome turns a leading ~/ into the home directory.
func expandHome(dir string) string {
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return dir
}
