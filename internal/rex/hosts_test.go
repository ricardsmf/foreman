package rex

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHostSessions(t *testing.T) {
	for _, c := range []struct{ host, id, want string }{{"", "s1", "s1"}, {"vps", "s1", "vps/s1"}, {"vps", "", ""}} {
		got := HostSession(c.host, c.id)
		if got != c.want {
			t.Errorf("hostSession(%q, %q) = %q", c.host, c.id, got)
		}
		if h, id := SplitSession(got); got != "" && (h != c.host || id != c.id) {
			t.Errorf("splitSession(%q) = %q, %q", got, h, id)
		}
	}
}

// Rex calls about a session on a host go to that host's server.
func TestRexCallsGoToTheSessionsHost(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	bin := fakeRexBin(t, `for a in "$@"; do printf '[%s]' "$a"; done >>"$REX_CALLS"; echo >>"$REX_CALLS"`)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("REX_CALLS", log)
	c := rexCLI{}
	_ = c.Submit("vps/s1", "b1", "hi")
	_ = c.Press("s2", "b2", "Enter")
	_ = c.Kill("vps/s1")
	got, _ := os.ReadFile(log)
	want := "[-S][vps][send][--submit][-s][s1][-b][b1][--][hi]\n[send-key][-s][s2][-b][b2][Enter]\n[-S][vps][kill][s1]\n"
	if string(got) != want {
		t.Errorf("rex ran as\n%s\nwant\n%s", got, want)
	}
}
