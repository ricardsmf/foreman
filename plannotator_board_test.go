package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBoardColumn(t *testing.T) {
	for _, c := range []struct{ status, category, want string }{
		{"TO DO", "To Do", "todo"},
		{"Refining", "To Do", "todo"},
		{"IN PROGRESS", "In Progress", "in_progress"},
		{"Ongoing", "In Progress", "in_progress"},
		{"IN REVIEW", "In Progress", "in_review"},
		{"Staging", "In Progress", "done"},
		{"In Staging", "In Progress", "done"},
		{"Ready for Release", "In Progress", "done"},
		{"Done", "Done", "done"},
		{"BLOCKED", "Blocked", "backlog"},
	} {
		if got := boardColumn(c.status, c.category); got != c.want {
			t.Errorf("%s (%s): %s, want %s", c.status, c.category, got, c.want)
		}
	}
}

func TestCardTitle(t *testing.T) {
	if got := cardTitle("Team management page"); got != "Team management page" {
		t.Errorf("short: %q", got)
	}
	long := "App closes battery swap and HAL retrofit work orders; Maintenance and Printer Roll Replacement send Locker Functional"
	got := cardTitle(long)
	if !strings.HasSuffix(got, "…") || len([]rune(got)) > 61 || !strings.HasPrefix(long, strings.TrimSuffix(got, "…")) {
		t.Errorf("long: %q", got)
	}
}

// fakeTicket is a ticket as the fake Jira holds it.
type fakeTicket struct {
	summary, status, category string
	mine                      bool
}

// fakeBoardJira answers the searches syncBoard makes from tickets: the open ones of mine, the
// keys asked for one by one, and which are mine.
func fakeBoardJira(t *testing.T, tickets map[string]*fakeTicket) *Jira {
	j, _ := newFakeJira(t, func(tool string, args map[string]any) (string, bool) {
		jql, _ := args["jql"].(string)
		var keys []string
		switch {
		case strings.HasPrefix(jql, "("): // mine
			for k, tk := range tickets {
				if tk.mine {
					keys = append(keys, k)
				}
			}
		case strings.HasPrefix(jql, "key in ("):
			for _, k := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(jql, "key in ("), ")"), ", ") {
				if _, ok := tickets[k]; ok {
					keys = append(keys, k)
				}
			}
		default:
			for k, tk := range tickets {
				if tk.mine && tk.category != "Done" {
					keys = append(keys, k)
				}
			}
		}
		slices.Sort(keys)
		var issues []map[string]any
		for _, k := range keys {
			tk := tickets[k]
			issues = append(issues, map[string]any{"key": k, "fields": map[string]any{
				"summary": tk.summary,
				"status":  map[string]any{"name": tk.status, "statusCategory": map[string]any{"name": tk.category}},
			}})
		}
		b, _ := json.Marshal(map[string]any{"issues": issues, "isLast": true})
		return string(b), false
	})
	return j
}

// fakeCards is a Board in memory behind the plannotator CLI, and the commands that changed it.
type fakeCards struct {
	cards   []map[string]any
	changes []string
	off     bool
}

func useFakeCards(t *testing.T, b *fakeCards) {
	t.Helper()
	old := plannotator
	t.Cleanup(func() { plannotator = old })
	plannotator = func(_ context.Context, args ...string) ([]byte, error) {
		if b.off {
			return nil, errors.New("plannotator card list: board_off: The Board is off.")
		}
		find := func(id string) map[string]any {
			for _, c := range b.cards {
				if c["id"] == id {
					return c
				}
			}
			t.Fatalf("no card %s", id)
			return nil
		}
		switch args[1] {
		case "list":
			return json.Marshal(map[string]any{"cards": b.cards})
		case "create":
			at := slices.Index(args, "--ref")
			key := args[at+1][strings.LastIndex(args[at+1], "/")+1:]
			col := args[slices.Index(args, "--column")+1]
			b.cards = append(b.cards, map[string]any{"id": "crd_" + key, "column": col,
				"refs": []map[string]any{{"source": "jira", "ref": key}}})
			b.changes = append(b.changes, "create "+key+" "+col+" "+args[2])
		case "move":
			find(args[2])["column"] = args[3]
			b.changes = append(b.changes, "move "+args[2]+" "+args[3])
		case "drop":
			find(args[2])["column"] = "dropped"
			b.changes = append(b.changes, "drop "+args[2])
		default:
			t.Fatalf("plannotator %v", args)
		}
		return []byte("{}"), nil
	}
}

func card(key, column string) map[string]any {
	return map[string]any{"id": "crd_" + key, "column": column, "refs": []map[string]any{{"source": "jira", "ref": key}}}
}

