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
		return nil, fmt.Errorf("plannotator %s: %s", args[0]+" "+args[1], cmp.Or(msg, err.Error()))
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

// expandHome turns a leading ~/ into the home directory.
func expandHome(dir string) string {
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return dir
}
