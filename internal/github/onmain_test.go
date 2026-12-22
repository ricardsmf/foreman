package github

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"foreman/internal/config"
	"foreman/internal/paths"
	"foreman/internal/testkit"
)

// A merge is on main once main has nothing to gain from it, whatever branch the PR merged into.
func TestOnMain(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	oldRoots, oldPrRoots := paths.RepoRoots, config.PrRoots
	paths.RepoRoots, config.PrRoots = []string{root}, []string{root}
	t.Cleanup(func() { paths.RepoRoots, config.PrRoots = oldRoots, oldPrRoots })
	testkit.Git(t, root, "init", "-q", "app")
	testkit.Git(t, filepath.Join(root, "app"), "remote", "add", "origin", "git@github.com:O/app.git")
	testkit.WriteFile(t, filepath.Join(bin, "gh"), `#!/bin/sh
case "$*" in
*"owner=o"*"p5:pullRequest(number:5)"*) echo '{"data":{"repository":{"main":null,"master":{"name":"master"},"other":{"name":"develop"},
  "p5":{"mergeCommit":{"oid":"c5"}},"p6":{"mergeCommit":{"oid":"c6"}},"p7":{"mergeCommit":{"oid":"c7"}},"p8":{"mergeCommit":null}}}}' ;;
*'ref(qualifiedName:"refs/heads/master")'*'p5:compare(headRef:"c5")'*) echo '{"data":{"repository":{"ref":{"p5":{"status":"BEHIND"},"p6":{"status":"DIVERGED"},"p7":{"status":"IDENTICAL"}}}}}' ;;
*) echo "gh $*" >&2; exit 1 ;;
esac
`)
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	got, err := OnMain([]string{"app#5", "app#6", "app#7", "app#8", "elsewhere#1", "app#5"})
	if want := map[string]bool{"app#5": true, "app#7": true}; err != nil || !maps.Equal(got, want) {
		t.Errorf("on main: %v, %v; want %v", got, err, want)
	}
}
