package ui

import (
	"flag"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"foreman/internal/jira"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
	"foreman/internal/tui"
)

var updateScreens = flag.Bool("update", false, "rewrite testdata/screens from what the screens draw now")

// onBackground is whether some of line sits on bg.
func onBackground(line string, bg color.Color) bool {
	for _, l := range uv.NewStyledString(line).Lines(ansi.WcWidth) {
		for _, c := range l {
			if c.Style.Bg != nil && testkit.ColourName(c.Style.Bg) == testkit.ColourName(bg) {
				return true
			}
		}
	}
	return false
}

// matchScreen compares a screen's look with testdata/screens/<name>.txt, or writes it there
// under -update.
func matchScreen(t *testing.T, name, screen string) {
	t.Helper()
	path := filepath.Join("testdata", "screens", name+".txt")
	got := testkit.Looks(screen)
	if *updateScreens {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to record it)", err)
	}
	if got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for n := range max(len(gl), len(wl)) {
			g, w := "", ""
			if n < len(gl) {
				g = gl[n]
			}
			if n < len(wl) {
				w = wl[n]
			}
			if g != w {
				t.Errorf("%s differs from %s at its line %d:\n got  %q\n want %q", name, path, n+1, g, w)
				return
			}
		}
	}
}

func screenBoard(t *testing.T) *Board {
	t.Helper()
	m := &Board{
		InFlight: map[ViewKind]bool{}, LastLoad: map[ViewKind]time.Time{}, Details: map[string][]string{}, DetailOK: map[string]bool{},
		Agents: map[string]string{"s1": "working"}, PrFilter: "all", StatusColor: tui.Overlay, Title: "FLD open tickets", State: state.Load(),
		issues: []Row{
			issueRow(jira.Issue{Key: "FLD-1", Summary: "[Reports App] Removal report PDFs: show the totals", Status: "In Progress", Category: "In Progress", Assignee: "Ricardo Ferreira", Mine: true}),
			issueRow(jira.Issue{Key: "FLD-2", Summary: "Investigate discrepancy in spare parts consumption between DeBloq and P&I", Status: "In Progress", Category: "In Progress", Assignee: "Álvaro Fontaínhas Terroso"}),
			issueRow(jira.Issue{Key: "FLD-3", Summary: "Sync manufacturer SKU to Airtable", Status: "Blocked", Category: "In Progress"}),
			issueRow(jira.Issue{Key: "FLD-4", Summary: "Odoo: one retrofit block per visit", Status: "In Review", Category: "In Progress", Assignee: "ivan.zarro"}),
			issueRow(jira.Issue{Key: "FLD-5", Summary: "Daily Slack retrofit report", Status: "To Do", Category: "To Do", Assignee: "ivan.zarro"}),
		},
	}
	m.Details["FLD-2"] = []string{
		"# Investigate discrepancy", "", "There are **significant** discrepancies between the `DeBloq` and P&I numbers.", "",
		"## Context", "", "- Large differences detected", "- Airtable comparison views:", "  - [Less records](https://airtable.com/appP53BGzZZAfQvrf/tbltJb8iqIJK4G18G)", "",
		"```", "select * from consumption", "```",
	}
	m.DetailOK["FLD-2"] = true
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return m
}

// TestScreensLook pins how the main screens look, cell by cell: what they say, in which colours
// and weights. A change to the styling that means to keep the look keeps these.
func TestScreensLook(t *testing.T) {
	rextest.Use(t, rex.Session{ID: "s1", Label: "fld-1", State: "working"})
	testkit.TempState(t)
	testkit.TempHome(t)
	t.Setenv("REX_BLOCK", "")
	testkit.MarkDispatched(t, "FLD-1", "/w/app-fld-1")
	_, _ = state.Update(func(s *state.State) { s.Change("FLD-1", func(d *state.Dispatched) { d.Session = "s1" }) })

	m := screenBoard(t)
	m.cursor = 1
	matchScreen(t, "board", m.content())
	m.reading = readAll
	matchScreen(t, "board-reading", m.content())
	m.reading = 0
	m.help = true
	matchScreen(t, "board-help", m.content())
	m.help = false
	m.openForm(m.issues[1])
	m.form.context = "Look at the Airtable automation\nfirst"
	m.form.contextBack = 6
	m.form.field = fieldContext
	matchScreen(t, "board-form", m.content())

	a := testApp(t, false)
	matchScreen(t, "app", a.content())

	testkit.MarkDispatched(t, "FLD-2", "/w/2")
	if err := os.WriteFile(filepath.Join(state.EvidenceDir("FLD-2"), "report.md"), []byte(sampleReport), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = state.Update(func(s *state.State) {
		s.Dispatched["FLD-3"] = state.Dispatched{Dir: "/w/3", Title: "[Reports App] Three", Session: "s3"}
	})
	q := &Queue{Details: map[string][]string{}, width: 100, height: 40, State: state.Load(), StatusColor: tui.Overlay,
		sessions: []rex.Session{{ID: "s1", Label: "fld-1", State: "working"}, {ID: "s3", Label: "fld-3", State: "blocked", Kind: "question", Msg: "Which store: Redis or Postgres?"}}}
	q.rebuild()
	matchScreen(t, "queue", q.content())
	q.input(tea.KeyPressMsg{Code: tea.KeyDown})
	q.input(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	matchScreen(t, "queue-brief", q.content())
	q.input(tea.KeyPressMsg{Code: tea.KeyEscape})
	q.input(tea.KeyPressMsg{Code: tea.KeyTab})
	// The header shows today's date, and the recorded screen the day it was recorded on.
	matchScreen(t, "queue-today", strings.Replace(q.content(), time.Now().Format("Mon 2 Jan"), "Thu 26 Nov", 1))

	// The greys a light terminal gets.
	sub, over, sur, sel, pan := tui.Subtext, tui.Overlay, tui.Surface, tui.BgSelected, tui.BgPanel
	t.Cleanup(func() { tui.Subtext, tui.Overlay, tui.Surface, tui.BgSelected, tui.BgPanel = sub, over, sur, sel, pan })
	tui.SetTheme(color.Black, color.White)
	m = screenBoard(t)
	m.cursor = 1
	matchScreen(t, "board-light", m.content())
}
