package testkit

// Each test package's TestMain.

import (
	"os"
	"path/filepath"
	"testing"

	"foreman/internal/paths"
	"foreman/internal/platform"
)

// Main runs a package's tests so that none writes my state file, each running against one of its
// own unless it names another, nor shows a notification on this Mac, unless a test puts its own in
// Notify's place, nor reaches Jira with my sign-in. A package's TestMain calls it.
func Main(m *testing.M) {
	dir, err := os.MkdirTemp("", "foreman-test-*")
	if err != nil {
		panic(err)
	}
	paths.StateFile = filepath.Join(dir, "state.json")
	platform.Notify = func(string, string, string) error { return nil }
	platform.Offline = true
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
