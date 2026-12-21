package tui

import (
	"testing"

	"foreman/internal/testkit"
)

func TestDim(t *testing.T) {
	if got, want := testkit.Looks(dim("a"+Bold("b")+"c")), "abc\n    0-0 faint\n    1-1 bold faint\n    2-2 faint\n"; got != want {
		t.Errorf("dim = %q; want %q", got, want)
	}
}
