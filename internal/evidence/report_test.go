package evidence

import (
	"path/filepath"
	"testing"

	"foreman/internal/testkit"
)

func TestOutcome(t *testing.T) {
	file := filepath.Join(t.TempDir(), "report.md")
	for _, tc := range []struct{ name, report, headline, question string }{
		{"no question", "\n# Built  it\n\n## Questions, answered\n\nold\n", "Built it", ""},
		{"a question", "# Built it\n\n## Question\n\nWhich\none?\n\n## Open\n\nrest\n", "Built it", "Which one?"},
		{"one with code", "# Built it\n\n### Questions:\n\n```sh\n# a comment\n```\nRun it?\n", "Built it", "```sh # a comment ``` Run it?"},
		{"empty", "", "", ""},
	} {
		testkit.WriteFile(t, file, tc.report)
		if h, q := Outcome(file); h != tc.headline || q != tc.question {
			t.Errorf("%s: %q, %q; want %q, %q", tc.name, h, q, tc.headline, tc.question)
		}
	}
}

// Marked, a report has something new to say with another outcome or question, not without one.
func TestTold(t *testing.T) {
	was := OutcomeSig("Built it", "Which one?")
	for _, tc := range []struct {
		name, sig string
		want      bool
	}{
		{"the same", OutcomeSig("Built it", "Which one?"), true},
		{"answered", OutcomeSig("Built it", ""), true},
		{"another question", OutcomeSig("Built it", "When?"), false},
		{"another outcome", OutcomeSig("Built both", ""), false},
	} {
		if got := Told(was, tc.sig); got != tc.want {
			t.Errorf("%s: told %t, want %t", tc.name, got, tc.want)
		}
	}
	if Told("", OutcomeSig("Built it", "")) {
		t.Error("a report never marked")
	}
	if Told(OutcomeSig("Built it", ""), was) {
		t.Error("a question asked since")
	}
}
