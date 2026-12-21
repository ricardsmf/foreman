package eventlog

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"foreman/internal/paths"
	"foreman/internal/testkit"
)

// foreman's commands and the queue append from separate processes: no line is torn.
func TestEventsAppendWholeAcrossProcesses(t *testing.T) {
	const writers, each = 4, 25
	if name := os.Getenv("FOREMAN_TEST_EVENT_WRITER"); name != "" {
		paths.StateFile, paths.EvidenceRoot = os.Getenv("FOREMAN_TEST_STATE_FILE"), os.Getenv("FOREMAN_TEST_EVIDENCE")
		long := strings.Repeat(name, 64*1024/len(name))
		for n := range each {
			if err := Append("FLD-1", Entry{By: ByAgent, Kind: KindReply, Text: fmt.Sprint(n, long)}); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	testkit.TempState(t)
	testkit.MarkDispatched(t, "FLD-1", t.TempDir())
	var cmds []*exec.Cmd
	for n := range writers {
		cmd := exec.Command(os.Args[0], "-test.run=^TestEventsAppendWholeAcrossProcesses$")
		cmd.Env = append(os.Environ(), fmt.Sprintf("FOREMAN_TEST_EVENT_WRITER=W%d", n), "FOREMAN_TEST_STATE_FILE="+paths.StateFile, "FOREMAN_TEST_EVIDENCE="+paths.EvidenceRoot)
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
	if got := len(testkit.EventsOf(testkit.LoggedEvents(t), "reply")); got != writers*each {
		t.Errorf("%d of %d lines logged", got, writers*each)
	}
}
