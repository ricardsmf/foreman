package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
)

// prompted is a Rex where FLD-1's agent, in block:1, reports record, beside an older pane that isn't
// the agent's; and the token of what block:1 shows. Its session is closed when record has no state.
func prompted(t *testing.T, record rex.Record) (*rextest.Fake, string) {
	t.Helper()
	// These tests may themselves run in a dispatched agent.
	t.Setenv("FOREMAN_KEY", "")
	t.Setenv("REX_BLOCK", "")
	var open []rex.Session
	if record.State != "" {
		open = append(open, rex.Session{ID: "s1", Label: "fld-1-x", Panes: []rex.Pane{
			rextest.Pane("block:1", true, record),
			rextest.Pane("block:0", true, rex.Record{State: "blocked"}),
		}})
	}
	f := rextest.Use(t, open...)
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"], s.Panes["s1"] = state.Dispatched{Dir: "/w", Session: "s1"}, "block:1"
	}); err != nil {
		t.Fatal(err)
	}
	return f, queue.SeenToken(record.State, "screen of block:1")
}

func pressed(f *rextest.Fake) []string {
	var out []string
	for _, c := range f.Calls {
		if strings.HasPrefix(c, "press ") || strings.HasPrefix(c, "submit ") {
			out = append(out, c)
		}
	}
	return out
}

// yes is enter and no is escape, once, in the agent's own pane; a blocked agent that names nothing
// is on a permission prompt.
func TestAnswerPressesInTheAgentsPane(t *testing.T) {
	for _, tc := range []struct{ kind, answer, key string }{
		{"permission", "yes", "enter"},
		{"permission", "no", "escape"},
		{"", "yes", "enter"},
	} {
		f, seen := prompted(t, rex.Record{State: "blocked", Kind: tc.kind})
		var out strings.Builder
		if err := RunAnswer([]string{"--seen", seen, "fld-1", tc.answer}, &out); err != nil {
			t.Errorf("%q %s: %v", tc.kind, tc.answer, err)
		}
		if want := []string{"capture s1 block:1", "press s1 block:1 " + tc.key}; !slices.Equal(f.Calls, want) {
			t.Errorf("%q %s: calls %v; want %v", tc.kind, tc.answer, f.Calls, want)
		}
		if want := "✓ Pressed " + tc.key + " (" + tc.answer + ") in FLD-1's pane, block:1 in s1\n"; out.String() != want {
			t.Errorf("printed %q; want %q", out.String(), want)
		}
	}
}

// An agent on a host is answered in its session there, HOST/ID.
func TestAnswerOnAHost(t *testing.T) {
	f, _ := hostSetup(t, nil)
	t.Setenv("FOREMAN_KEY", "")
	t.Setenv("REX_BLOCK", "")
	f.Open = []rex.Session{{ID: "vps/s2", Label: "there", Panes: []rex.Pane{rextest.Pane("block:2", true, rex.Record{State: "blocked", Kind: "permission"})}}}
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["task:tool-1"], s.Panes["vps/s2"] = state.Dispatched{Host: "vps", Session: "vps/s2"}, "block:2"
	}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := RunAnswer([]string{"--seen", queue.SeenToken("blocked", "screen of block:2"), "task:tool-1", "no"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := []string{"press vps/s2 block:2 escape"}; !slices.Equal(pressed(f), want) {
		t.Errorf("pressed %v; want %v", pressed(f), want)
	}
	if !strings.Contains(out.String(), "block:2 in vps/s2") {
		t.Errorf("printed %q", out.String())
	}
}

func TestAnswerPressesNothing(t *testing.T) {
	blocked := rex.Record{State: "blocked", Kind: "permission"}
	for _, tc := range []struct {
		name   string
		record rex.Record
		argv   []string // SEEN stands for the token of what the pane shows
		err    string
		usage  bool
	}{
		{"changed pane", blocked, []string{"--seen", queue.SeenToken("blocked", "another prompt"), "FLD-1", "yes"}, "nothing pressed: its pane changed", false},
		{"changed state", blocked, []string{"--seen", queue.SeenToken("idle", "screen of block:1"), "FLD-1", "yes"}, "nothing pressed: it was idle and is blocked now", false},
		{"no --seen", blocked, []string{"FLD-1", "yes"}, "needs --seen", true},
		{"empty --seen", blocked, []string{"--seen", "", "FLD-1", "yes"}, "needs --seen", true},
		{"no answer", blocked, []string{"--seen", "SEEN", "FLD-1"}, "answer takes 2 argument(s), got 1", true},
		{"bad answer", blocked, []string{"--seen", "SEEN", "FLD-1", "y"}, `yes or no, not "y"`, true},
		{"unknown key", blocked, []string{"--seen", "SEEN", "FLD-2", "yes"}, "no dispatched agent", false},
		{"working", rex.Record{State: "working"}, []string{"--seen", "SEEN", "FLD-1", "yes"}, "is working", false},
		{"idle", rex.Record{State: "idle"}, []string{"--seen", "SEEN", "FLD-1", "yes"}, "isn't waiting on a prompt (idle)", false},
		{"failed", rex.Record{State: "error"}, []string{"--seen", "SEEN", "FLD-1", "yes"}, "isn't waiting on a prompt (error)", false},
		{"closed", rex.Record{}, []string{"--seen", "SEEN", "FLD-1", "yes"}, "session is closed", false},
		{"question", rex.Record{State: "blocked", Kind: "question"}, []string{"--seen", "SEEN", "FLD-1", "yes"}, "asks a question", false},
		{"auth", rex.Record{State: "blocked", Kind: "auth"}, []string{"--seen", "SEEN", "FLD-1", "no"}, "needs a sign-in", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, seen := prompted(t, tc.record)
			argv := slices.Clone(tc.argv)
			for n := range argv {
				if argv[n] == "SEEN" {
					argv[n] = seen
				}
			}
			var out strings.Builder
			err := RunAnswer(argv, &out)
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("got %v; want %q", err, tc.err)
			}
			if strings.Contains(err.Error(), "usage: foreman") != tc.usage || strings.Contains(err.Error(), "not sent") {
				t.Errorf("message: %v", err)
			}
			if got := pressed(f); len(got) != 0 || out.String() != "" {
				t.Errorf("pressed %v, printed %q", got, out.String())
			}
		})
	}
}

