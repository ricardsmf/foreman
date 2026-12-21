package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"foreman/internal/paths"
)

// config.json's roots replace where the repos are looked for, and its PrRoots which of them have
// their PRs listed.
func TestRootsFromConfig(t *testing.T) {
	oldConfig, oldRoots, oldPrRoots, oldHosts := File, paths.RepoRoots, PrRoots, Hosts
	t.Cleanup(func() { File, paths.RepoRoots, PrRoots, Hosts = oldConfig, oldRoots, oldPrRoots, oldHosts })
	File = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(File, []byte(`{"roots": ["~/code", "/srv/repos"], "prRoots": ["~/code"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := LoadConfig(); err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(paths.Home, "code"), "/srv/repos"}; !slices.Equal(paths.RepoRoots, want) {
		t.Errorf("roots %q, want %q", paths.RepoRoots, want)
	}
	if want := []string{filepath.Join(paths.Home, "code")}; !slices.Equal(PrRoots, want) {
		t.Errorf("prRoots %q, want %q", PrRoots, want)
	}
}
