package main

import (
	"os"
	"strings"
	"testing"
)

// In a script or an agent's shell foreman alone says what there is, and a word that is no command
// is named, with the commands there are.
func TestNoCommand(t *testing.T) {
	args, terminal := os.Args, onTerminal
	t.Cleanup(func() { os.Args, onTerminal = args, terminal })
	onTerminal = func() bool { return false }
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
