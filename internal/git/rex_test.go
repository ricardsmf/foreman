package git

import (
	"testing"

	"foreman/internal/testkit"
)

func TestRepoOf(t *testing.T) {
	main, wt := testkit.GitCheckout(t, "reports-app", "reports-app-fr-accents")
	for _, c := range []struct{ key, dir, want string }{
		{"FLD-1780", wt, "reports-app"}, // a worktree named by hand
		{"FLD-1", main, "reports-app"},  // the checkout itself
		{"FLD-1707", "/gone/reports-app-fld-1707", "reports-app"},
		{"reports-app#1185", "", "reports-app"},
		{"fix:reports-app#1185", "", "reports-app"},
		{"task:foreman-3", "", "foreman"},
		{"notes", t.TempDir(), ""}, // not a checkout
	} {
		if got := RepoOf(c.key, c.dir); got != c.want {
			t.Errorf("repoOf(%q, %q) = %q, want %q", c.key, c.dir, got, c.want)
		}
	}
}