// A dispatched agent answers no prompt, its own or another's; a shell in its worktree may.
func TestAnswerRefusesADispatchedAgent(t *testing.T) {
	blocked := rex.Record{State: "blocked"}
	for _, tc := range []struct{ name, key, block, asker string }{
		{"on a host", "task:tool-1", "", "task:tool-1"},
		{"its own pane", "", "block:1", "FLD-1"},
		{"another's pane", "", "block:7", "FLD-7"},
	} {
		f, seen := prompted(t, blocked)
		if _, err := state.Update(func(s *state.State) {
			s.Dispatched["FLD-7"], s.Panes["s7"] = state.Dispatched{Dir: "/w7", Session: "s7"}, "block:7"
		}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FOREMAN_KEY", tc.key)
		t.Setenv("REX_BLOCK", tc.block)
		var out strings.Builder
		err := RunAnswer([]string{"--seen", seen, "FLD-1", "yes"}, &out)
		if err == nil || !strings.Contains(err.Error(), "nothing pressed: this runs in the dispatched agent "+tc.asker) || len(f.Calls) != 0 || out.String() != "" {
			t.Errorf("%s: %v, calls %v, printed %q", tc.name, err, f.Calls, out.String())
		}
	}

	f, seen := prompted(t, blocked)
	dir := t.TempDir()
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["FLD-1"] = state.Dispatched{Dir: dir, Session: "s1"}
	}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("REX_BLOCK", "block:0")
	var out strings.Builder
	if err := RunAnswer([]string{"--seen", seen, "FLD-1", "yes"}, &out); err != nil || len(pressed(f)) != 1 {
		t.Errorf("from a shell in the worktree: %v, pressed %v", err, pressed(f))
	}
}

// failingPress is a Rex whose key presses fail after they are noted.
type failingPress struct{ *rextest.Fake }

func (f failingPress) Press(s, block, key string) error {
	_ = f.Fake.Press(s, block, key)
	return errors.New("no server")
}

// A press that failed may have gone through, so it isn't tried again.
func TestAnswerNeverRetries(t *testing.T) {
	f, seen := prompted(t, rex.Record{State: "blocked"})
	rex.Client = failingPress{f}
	var out strings.Builder
	err := RunAnswer([]string{"--seen", seen, "FLD-1", "yes"}, &out)
	if err == nil || !strings.Contains(err.Error(), "isn't tried again") || len(pressed(f)) != 1 || out.String() != "" {
		t.Errorf("%v, pressed %v, printed %q", err, pressed(f), out.String())
	}
}

// What reply prints of a changed pane stays its own: answer words the same refusal for a key.
func TestReplysRefusalIsUnchanged(t *testing.T) {
	f, _ := prompted(t, rex.Record{State: "blocked"})
	seen, now := queue.SeenToken("blocked", "another prompt"), queue.SeenToken("blocked", "screen of block:1")
	err := RunReply([]string{"--seen", seen, "FLD-1", "hello"}, strings.NewReader(""), &strings.Builder{})
	want := "not sent: its pane changed since you read it (seen " + seen + ", now " + now + "), so what you answer may be gone. Run foreman screen FLD-1 again and reply to what it shows now"
	if err == nil || err.Error() != want || len(pressed(f)) != 0 {
		t.Errorf("got %v, pressed %v; want %s", err, pressed(f), want)
	}
}
