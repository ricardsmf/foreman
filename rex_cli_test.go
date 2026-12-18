package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// fakeRexBin is a directory with a `rex` that runs the script, for a pane's REX_BIN_DIR.
func fakeRexBin(t *testing.T, script string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "Rex Server")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A session's command finds the session it runs in as REX_SESSION, and its arguments as given.
func TestInSessionSetsRexSession(t *testing.T) {
	bin := fakeRexBin(t, `[ "$3" = whoami ] || exit 1
cat <<'EOF'
{
  "principal": {"kind": "peer"},
  "session_id": "session:01a23bae-df77-7747-8a7f-c3cd037de80c",
  "window_id": "window:01a23bae-dfa5-7868-bf31-1dcb7b8dd839",
  "block_id": "block:01a23bae-df78-71f0-ba5a-4b92e600708b"
}
EOF`)
	argv := inSession([]string{"/bin/sh", "-c", `printf '%s|%s|%s' "$REX_SESSION" "$0" "$1"`, "a b", "it's"})
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = []string{"REX_BIN_DIR=" + bin, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if want := "session:01a23bae-df77-7747-8a7f-c3cd037de80c|a b|it's"; err != nil || string(out) != want {
		t.Errorf("got %q (%v); want %q", out, err, want)
	}
}

// A Rex that doesn't answer leaves the command to run without it.
func TestInSessionRunsWithoutRex(t *testing.T) {
	for name, bin := range map[string]string{"fails": fakeRexBin(t, "exit 1"), "says nothing": fakeRexBin(t, "echo '{}'")} {
		argv := inSession([]string{"/bin/sh", "-c", `printf '%s' "${REX_SESSION-unset}"`})
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = []string{"REX_BIN_DIR=" + bin, "PATH=/usr/bin:/bin"}
		if out, err := cmd.Output(); err != nil || string(out) != "unset" {
			t.Errorf("rex %s: got %q (%v); want the command run with no REX_SESSION", name, out, err)
		}
	}
	if got := inSession(nil); len(got) != 0 {
		t.Errorf("no command: got %q; want none, for the session's shell", got)
	}
}

// A reply reaches the agent's pane as one piece of input: Rex pastes it and presses enter, so
// nothing lands between them and a long reply isn't left sitting in the agent's editor.
func TestReplyIsSubmittedInOneInput(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	bin := fakeRexBin(t, `for a in "$@"; do printf '[%s]' "$a"; done >>"$REX_CALLS"; echo >>"$REX_CALLS"`)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("REX_CALLS", log)
	old := rex
	rex = rexCLI{}
	t.Cleanup(func() { rex = old })
	if err := sendToAgent("s1", "b1", "-n\nsecond line"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	if want := "[send][--submit][-s][s1][-b][b1][--][-n\nsecond line]\n"; string(got) != want {
		t.Errorf("rex ran as\n%s\nwant\n%s", got, want)
	}
}
