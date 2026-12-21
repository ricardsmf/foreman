package main

// Where things are on this machine: the home directory, the roots the repos are under, and the
// files foreman keeps and reads.

import (
	"os"
	"path/filepath"
	"strings"
)

var (
	home, _   = os.UserHomeDir()
	repoRoots = []string{filepath.Join(home, "work", "code"), filepath.Join(home, "projects")}
	stateFile = filepath.Join(home, ".local", "state", "foreman", "state.json")
	// evidenceRoot holds each agent's report and screenshots, outside every repo so a commit can't pick them up.
	evidenceRoot = filepath.Join(home, ".local", "state", "foreman", "evidence")
	mcpConfig    = filepath.Join(home, ".config", "mcp", "mcp.json")
	// installedPlugins is Claude Code's record of its plugins.
	installedPlugins = filepath.Join(home, ".claude", "plugins", "installed_plugins.json")
)

func tilde(p string) string { return strings.Replace(p, home, "~", 1) }

func mapTilde(paths []string) []string {
	out := make([]string, len(paths))
	for n, p := range paths {
		out[n] = tilde(p)
	}
	return out
}

// expandHome is p with a leading ~/ as this machine's home directory.
func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// samePath is whether a and b are one directory, by whatever symlink each was reached.
func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}
