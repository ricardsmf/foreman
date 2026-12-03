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
	"time"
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
	calls   [][]string        // every command but list, whole
	keys    map[string]string // a create's --key, by the card it made
	off     bool
	// noProject is the Inbox knowing no project: every command but list fails.
	noProject bool
}

func useFakeCards(t *testing.T, b *fakeCards) {
	t.Helper()
	old := plannotator
	t.Cleanup(func() { plannotator = old })
	plannotator = func(_ context.Context, args ...string) ([]byte, error) {
		if b.off {
			return nil, errors.New("plannotator card list: board_off: The Board is off.")
		}
		if args[1] != "list" {
			if b.noProject {
				return nil, errors.New("plannotator card " + args[1] + ": card_no_project: not a project")
			}
			b.calls = append(b.calls, args)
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
			made := func(id string) ([]byte, error) { return json.Marshal(map[string]any{"card": map[string]any{"id": id}}) }
			idem := argOf(args, "--key")
			if id, ok := b.keys[idem]; ok {
				return made(id)
			}
			col := argOf(args, "--column")
			name := fmt.Sprint(len(b.cards) + 1)
			c := map[string]any{"column": col}
			if ref := argOf(args, "--ref"); ref != "" {
				name = ref[strings.LastIndex(ref, "/")+1:]
				c["refs"] = []map[string]any{{"source": "jira", "ref": name}}
			}
			c["id"] = "crd_" + name
			b.cards = append(b.cards, c)
			b.changes = append(b.changes, "create "+name+" "+col+" "+args[2])
			if idem != "" {
				if b.keys == nil {
					b.keys = map[string]string{}
				}
				b.keys[idem] = "crd_" + name
			}
			return made("crd_" + name)
		case "link":
			b.changes = append(b.changes, "link "+args[2]+" "+argOf(args, "--pr"))
		case "ship":
			find(args[2])["column"] = "done"
			b.changes = append(b.changes, "ship "+args[2])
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

// argOf is the value args give name, "" without it.
func argOf(args []string, name string) string {
	if at := slices.Index(args, name); at >= 0 && at+1 < len(args) {
		return args[at+1]
	}
	return ""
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

// useBoard sets plannotatorBoard to a project of its own for the test.
func useBoard(t *testing.T) *PlannotatorBoard {
	t.Helper()
	old := plannotatorBoard
	t.Cleanup(func() { plannotatorBoard = old })
	plannotatorBoard = &PlannotatorBoard{Dir: t.TempDir()}
	return plannotatorBoard
}

// A ticket's dispatch puts the sync's own card in progress, made when it has none, and records the
// ticket's status as synced: the next sync, Jira unchanged, leaves the card there.
func TestTicketDispatchMovesItsCard(t *testing.T) {
	tempState(t)
	board := useBoard(t)
	b := &fakeCards{cards: []map[string]any{card("FLD-1", "todo")}}
	useFakeCards(t, b)
	var said []string
	progress := func(line string) { said = append(said, line) }
	tickets := map[string]*fakeTicket{
		"FLD-1": {"Odoo drain lease", "TO DO", "To Do", true},
		"FLD-2": {"Team management page", "TO DO", "To Do", true},
	}
	for _, key := range []string{"FLD-1", "FLD-2"} {
		tk := tickets[key]
		markDispatched(key, tk.summary, t.TempDir(), "s", agentPi, "",
			cardFrom{Issue: &Issue{Key: key, Summary: tk.summary, Status: tk.status, Category: tk.category}}, progress)
	}
	if want := []string{"move crd_FLD-1 in_progress", "create FLD-2 in_progress Team management page"}; !slices.Equal(b.changes, want) {
		t.Fatalf("changes %q, want %q", b.changes, want)
	}
	if got := argOf(b.calls[1], "--project"); got != board.Dir {
		t.Errorf("made in %s, want the Board's %s", got, board.Dir)
	}
	s := loadState()
	for _, key := range []string{"FLD-1", "FLD-2"} {
		if d := s.Dispatched[key]; d.Card != "crd_"+key || d.CardDir != board.Dir {
			t.Errorf("%s's card %q in %q", key, d.Card, d.CardDir)
		}
		if s.BoardSynced[key] != "TO DO" {
			t.Errorf("%s synced as %q", key, s.BoardSynced[key])
		}
	}
	if len(said) != 0 {
		t.Errorf("said %q", said)
	}

	b.changes = nil
	if _, err := syncBoard(context.Background(), fakeBoardJira(t, tickets), *board); err != nil {
		t.Fatal(err)
	}
	if len(b.changes) != 0 {
		t.Errorf("the sync moved the dispatched cards back: %q", b.changes)
	}
}

// A task's dispatch gets a card of its own, in its repo's main checkout and keyed to the dispatch.
// Its PR links it and moves it to review, and the PR's merge ships it. A review's and a fix's cards
// carry their PR, and ship when it merges or drop when it closes. ^x ships a task's card.
func TestDispatchCardFollowsItsWork(t *testing.T) {
	tempState(t)
	b := &fakeCards{}
	useFakeCards(t, b)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, wt := filepath.Join(root, "app"), filepath.Join(root, "app-task-1")
	git(t, root, "init", "-q", "-b", "main", repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, repo, "worktree", "add", "-q", "-b", "rf/add-a-flag", wt)
	var said []string
	progress := func(line string) { said = append(said, line) }
	changed := func(want ...string) {
		t.Helper()
		if !slices.Equal(b.changes, want) {
			t.Errorf("changes %q, want %q", b.changes, want)
		}
		b.changes = nil
	}

	markDispatched("task:app-1", "Add a flag", wt, "s1", agentPi, "", cardFrom{}, progress)
	changed("create 1 in_progress Add a flag")
	d := loadState().Dispatched["task:app-1"]
	create := b.calls[0]
	if d.Card != "crd_1" || d.CardDir != repo || argOf(create, "--project") != repo || argOf(create, "--key") != "foreman:task:app-1:"+d.ID {
		t.Errorf("card %q in %q, made with %q", d.Card, d.CardDir, create)
	}

	url := "https://github.com/o/app/pull/7"
	if _, link := notePrs(loadState(), []Pr{{Key: "o/app#7", URL: url, Mine: true, Branch: "rf/add-a-flag", Checkout: repo}}); link != nil {
		link()
	}
	changed("link crd_1 "+url, "move crd_1 in_review")

	oldEnd := prEnd
	t.Cleanup(func() { prEnd = oldEnd })
	prEnd = func(dir, num string) (string, time.Time, error) { return "MERGED", time.Now(), nil }
	noteOwnPrsEnded(goneOwnPrs(loadState(), nil))
	changed("ship crd_1")
	discard(map[string]string{"task:app-1": "session closed"}, byMe)
	changed() // shipped already

	markDispatched("fix:o/app#7", "Fix the flag", wt, "s2", agentPi, "", cardFrom{PrURL: url}, progress)
	markDispatched("o/app#8", "Another flag", wt, "s3", agentPi, "", cardFrom{PrURL: "https://github.com/o/app/pull/8"}, progress)
	changed("create 2 in_progress Fix the flag", "create 3 in_progress Another flag")
	if got := argOf(b.calls[len(b.calls)-2], "--pr"); got != url {
		t.Errorf("the fix's card links %q, want %q", got, url)
	}
	noteEnded("fix:o/app#7", "closed")
	noteEnded("o/app#8", "merged")
	changed("drop crd_2", "ship crd_3")

	markDispatched("task:app-2", "Tidy up", wt, "s4", agentPi, "", cardFrom{}, progress)
	b.changes = nil
	discard(map[string]string{"task:app-2": "session closed"}, byMe)
	changed("ship crd_4")
	if last := b.calls[len(b.calls)-1]; argOf(last, "--say") != "Cleaned up" {
		t.Errorf("shipped with %q", last)
	}
	if len(said) != 0 {
		t.Errorf("said %q", said)
	}
}

// A folder the Inbox doesn't know has no Board: the dispatch says nothing of it and has no card.
// Any other failure is one line of the dispatch's progress, and the dispatch is recorded all the same.
func TestDispatchCardWithoutABoard(t *testing.T) {
	tempState(t)
	useBoard(t)
	b := &fakeCards{noProject: true}
	useFakeCards(t, b)
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	var said []string
	progress := func(line string) { said = append(said, line) }
	markDispatched("task:app-1", "Add a flag", repo, "s1", agentPi, "", cardFrom{}, progress)
	markDispatched("FLD-1", "Page", repo, "s2", agentPi, "", cardFrom{Issue: &Issue{Key: "FLD-1", Summary: "Page", Status: "TO DO"}}, progress)
	s := loadState()
	if len(said) != 0 || s.Dispatched["task:app-1"].Card != "" || s.Dispatched["FLD-1"].Card != "" || len(s.BoardSynced) != 0 {
		t.Errorf("said %q, state %+v", said, s)
	}

	b.noProject, b.off = false, true
	markDispatched("task:app-2", "Another", repo, "s3", agentPi, "", cardFrom{}, progress)
	if len(said) != 1 || !strings.Contains(said[0], "board_off") {
		t.Errorf("said %q", said)
	}
	if d, ok := loadState().Dispatched["task:app-2"]; !ok || d.Card != "" {
		t.Errorf("recorded %+v, %v", d, ok)
	}
}