// Jira leads, one way: a ticket gets a card in the column its status says, a card I moved stays
// until its ticket's status changes, a card I dropped stays dropped, and a ticket that leaves the
// search is followed to done, or dropped when someone else has it.
func TestSyncBoard(t *testing.T) {
	tempState(t)
	tickets := map[string]*fakeTicket{
		"FLD-1": {"Odoo drain lease", "IN PROGRESS", "In Progress", true},
		"FLD-2": {"Team management page", "Staging", "In Progress", true},
		"FLD-3": {"Not for the Board", "TO DO", "To Do", true},
		"FLD-4": {"Printer WO auto-close", "TO DO", "To Do", true},
	}
	j := fakeBoardJira(t, tickets)
	b := &fakeCards{cards: []map[string]any{card("FLD-1", "todo"), card("FLD-3", "dropped"), card("FLD-4", "todo")}}
	useFakeCards(t, b)
	board := PlannotatorBoard{Dir: t.TempDir()}
	ctx := context.Background()
	sync := func() []string {
		t.Helper()
		b.changes = nil
		if _, err := syncBoard(ctx, j, board); err != nil {
			t.Fatal(err)
		}
		return b.changes
	}

	if got, want := sync(), []string{"move crd_FLD-1 in_progress", "create FLD-2 done Team management page"}; !slices.Equal(got, want) {
		t.Fatalf("first sync: %q, want %q", got, want)
	}
	if got := loadState().BoardSynced; got["FLD-1"] != "IN PROGRESS" || got["FLD-2"] != "Staging" || got["FLD-3"] != "TO DO" {
		t.Errorf("recorded %v", got)
	}

	b.cards[0]["column"] = "in_review" // moved by hand
	if got := sync(); len(got) != 0 {
		t.Fatalf("nothing changed in Jira, yet: %q", got)
	}

	tickets["FLD-1"].status, tickets["FLD-1"].category = "BLOCKED", "In Progress"
	if got, want := sync(), []string{"move crd_FLD-1 backlog"}; !slices.Equal(got, want) {
		t.Fatalf("FLD-1 blocked: %q, want %q", got, want)
	}

	tickets["FLD-1"].mine = false
	tickets["FLD-4"].status, tickets["FLD-4"].category = "Done", "Done"
	if got, want := sync(), []string{"drop crd_FLD-1", "move crd_FLD-4 done"}; !slices.Equal(got, want) {
		t.Fatalf("left the search: %q, want %q", got, want)
	}
	got := loadState().BoardSynced
	if _, ok := got["FLD-1"]; ok {
		t.Errorf("still follows a ticket someone else has: %v", got)
	}
	if _, ok := got["FLD-4"]; ok {
		t.Errorf("still follows a done ticket: %v", got)
	}
	if changes := sync(); len(changes) != 0 {
		t.Errorf("a sync with nothing new: %q", changes)
	}
}

// With the Board off, foreman watch says so once, not on every poll.
func TestSyncBoardFailsOnce(t *testing.T) {
	tempState(t)
	old := plannotatorBoard
	t.Cleanup(func() { plannotatorBoard = old })
	plannotatorBoard = &PlannotatorBoard{Dir: t.TempDir()}
	useFakeCards(t, &fakeCards{off: true})
	var notes []string
	l := &watchLoop{note: func(text string, _ color.Color) { notes = append(notes, text) },
		jira: fakeBoardJira(t, map[string]*fakeTicket{"FLD-1": {"x", "TO DO", "To Do", true}})}
	l.syncBoard()
	l.syncBoard()
	if count(notes, "board_off") != 1 {
		t.Errorf("notes %q", notes)
	}
}

func TestPlannotatorBoardConfig(t *testing.T) {
	oldFile, oldBoard := configFile, plannotatorBoard
	t.Cleanup(func() { configFile, plannotatorBoard = oldFile, oldBoard })
	configFile = filepath.Join(t.TempDir(), "config.json")
	write := func(s string) error {
		if err := os.WriteFile(configFile, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return loadConfig()
	}
	if err := write(`{"plannotatorBoard": {}}`); err == nil {
		t.Error("a Board with no dir should be an error")
	}
	if err := write(`{"plannotatorBoard": {"dir": "~/work/x"}}`); err != nil {
		t.Fatal(err)
	}
	if plannotatorBoard == nil || plannotatorBoard.Dir != filepath.Join(home, "work/x") {
		t.Fatalf("board %+v", plannotatorBoard)
	}
	if got := plannotatorBoard.jql(); got != fmt.Sprintf("project = %s AND assignee = currentUser() AND statusCategory != Done", defaultProject) {
		t.Errorf("default jql %q", got)
	}
}
