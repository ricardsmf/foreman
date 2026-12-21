package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/testkit"
)

// A footer breaks between keys rather than cutting one off.
func TestHintsWrapBetweenKeys(t *testing.T) {
	lines := Hints("↑↓ pick · enter dispatch · esc quit", 26)
	if len(lines) != 2 || !strings.Contains(lines[1], "quit") || strings.Contains(lines[0], "quit") {
		t.Errorf("hints: %q", lines)
	}
	if one := Hints("↑↓ pick · enter dispatch · esc quit", 80); len(one) != 1 {
		t.Errorf("hints on a wide screen: %q", one)
	}
}

// A list item's wrapped lines hang under its text, and a fenced block isn't styled as markdown.
func TestRenderMarkdownHangsAndFences(t *testing.T) {
	got := RenderMarkdown([]string{"- one two three four", "```", "a **b** c", "```"}, 12)
	want := []string{Fg(Overlay, "· ") + "one two", "  three four", Fg(Overlay, "```"), Fg(Subtext, "a **b** c"), Fg(Overlay, "```")}
	if !slices.Equal(got, want) {
		t.Errorf("renderMarkdown:\n%q\nwant\n%q", got, want)
	}
}

// The divider names the lines shown only when the text is longer than its pane.
func TestDividerShowsScrollPosition(t *testing.T) {
	if d := Divider(40, 0, 10, 8); strings.Contains(d, "of") {
		t.Errorf("a text that fits: %q", d)
	}
	if d := Divider(40, 5, 10, 30); !strings.Contains(d, "6–15 of 30") {
		t.Errorf("a scrolled text: %q", d)
	}
}

// A field's cursor moves by character, word and line, and what is typed or deleted is at it.
func TestEditText(t *testing.T) {
	text, back := "fix the login", 0
	for _, step := range []struct{ key, want string }{
		{"alt+left", "fix the login"},
		{"x", "fix the xlogin"},
		{"backspace", "fix the login"},
		{"alt+backspace", "fix login"},
		{"home", "fix login"},
		{"A", "Afix login"},
		{"ctrl+k", "A"},
		{"b", "Ab"},
		{"ctrl+u", ""},
		{"left", ""},
	} {
		var ok bool
		if text, back, ok = EditText(text, back, testkit.Key(step.key)); !ok || text != step.want {
			t.Fatalf("after %s: %q (ok %t), want %q", step.key, text, ok, step.want)
		}
	}
	if _, _, ok := EditText("a", 0, tea.KeyPressMsg{Code: tea.KeyF5}); ok {
		t.Error("a key that edits nothing was taken")
	}
	// Each line of a longer text has its own start.
	if got, _, _ := EditText("one\ntwo", 0, testkit.Key("ctrl+u")); got != "one\n" {
		t.Errorf("ctrl+u on the second line: %q", got)
	}
	if got := InsertText("ac", 1, "b"); got != "abc" {
		t.Errorf("insertText: %q", got)
	}
	if got := testkit.Looks(CursorText("ab", 1)); got != "ab\n    1-1 reverse\n" {
		t.Errorf("cursorText: %q", got)
	}
}

// The list of keys scrolls, and any other key closes it.
func TestHelpScrolls(t *testing.T) {
	scroll := 0
	if !HelpInput(tea.KeyPressMsg{Code: tea.KeyDown}, &scroll) || scroll != 1 {
		t.Errorf("down: scroll %d", scroll)
	}
	if HelpInput(testkit.Key("x"), &scroll) || scroll != 0 {
		t.Errorf("another key: scroll %d", scroll)
	}
	if lines := RenderHelp("foreman", BoardHelp, 80, 12, &scroll); len(lines) != 12 || !strings.Contains(lines[1], "of") {
		t.Errorf("a short pane: %d lines, rule %q", len(lines), lines[1])
	}
}
