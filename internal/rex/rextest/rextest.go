// Package rextest is a Rex that holds sessions in memory, for tests.
package rextest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"foreman/internal/paths"
	"foreman/internal/rex"
)

func ForgetHostListings() {
	rex.HostListings.Lock()
	defer rex.HostListings.Unlock()
	rex.HostListings.Sessions = map[string][]rex.Session{}
	rex.HostListings.Asked = map[string]time.Time{}
	rex.HostListings.Down = map[string]time.Time{}
	rex.HostListings.Used = map[string]bool{}
}

// Fake is a Rex that holds sessions in memory and notes what it was asked to do.
type Fake struct {
	Mu    sync.Mutex
	Open  []rex.Session
	Lists int
	// HostLists has the agent hosts asked for their sessions, in order.
	HostLists []string
	Calls     []string
	Cmds      map[string][]string // the command each new session was started with, by label
	Down      int                 // how many more listings fail, as while Rex isn't running
	// HostDown fails every listing of an agent host.
	HostDown bool
	// ShowFails is a session show fails on, as on one that closed.
	ShowFails string
	Types     []string // the types of block it makes
	// Run answers HostRun, as a host's foreman would.
	Run func(host string, argv []string) (string, error)
}

func (f *Fake) note(format string, args ...any) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Calls = append(f.Calls, fmt.Sprintf(format, args...))
}

func (f *Fake) Sessions() ([]rex.Session, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Lists++
	if f.Down > 0 {
		f.Down--
		return nil, errors.New("rex: no server")
	}
	open := slices.Clone(f.Open)
	if f.HostDown {
		open = slices.DeleteFunc(open, func(s rex.Session) bool { h, _ := rex.SplitSession(s.ID); return h != "" })
	}
	return open, nil
}

func (f *Fake) NewSession(host, label, cwd, window string, cmd []string) (string, string, error) {
	if host != "" {
		f.note("new %s on %s in %s", label, host, cwd)
	} else {
		f.note("new %s", label)
	}
	f.Mu.Lock()
	if f.Cmds == nil {
		f.Cmds = map[string][]string{}
	}
	f.Cmds[label] = cmd
	f.Mu.Unlock()
	return rex.HostSession(host, "session:"+label), "block:" + label, nil
}

func (f *Fake) ListOn(host string) ([]rex.Session, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if host != "" {
		f.HostLists = append(f.HostLists, host)
		if f.HostDown {
			return nil, errors.New(host + ": no server")
		}
	}
	return rex.SessionsOn(f.Open, host), nil
}

// HostRun answers with Run when it is set, and else runs the command on this machine.
func (f *Fake) HostRun(host, in string, argv []string, timeout time.Duration) (string, error) {
	where := host
	if in != "" {
		where += " in " + in
	}
	f.note("run %s %s", where, strings.Join(argv, " "))
	if f.Run != nil {
		return f.Run(host, argv)
	}
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	return string(out), err
}

// HostCopy copies on this machine: in a test, a host's paths are this machine's.
func (f *Fake) HostCopy(host string, up bool, src, dst string) error {
	f.note("copy %s %t %s %s", host, up, src, dst)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := exec.Command("cp", "-Rp", src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s", out)
	}
	return nil
}

func (f *Fake) CreateSession(label, window string, layout rex.Layout) (string, error) {
	b, _ := json.Marshal(layout)
	f.note("create %s %s %s", label, window, b)
	return "session:" + label, nil
}

func (f *Fake) Flavors() ([]string, error) { return f.Types, nil }

func (f *Fake) Kill(session string) error { f.note("kill %s", session); return nil }

func (f *Fake) Move(session, after string) error {
	f.note("move %s after %s", session, after)
	return nil
}

func (f *Fake) Show(session string) error {
	f.note("show %s", session)
	if session == f.ShowFails {
		return errors.New("no session " + session)
	}
	return nil
}

func (f *Fake) Capture(session, block string) (string, error) {
	f.note("capture %s %s", session, block)
	return "screen of " + block, nil
}

func (f *Fake) Submit(s, block, text string) error {
	f.note("submit %s %s %s", s, block, text)
	return nil
}

func (f *Fake) Press(s, block, key string) error {
	f.note("press %s %s %s", s, block, key)
	return nil
}

func (f *Fake) Split(block string, cmd []string) error {
	f.note("split %s %s", block, strings.Join(cmd, "\x00"))
	return nil
}

// Use puts a fake Rex and an empty state file in place for the test.
func Use(t *testing.T, open ...rex.Session) *Fake {
	t.Helper()
	f := &Fake{Open: open}
	oldRex, oldState := rex.Client, paths.StateFile
	rex.Client, paths.StateFile = f, filepath.Join(t.TempDir(), "state.json")
	t.Cleanup(func() { rex.Client, paths.StateFile = oldRex, oldState })
	return f
}

func Pane(id string, placed bool, records ...rex.Record) rex.Pane {
	return rex.Pane{ID: id, Placed: placed, Records: records}
}
