package state

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"foreman/internal/paths"
	"foreman/internal/platform"
)

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"My van ALWAYS breaks!":                   "my-van-always-breaks",
		"Café — résumé: crème brûlée":             "cafe-resume-creme-brulee",
		"one two three four five six seven eight": "one-two-three-four-five-six",
		"  ---  ": "",
	} {
		if got := Slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUpdateState(t *testing.T) {
	old := paths.StateFile
	paths.StateFile = filepath.Join(t.TempDir(), "sub", "state.json")
	t.Cleanup(func() { paths.StateFile = old })

	if _, err := Update(func(s *State) { s.Dispatched["FLD-1"] = Dispatched{Dir: "/tmp/x"} }); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(func(s *State) { s.Change("FLD-1", func(d *Dispatched) { d.Session = "fld-1-x" }) }); err != nil {
		t.Fatal(err)
	}
	s := Load()
	if s.Dispatched["FLD-1"] != (Dispatched{Dir: "/tmp/x", Session: "fld-1-x"}) {
		t.Errorf("updates lost: %+v", s)
	}

	if err := os.WriteFile(paths.StateFile, []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := Load(); len(s.Dispatched) != 0 {
		t.Errorf("corrupt file should load empty, got %+v", s)
	}
	if !paths.Exists(paths.StateFile + ".corrupt") {
		t.Error("corrupt file should be kept aside")
	}
}

// The board and the queue are separate processes that both rewrite the state file: an update one
// makes between another's read and write must survive.
func TestUpdateStateAcrossProcesses(t *testing.T) {
	const writers, each = 4, 50
	if name := os.Getenv("FOREMAN_TEST_STATE_WRITER"); name != "" {
		paths.StateFile = os.Getenv("FOREMAN_TEST_STATE_FILE")
		for n := range each {
			if _, err := Update(func(s *State) { s.Dispatched[fmt.Sprintf("%s-%d", name, n)] = Dispatched{Dir: "/w"} }); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	old := paths.StateFile
	paths.StateFile = filepath.Join(t.TempDir(), "state.json")
	t.Cleanup(func() { paths.StateFile = old })

	var cmds []*exec.Cmd
	for n := range writers {
		cmd := exec.Command(os.Args[0], "-test.run=^TestUpdateStateAcrossProcesses$")
		cmd.Env = append(os.Environ(), fmt.Sprintf("FOREMAN_TEST_STATE_WRITER=W%d", n), "FOREMAN_TEST_STATE_FILE="+paths.StateFile)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(Load().Dispatched); got != writers*each {
		t.Errorf("%d of %d updates survived", got, writers*each)
	}
}

func TestEvidenceDir(t *testing.T) {
	if got := filepath.Base(EvidenceDir("Fleet-API#412")); got != "fleet-api-412" {
		t.Errorf("evidenceDir = %q", got)
	}
}

func TestSessionLabel(t *testing.T) {
	for key, want := range map[[2]string]string{
		{"FLD-1671", "My van, always late"}:                 "fld-1671-my-van-always",
		{"FLD-9", ""}:                                       "fld-9",
		{"reports-app#1185", "Anything"}:                    "review-reports-app-1185",
		{"fix:reports-app#1260", "Address review comments"}: "fix-reports-app-1260-address-review-comments",
	} {
		if got := SessionLabel(key[0], key[1]); got != want {
			t.Errorf("sessionLabel(%q, %q) = %q, want %q", key[0], key[1], got, want)
		}
	}
}

// No test writes my state file: each runs against one of its own unless it names another.
func TestMain(m *testing.M) {
	// The writers TestUpdateStateAcrossProcesses starts name theirs.
	if os.Getenv("FOREMAN_TEST_STATE_WRITER") == "" {
		dir, err := os.MkdirTemp("", "foreman-test-*")
		if err != nil {
			panic(err)
		}
		paths.StateFile = filepath.Join(dir, "state.json")
		// Nor shows a notification on this Mac, unless it puts its own in notify's place.
		platform.Notify = func(string, string, string) error { return nil }
		code := m.Run()
		_ = os.RemoveAll(dir)
		os.Exit(code)
	}
	os.Exit(m.Run())
}
