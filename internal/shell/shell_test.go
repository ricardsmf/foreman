package shell

import "testing"

func TestErrorLinesPutsTheFailureFirst(t *testing.T) {
	got := ErrorLines("Preparing worktree (checking out 'b')\nfatal: 'b' is already used by worktree at '/w'")
	if FirstLine(got) != "fatal: 'b' is already used by worktree at '/w'" {
		t.Errorf("first line = %q", FirstLine(got))
	}
}
