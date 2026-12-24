package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foreman/internal/config"
)

// In a script or an agent's shell foreman alone says what there is, and a word that is no command
// is named, with the commands there are.
func TestNoCommand(t *testing.T) {
	args, terminal, file := os.Args, onTerminal, config.File
	t.Cleanup(func() { os.Args, onTerminal, config.File = args, terminal, file })
	onTerminal = func() bool { return false }
	// run reads the config first, and mine says nothing about the commands.
	config.File = filepath.Join(t.TempDir(), "config.json")
	for _, c := range []struct {
		argv []string
		want string
	}{
		{nil, "usage: foreman"},
		{[]string{"agnets", "--json"}, `no command "agnets"`},
		{[]string{"queue"}, `no command "queue"`},
	} {
		os.Args = append([]string{"foreman"}, c.argv...)
		if err := run(); err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "foreman agents | repos") {
			t.Errorf("foreman %q: %v, want %q and the commands", c.argv, err, c.want)
		}
	}
}
