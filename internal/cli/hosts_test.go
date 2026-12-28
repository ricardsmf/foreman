package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"foreman/internal/cleanup"
	"foreman/internal/config"
	"foreman/internal/git"
	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/rex/rextest"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// fakeHost puts the agent host label in the config, with owner's repos, and makes f answer for it as
// a host with this build of foreman would: its foreman host commands run in this process, on this
// machine's paths but with evidence of its own. A host that is down answers nothing.
func fakeHost(t *testing.T, f *rextest.Fake, label, owner string, down *bool) {
	t.Helper()
	old := config.Hosts
	config.Hosts = []config.Host{{Label: label, Owners: []string{owner}}}
	t.Cleanup(func() { config.Hosts = old; rextest.ForgetHostListings() })
	hostEvidence := filepath.Join(t.TempDir(), "host-evidence")
	oldBins := place.HostBinaries
	place.HostBinaries = t.TempDir()
	t.Cleanup(func() { place.HostBinaries = oldBins })
	bin := place.HostBinary("Linux", "aarch64")
	if err := os.WriteFile(bin, []byte("foreman for linux/arm64"), 0o755); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	f.Run = func(host string, argv []string) (string, error) {
		switch {
		case host != label || (down != nil && *down):
			return "", errors.New(host + ": no server")
		case argv[0] == "sh":
			return "Linux aarch64 " + place.FileSum(bin) + "\n", nil
		case argv[0] == place.HostForemanBin:
			mu.Lock()
			defer mu.Unlock()
			here := paths.EvidenceRoot
			paths.EvidenceRoot = hostEvidence
			defer func() { paths.EvidenceRoot = here }()
			var out strings.Builder
			err := RunHost(argv[2:], &out)
			return out.String(), err
		}
		return "", nil
	}
}

// hostRepo is a repo under root, named tool, whose origin is owner's.
func hostRepo(t *testing.T, root, owner string) string {
	t.Helper()
	origin, repo := filepath.Join(root, owner, "tool.git"), filepath.Join(root, "tool")
	testkit.Git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	testkit.Git(t, root, "init", "-q", "-b", "main", repo)
	testkit.Git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	testkit.Git(t, repo, "remote", "add", "origin", origin)
	testkit.Git(t, repo, "push", "-q", "origin", "main")
	return repo
}

func hostSetup(t *testing.T, down *bool) (*rextest.Fake, string) {
	t.Helper()
	f := rextest.Use(t)
	testkit.TempState(t)
	root := t.TempDir()
	oldRoots := paths.RepoRoots
	paths.RepoRoots = []string{root}
	t.Cleanup(func() { paths.RepoRoots = oldRoots })
	fakeHost(t, f, "vps", "me", down)
	return f, hostRepo(t, root, "me")
}

// A task in a repo whose owner config.json gives a host runs there: its worktree is made there,
// its agent starts in a session there and knows its dispatch by FOREMAN_KEY, and the dispatch
// records where it is.
func TestDispatchRunsOnTheRepoOwnersHost(t *testing.T) {
	f, repo := hostSetup(t, nil)
	if err := RunDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := state.Load().Dispatched["task:tool-1"]
	if d.Host != "vps" || d.Repo != repo || d.Branch == "" || d.HostEvidence == "" {
		t.Fatalf("recorded %+v", d)
	}
	if host, _ := rex.SplitSession(d.Session); host != "vps" {
		t.Errorf("session %q isn't on vps", d.Session)
	}
	if !slices.Contains(f.Calls, "new task-tool-1-add-a-flag on vps in "+d.Dir) {
		t.Errorf("calls %q", f.Calls)
	}
	if branch, _ := git.WorktreeHead(d.Dir); branch != d.Branch {
		t.Errorf("worktree %s on %q, recorded %q", d.Dir, branch, d.Branch)
	}
	cmd := strings.Join(f.Cmds["task-tool-1-add-a-flag"], " ")
	for _, want := range []string{"FOREMAN_KEY=task:tool-1", "claude ", "--add-dir", filepath.Join(d.HostEvidence, "prompt.md")} {
		if !strings.Contains(cmd, want) {
			t.Errorf("agent command %q lacks %q", cmd, want)
		}
	}
	prompt, err := os.ReadFile(filepath.Join(d.HostEvidence, "prompt.md"))
	if err != nil || !strings.Contains(string(prompt), d.Dir) || !strings.Contains(string(prompt), "Add a flag") {
		t.Errorf("prompt on the host: %v\n%s", err, prompt)
	}

	// --host here keeps it on this machine; a host config.json doesn't name is an error.
	if err := RunDispatch([]string{"--repo", "tool", "--host", "here", "--agent", "claude", "--", "Another"}); err != nil {
		t.Fatal(err)
	}
	if d := state.Load().Dispatched["task:tool-2"]; d.Host != "" || !strings.HasPrefix(d.Session, "session:") {
		t.Errorf("--host here recorded %+v", d)
	}
	if err := RunDispatch([]string{"--repo", "tool", "--host", "nas", "--", "x"}); err == nil || !strings.Contains(err.Error(), "no host") {
		t.Errorf("--host nas: %v", err)
	}
}

