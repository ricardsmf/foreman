package cli

// foreman open: the Rex session foreman lives in, one pane of foreman's block. A key binding in Rex
// only runs this.

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"foreman/internal/rex"
)

// homeSession is the label of foreman's own Rex session, and of its pane.
const homeSession = "foreman"

// homeBlock is the block rex/foreman_queue.lua declares, which that session holds.
const homeBlock = "com.ricardsmf.foremanqueue.queue"

const openUsage = `usage: foreman open [--print | SESSION]

Go to the foreman Rex session, starting it when it isn't running: one pane of foreman's block,
which Rex's config declares (rex/foreman.lua). --print prints the session's ID instead of showing it in the Rex app, for a key binding that selects it in the app the key was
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
	id, err := openHome()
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
func openHome() (string, error) {
	sessions, err := rex.Client.Sessions()
	if err != nil {
		return "", err
	}
	if n := slices.IndexFunc(sessions, func(s rex.Session) bool { return s.Label == homeSession }); n >= 0 {
		return sessions[n].ID, nil
	}
	flavors, err := rex.Client.Flavors()
	if err != nil {
		return "", fmt.Errorf("listing Rex's block types: %w", err)
	}
	if !slices.Contains(flavors, homeBlock) {
		return "", errors.New("Rex has no foreman block: load rex/foreman.lua from ~/.config/rex/init.lua, as README's From Rex's command palette says, and run rex config reload")
	}
	return rex.Client.CreateSession(homeSession, homeSession, rex.BlockLayout(homeSession, homeBlock))
}
