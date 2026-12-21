package paths

// Where things are on this machine: the home directory, the roots the repos are under, and the
// files foreman keeps and reads.

import (
	"os"
	"path/filepath"
	"strings"
)

var (
	Home, _   = os.UserHomeDir()
	RepoRoots = []string{filepath.Join(Home, "work", "code"), filepath.Join(Home, "projects")}
	StateFile = filepath.Join(Home, ".local", "state", "foreman", "state.json")
	// EvidenceRoot holds each agent's report and screenshots, outside every repo so a commit can't pick them up.
	EvidenceRoot = filepath.Join(Home, ".local", "state", "foreman", "evidence")
	McpConfig    = filepath.Join(Home, ".config", "mcp", "mcp.json")
	// InstalledPlugins is Claude Code's record of its plugins.
	InstalledPlugins = filepath.Join(Home, ".claude", "plugins", "installed_plugins.json")
)

func Tilde(p string) string { return strings.Replace(p, Home, "~", 1) }

func MapTilde(paths []string) []string {
	out := make([]string, len(paths))
	for n, p := range paths {
		out[n] = Tilde(p)
	}
	return out
}

// ExpandHome is p with a leading ~/ as this machine's home directory.
func ExpandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(Home, rest)
	}
	return p
}

func Exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// SamePath is whether a and b are one directory, by whatever symlink each was reached.
func SamePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}