// A host that doesn't answer leaves a new dispatch on this machine, saying so, unless it was asked
// for by name.
func TestDispatchFallsBackWhenTheHostIsDown(t *testing.T) {
	down := true
	_, _ = hostSetup(t, &down)
	if err := RunDispatch([]string{"--repo", "tool", "--host", "vps", "--agent", "claude", "--", "Named"}); err == nil {
		t.Error("dispatched to vps, which is down")
	}
	if err := RunDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "By its owner"}); err != nil {
		t.Fatal(err)
	}
	for key, d := range state.Load().Dispatched {
		if d.Host != "" {
			t.Errorf("%s recorded on %s", key, d.Host)
		}
	}
	// The dispatch that fell back is the one that was tried there: it keeps its number.
	if _, ok := state.Load().Dispatched["task:tool-2"]; !ok || len(state.Load().Dispatched) != 1 {
		t.Errorf("dispatched %v, want task:tool-2 alone", state.Load().Dispatched)
	}
}

// The agent's commits on the host come back to the repo here, where the queue links its PR.
func TestHostWorkComesBack(t *testing.T) {
	_, repo := hostSetup(t, nil)
	if err := RunDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := state.Load().Dispatched["task:tool-1"]
	testkit.Git(t, d.Dir, "commit", "-q", "--allow-empty", "-m", "the flag")
	head := strings.TrimSpace(testkit.Git(t, d.Dir, "rev-parse", "HEAD"))
	ref, got, err := place.FetchHostWork("task:tool-1", d)
	if err != nil || got != head {
		t.Fatalf("fetched %q, %v; want %s", got, err, head)
	}
	if at := strings.TrimSpace(testkit.Git(t, repo, "rev-parse", ref)); at != head || place.HostWorkHead(repo, "task:tool-1") != head {
		t.Errorf("%s is at %s, want %s", ref, at, head)
	}
	pr := github.Pr{Key: "tool#3", Mine: true, Branch: d.Branch, Checkout: repo, Head: head}
	if stage, on := queue.StageOf("task:tool-1", d, nil, []github.Pr{pr}); stage != queue.InReview || on.Key != "tool#3" {
		t.Errorf("%s, in %v", stage, on)
	}
	keepPrs([]github.Pr{pr}, io.Discard)
	if got := state.Load().Dispatched["task:tool-1"].Pr; got != pr.Key {
		t.Errorf("its PR is recorded as %q", got)
	}
	it, err := findItem(queue.Items(state.Load(), nil, []github.Pr{pr}), "task:tool-1")
	if err != nil {
		t.Fatal(err)
	}
	if what := queue.ItemLabel(it); it.Host != "vps" || !strings.Contains(what, "vps") || it.InPr != "tool#3" {
		t.Errorf("row %q on %q, in %q", what, it.Host, it.InPr)
	}
}

