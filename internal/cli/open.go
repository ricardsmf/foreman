package cli

// foreman open: the Rex session foreman lives in, one pane of foreman's block, or of the
// board and the queue. A key binding in Rex only runs this.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"foreman/internal/paths"
	"foreman/internal/rex"
)

// homeSession is the label of foreman's own Rex session, and of its pane.
const homeSession = "foreman"

// homeBlock is the block rex/foreman_queue.lua declares, which that session holds.
const homeBlock = "com.ricardsmf.foremanqueue.queue"

const openUsage = `usage: foreman open [--print | SESSION]

Go to the foreman Rex session, starting it when it isn't running: one pane of foreman's block, or
where Rex's config doesn't declare that, of the board and the queue. --print prints the session's
ID instead of showing it in the Rex app, for a key binding that selects it in the app the key was
pressed in. SESSION, an ID or a label, goes to that session instead, or to foreman's while it isn't
open: what a click on foreman's notification runs.`

func RunOpen(argv []string, out io.Writer) error {
	if len(argv) == 1 && (argv[0] == "--help" || argv[0] == "-h") {
		fmt.Fprintln(out, openUsage)
		return nil
	}
	print := len(argv) == 1 && argv[0] == "--print"
	if len(argv) > 1 || (len(argv) == 1 && !print && strings.HasPrefix(argv[0], "-")) {
		return errors.New(openUsage)
	}
	if len(argv) == 1 && !print && rex.Client.Show(argv[0]) == nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	id, err := openHome(exe)
	if err != nil {
		return err
	}
	if print {
		fmt.Fprintln(out, id)
		return nil
	}
	return rex.Client.Show(id)
}

// openHome returns the foreman session's ID, starting the session when none is labelled so.
func openHome(exe string) (string, error) {
	sessions, err := rex.OpenSessions()
	if err != nil {
		return "", err
	}
	if n := slices.IndexFunc(sessions, func(s rex.Session) bool { return s.Label == homeSession }); n >= 0 {
		return sessions[n].ID, nil
	}
	layout := rex.PaneLayout(homeSession, paths.Home, []string{exe})
	// A Rex whose config doesn't declare the block gets the board that foreman draws itself.
	if flavors, err := rex.Client.Flavors(); err == nil && slices.Contains(flavors, homeBlock) {
		layout = rex.BlockLayout(homeSession, homeBlock)
	}
	return rex.Client.CreateSession(homeSession, homeSession, layout)
}
