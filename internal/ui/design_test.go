package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"foreman/internal/rex/rextest"
	"foreman/internal/testkit"
	"foreman/internal/tui"
)

// A group's heading is the list's structure: bold, in the text's colour unless it is blocked,
// with how many rows it holds.
func TestBoardHeadings(t *testing.T) {
	rextest.Use(t)
	testkit.TempState(t)
	testkit.TempHome(t)
	m := screenBoard(t)
	shown := strings.Split(testkit.Looks(m.content()), "\n")
	heading := func(text string) string {
		for n, l := range shown {
			if strings.TrimSpace(l) == text {
				if n+1 < len(shown) && strings.HasPrefix(shown[n+1], "    ") {
					return strings.Join(strings.Fields(shown[n+1])[1:], " ")
				}
				return ""
			}
		}
		t.Errorf("no heading %q in:\n%s", text, ansi.Strip(m.content()))
		return ""
	}
	for text, want := range map[string]string{"In progress  2": "bold", "Blocked  1": "fg=ansi1 bold", "To do  1": "bold"} {
		if got := heading(text); !strings.HasPrefix(got, want) {
			t.Errorf("heading %q is %q; want %q", text, got, want)
		}
	}
}

// A rule parts the two sides, so the board and what sits beside it don't read as one wall.
func TestSidesRuled(t *testing.T) {
	a := testApp(t, false)
	bw, _ := a.widths()
	lines := strings.Split(a.content(), "\n")
	for n, l := range lines[:len(lines)-3] {
		cells := []rune(ansi.Strip(l))
		if len(cells) <= bw+1 || cells[bw+1] != '│' {
			t.Fatalf("line %d has no rule at column %d: %q", n, bw+1, ansi.Strip(l))
		}
	}
	if got := testkit.Looks(ansi.Cut(lines[0], bw+1, bw+2)); !strings.Contains(got, "fg="+testkit.ColourName(tui.Surface)) {
		t.Errorf("the rule is %q; want it in the surface grey", got)
	}
}