// Cleanup leaves a dispatch on a host alone, though its worktree isn't on this machine; named, it is
// removed there, after its work is fetched here.
func TestCleanupOfAHostDispatch(t *testing.T) {
	f, repo := hostSetup(t, nil)
	if err := RunDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := state.Load().Dispatched["task:tool-1"]
	moved := d.Dir + "-elsewhere"
	if err := os.Rename(d.Dir, moved); err != nil {
		t.Fatal(err)
	}
	cleanup.Candidates(t.Context(), nil, state.Load(), nil)
	if _, ok := state.Load().Dispatched["task:tool-1"]; !ok {
		t.Fatal("cleanup forgot a dispatch whose worktree is on a host")
	}
	if err := os.Rename(moved, d.Dir); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := RunCleanup([]string{"task:tool-1"}, &out); err != nil {
		t.Fatal(err)
	}
	if paths.Exists(d.Dir) || place.HostWorkHead(repo, "task:tool-1") == "" {
		t.Errorf("worktree there: %t, work fetched: %q", paths.Exists(d.Dir), place.HostWorkHead(repo, "task:tool-1"))
	}
	if _, ok := state.Load().Dispatched["task:tool-1"]; ok {
		t.Error("still dispatched")
	}
	if !slices.Contains(f.Calls, "kill "+d.Session) {
		t.Errorf("calls %q", f.Calls)
	}
}

// An agent on a host records its oracles by FOREMAN_KEY.
func TestOracleTakesFOREMANKEY(t *testing.T) {
	testkit.TempState(t)
	t.Setenv("FOREMAN_KEY", "task:tool-1")
	var out strings.Builder
	if err := RunOracle([]string{"a check", "green"}, &out); err != nil {
		t.Fatal(err)
	}
	if !paths.Exists(filepath.Join(state.EvidenceDir("task:tool-1"), "oracles.jsonl")) {
		t.Error("no oracle recorded for task:tool-1")
	}
}

// Resumed by Rex, an agent on a host has no FOREMAN_KEY: its worktree, from any directory in it, says which
// dispatch it is, and git doesn't show the note.
func TestOracleTakesTheWorktreesKey(t *testing.T) {
	hostSetup(t, nil)
	t.Setenv("FOREMAN_KEY", "")
	t.Setenv("REX_BLOCK", "")
	if err := RunDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	dir := state.Load().Dispatched["task:tool-1"].Dir
	// foreman on the host keeps no state.
	if _, err := state.Update(func(s *state.State) { delete(s.Dispatched, "task:tool-1") }); err != nil {
		t.Fatal(err)
	}
	if out, err := shell.Run(dir, "git", "status", "--porcelain"); err != nil || out != "" {
		t.Errorf("git status: %q, %v", out, err)
	}
	below := filepath.Join(dir, "below")
	if err := os.Mkdir(below, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(below)
	if key, err := oracleKey(""); err != nil || key != "task:tool-1" {
		t.Errorf("key %q, %v", key, err)
	}
	t.Chdir(t.TempDir())
	if key, err := oracleKey(""); err == nil {
		t.Errorf("outside the worktree: key %q", key)
	}
}

// Each host an agent is on is listed, at most every rex.HostListEvery. A host nothing runs on is
// asked nothing.
func TestHostsSessions(t *testing.T) {
	f, _ := hostSetup(t, nil)
	f.Open = []rex.Session{{ID: "s1", Label: "here"}, {ID: "vps/s2", Label: "there"}}
	if got := rex.ListHosts(0); len(got) != 0 || len(f.HostLists) != 0 {
		t.Fatalf("with no dispatch on it, vps was asked %d times and listed %v", len(f.HostLists), got)
	}
	if _, err := state.Update(func(s *state.State) { s.Dispatched["task:tool-1"] = state.Dispatched{Host: "vps", Session: "vps/s2"} }); err != nil {
		t.Fatal(err)
	}
	if got := rex.HostsSessions(); len(got) != 1 || got[0].ID != "vps/s2" {
		t.Fatalf("host sessions %v", got)
	}
	f.Open = append(f.Open, rex.Session{ID: "vps/s3", Label: "new"})
	if got := rex.HostsSessions(); len(got) != 1 {
		t.Errorf("listed again within %s: %v", rex.HostListEvery, got)
	}
	if got := rex.ListHosts(0); len(got) != 2 {
		t.Errorf("a fresh listing has %v", got)
	}
}

// The queue reads a host agent's evidence through the agent's own session while it is open, and
// once more after it closes; after that it stops asking, so the host's foreman-host session,
// which only a call with no agent session to run in opens, closes.
func TestSyncHostsAsksOnlyWhileAnAgentCanWrite(t *testing.T) {
	f, _ := hostSetup(t, nil)
	if err := RunDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := state.Load().Dispatched["task:tool-1"]
	_, id := rex.SplitSession(d.Session)
	sync := func() []string {
		rextest.ForgetHostListings()
		place.HostSyncs.Lock()
		clear(place.HostSyncs.Last)
		place.HostSyncs.Unlock()
		f.Mu.Lock()
		f.Calls = nil
		f.Mu.Unlock()
		place.SyncHosts(state.Load())
		f.Mu.Lock()
		defer f.Mu.Unlock()
		var runs []string
		for _, c := range f.Calls {
			if strings.HasPrefix(c, "run ") {
				runs = append(runs, c)
			}
		}
		return runs
	}
	files := place.HostForemanBin + " host files task:tool-1"
	f.Open = []rex.Session{{ID: d.Session, Label: "task-tool-1-add-a-flag"}}
	for range 2 {
		if got := sync(); !slices.Equal(got, []string{"run vps in " + id + " " + files}) {
			t.Fatalf("open agent: ran %q, want its files read in its session", got)
		}
	}
	f.Open = nil
	if got := sync(); !slices.Equal(got, []string{"run vps " + files}) {
		t.Fatalf("just closed: ran %q, want one last read", got)
	}
	if got := sync(); len(got) != 0 {
		t.Fatalf("closed and read: ran %q, want nothing", got)
	}
	f.Open = []rex.Session{{ID: d.Session, Label: "task-tool-1-add-a-flag"}}
	if got := sync(); !slices.Equal(got, []string{"run vps in " + id + " " + files}) {
		t.Fatalf("resumed: ran %q", got)
	}
	f.Open = nil
	if got := sync(); len(got) != 1 {
		t.Fatalf("closed again: ran %q, want one last read", got)
	}
}

// Each foreman command is a process of its own, so one started while a host is down has never listed
// it: the agents there are unreachable, not closed, and nothing takes them for done.
func TestAgentOnAHostThatDoesNotAnswer(t *testing.T) {
	f, _ := hostSetup(t, nil)
	if _, err := state.Update(func(s *state.State) {
		s.Dispatched["task:tool-1"] = state.Dispatched{Host: "vps", Session: "vps/s1", Dir: "/there/tool-task-1"}
	}); err != nil {
		t.Fatal(err)
	}
	f.HostDown = true
	rextest.ForgetHostListings()
	_, it, err := lookup("task:tool-1")
	if err != nil || it.Agent != queue.Unreachable || it.Group == queue.Closed {
		t.Fatalf("state %q under %s, %v", it.Agent, GroupNames[it.Group], err)
	}
	says := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "vps doesn't answer") {
			t.Errorf("%s: %v", what, err)
		}
	}
	var out strings.Builder
	says("reply", RunReply([]string{"task:tool-1", "go on"}, nil, &out))
	says("resume", RunResume([]string{"task:tool-1"}, &out))
	says("close --drop", RunClose([]string{"--drop", "task:tool-1"}, &out))
	if state.Load().Dispatched["task:tool-1"].Hidden {
		t.Error("dropped from the queue")
	}
	look := func() (queue.Item, error) { return it, nil }
	var stopped ExitError
	if _, err := waitIdle(look, time.Minute, 0, time.Second, func(time.Duration) {}); !errors.As(err, &stopped) || stopped.Code != waitTimeout {
		t.Errorf("wait: %v, want the timeout's exit code", err)
	}
}
