package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHost puts the agent host label in the config, with owner's repos, and makes f answer for it as
// a host with this build of foreman would: its foreman host commands run in this process, on this
// machine's paths but with evidence of its own. A host that is down answers nothing.
func fakeHost(t *testing.T, f *fakeRex, label, owner string, down *bool) {
	t.Helper()
	old := agentHosts
	agentHosts = []agentHost{{Label: label, Owners: []string{owner}}}
	t.Cleanup(func() { agentHosts = old; forgetHostListings() })
	hostEvidence := filepath.Join(t.TempDir(), "host-evidence")
	oldBins := hostBinaries
	hostBinaries = t.TempDir()
	t.Cleanup(func() { hostBinaries = oldBins })
	bin := hostBinary("Linux", "aarch64")
	if err := os.WriteFile(bin, []byte("foreman for linux/arm64"), 0o755); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	f.run = func(host string, argv []string) (string, error) {
		switch {
		case host != label || (down != nil && *down):
			return "", errors.New(host + ": no server")
		case argv[0] == "sh":
			return "Linux aarch64 " + fileSum(bin) + "\n", nil
		case argv[0] == hostForemanBin:
			mu.Lock()
			defer mu.Unlock()
			here := evidenceRoot
			evidenceRoot = hostEvidence
			defer func() { evidenceRoot = here }()
			var out strings.Builder
			err := runHostCmd(argv[2:], &out)
			return out.String(), err
		}
		return "", nil
	}
}

// hostRepo is a repo under root, named tool, whose origin is owner's.
func hostRepo(t *testing.T, root, owner string) string {
	t.Helper()
	origin, repo := filepath.Join(root, owner, "tool.git"), filepath.Join(root, "tool")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	git(t, root, "init", "-q", "-b", "main", repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, repo, "remote", "add", "origin", origin)
	git(t, repo, "push", "-q", "origin", "main")
	return repo
}

func hostSetup(t *testing.T, down *bool) (*fakeRex, string) {
	t.Helper()
	f := useFakeRex(t)
	tempState(t)
	root := t.TempDir()
	oldRoots := repoRoots
	repoRoots = []string{root}
	t.Cleanup(func() { repoRoots = oldRoots })
	fakeHost(t, f, "vps", "me", down)
	return f, hostRepo(t, root, "me")
}

// A task in a repo whose owner config.json gives a host runs there: its worktree is made there,
// its agent starts in a session there and knows its dispatch by FOREMAN_KEY, and the dispatch
// records where it is.
func TestDispatchRunsOnTheRepoOwnersHost(t *testing.T) {
	f, repo := hostSetup(t, nil)
	if err := runDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := loadState().Dispatched["task:tool-1"]
	if d.Host != "vps" || d.Repo != repo || d.Branch == "" || d.HostEvidence == "" {
		t.Fatalf("recorded %+v", d)
	}
	if host, _ := splitSession(d.Session); host != "vps" {
		t.Errorf("session %q isn't on vps", d.Session)
	}
	if !slices.Contains(f.calls, "new task-tool-1-add-a-flag on vps in "+d.Dir) {
		t.Errorf("calls %q", f.calls)
	}
	if branch, _ := worktreeHead(d.Dir); branch != d.Branch {
		t.Errorf("worktree %s on %q, recorded %q", d.Dir, branch, d.Branch)
	}
	cmd := strings.Join(f.cmds["task-tool-1-add-a-flag"], " ")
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
	if err := runDispatch([]string{"--repo", "tool", "--host", "here", "--agent", "claude", "--", "Another"}); err != nil {
		t.Fatal(err)
	}
	if d := loadState().Dispatched["task:tool-2"]; d.Host != "" || !strings.HasPrefix(d.Session, "session:") {
		t.Errorf("--host here recorded %+v", d)
	}
	if err := runDispatch([]string{"--repo", "tool", "--host", "nas", "--", "x"}); err == nil || !strings.Contains(err.Error(), "no host") {
		t.Errorf("--host nas: %v", err)
	}
}

// A host that doesn't answer leaves a new dispatch on this machine, saying so, unless it was asked
// for by name.
func TestDispatchFallsBackWhenTheHostIsDown(t *testing.T) {
	down := true
	_, _ = hostSetup(t, &down)
	if err := runDispatch([]string{"--repo", "tool", "--host", "vps", "--agent", "claude", "--", "Named"}); err == nil {
		t.Error("dispatched to vps, which is down")
	}
	if err := runDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "By its owner"}); err != nil {
		t.Fatal(err)
	}
	for key, d := range loadState().Dispatched {
		if d.Host != "" {
			t.Errorf("%s recorded on %s", key, d.Host)
		}
	}
	// The dispatch that fell back is the one that was tried there: it keeps its number.
	if _, ok := loadState().Dispatched["task:tool-2"]; !ok || len(loadState().Dispatched) != 1 {
		t.Errorf("dispatched %v, want task:tool-2 alone", loadState().Dispatched)
	}
}

// What the queue and the commands do differently for an agent on a host, they ask of its place.
func TestPlaceOfADispatch(t *testing.T) {
	tempState(t)
	dir := t.TempDir()
	local, away := Dispatched{Dir: dir}, Dispatched{Host: "vps", Dir: "/home/u/tool-task-1", Repo: "/r/tool", Branch: "rf/x", HostEvidence: "/home/u/evidence/task-tool-1"}
	if at := placeOf(local); at.label() != "" || at.settle() != waitSettle {
		t.Errorf("a dispatch with no host is at %q", at.label())
	}
	if at := placeOf(away); at.label() != "vps" || at.settle() != hostWaitSettle {
		t.Errorf("a dispatch on vps is at %q", at.label())
	}
	// Here, a file is where the agent reads it already, and a worktree that is gone resumes nothing.
	if got, err := placeOf(local).hand(local, "/e/threads.md"); err != nil || got != "/e/threads.md" {
		t.Errorf("handed %q, %v", got, err)
	}
	if _, err := placeOf(Dispatched{Dir: filepath.Join(dir, "gone")}).resume("FLD-1", Dispatched{Dir: filepath.Join(dir, "gone")}, agentClaude, ""); err == nil {
		t.Error("resumed in a directory that is gone")
	}
	if _, err := placeOf(local).diff("FLD-1", Dispatched{Dir: filepath.Join(dir, "gone")}, false); err == nil {
		t.Error("a diff of a directory that is gone")
	}
	// On a host, its work is the branch it was given, in the repo here.
	if repo, branch, head := placeOf(away).work("task:tool-1", away); repo != "/r/tool" || branch != "rf/x" || head != "" {
		t.Errorf("work in %q on %q at %q", repo, branch, head)
	}
	cmd, err := placeOf(away).resume("task:tool-1", away, agentClaude, "go on")
	if got := strings.Join(cmd, " "); err != nil || !strings.Contains(got, "FOREMAN_KEY=task:tool-1") || !strings.Contains(got, "--continue") || !strings.HasSuffix(got, "-- go on") {
		t.Errorf("resumes with %q, %v", got, err)
	}
}

// The agent's commits on the host come back to the repo here, where the queue links its PR.
func TestHostWorkComesBack(t *testing.T) {
	_, repo := hostSetup(t, nil)
	if err := runDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := loadState().Dispatched["task:tool-1"]
	git(t, d.Dir, "commit", "-q", "--allow-empty", "-m", "the flag")
	head := strings.TrimSpace(git(t, d.Dir, "rev-parse", "HEAD"))
	ref, got, err := fetchHostWork("task:tool-1", d)
	if err != nil || got != head {
		t.Fatalf("fetched %q, %v; want %s", got, err, head)
	}
	if at := strings.TrimSpace(git(t, repo, "rev-parse", ref)); at != head || hostWorkHead(repo, "task:tool-1") != head {
		t.Errorf("%s is at %s, want %s", ref, at, head)
	}
	pr := Pr{Key: "tool#3", Mine: true, Branch: d.Branch, Checkout: repo, Head: head}
	if got := prHolding([]Pr{pr}, "task:tool-1", d); got != "tool#3" {
		t.Errorf("held by %q", got)
	}
	it, err := findItem(queueItems(loadState(), nil, []Pr{pr}), "task:tool-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, what := itemLabel(it); it.Host != "vps" || !strings.Contains(what, "vps") || it.InPr != "tool#3" {
		t.Errorf("row %q on %q, in %q", what, it.Host, it.InPr)
	}
}

// Cleanup leaves a dispatch on a host alone, though its worktree isn't on this machine; named, it is
// removed there, after its work is fetched here.
func TestCleanupOfAHostDispatch(t *testing.T) {
	f, repo := hostSetup(t, nil)
	if err := runDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := loadState().Dispatched["task:tool-1"]
	moved := d.Dir + "-elsewhere"
	if err := os.Rename(d.Dir, moved); err != nil {
		t.Fatal(err)
	}
	cleanupCandidates(t.Context(), nil, loadState(), nil)
	if _, ok := loadState().Dispatched["task:tool-1"]; !ok {
		t.Fatal("cleanup forgot a dispatch whose worktree is on a host")
	}
	if err := os.Rename(moved, d.Dir); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := runCleanup([]string{"task:tool-1"}, &out); err != nil {
		t.Fatal(err)
	}
	if exists(d.Dir) || hostWorkHead(repo, "task:tool-1") == "" {
		t.Errorf("worktree there: %t, work fetched: %q", exists(d.Dir), hostWorkHead(repo, "task:tool-1"))
	}
	if _, ok := loadState().Dispatched["task:tool-1"]; ok {
		t.Error("still dispatched")
	}
	if !slices.Contains(f.calls, "kill "+d.Session) {
		t.Errorf("calls %q", f.calls)
	}
}

// A host that stops answering keeps its sessions, so its agents don't read as closed, and its
// agent isn't resumed a second time.
func TestUnreachableHostKeepsItsAgents(t *testing.T) {
	tempState(t)
	t.Cleanup(forgetHostListings)
	s := []rexSession{{ID: "vps/s1", Label: "task-tool-1-x"}}
	hostListed("vps", s, nil)
	if got := hostListed("vps", nil, errors.New("timeout")); len(got) != 1 || !unreachable("vps") {
		t.Fatalf("listed %v, unreachable %t", got, unreachable("vps"))
	}
	st := State{Dispatched: map[string]Dispatched{"task:tool-1": {Host: "vps", Dir: "/home/u/tool-task-1"}}}
	if _, err := resumeAgent(st, "task:tool-1", "x", "/home/u/tool-task-1", ""); err == nil || !strings.Contains(err.Error(), "vps") {
		t.Errorf("resumed on an unreachable host: %v", err)
	}
	hostListed("vps", s, nil)
	if unreachable("vps") {
		t.Error("still unreachable after it answered")
	}
}

func TestHostSessions(t *testing.T) {
	for _, c := range []struct{ host, id, want string }{{"", "s1", "s1"}, {"vps", "s1", "vps/s1"}, {"vps", "", ""}} {
		got := hostSession(c.host, c.id)
		if got != c.want {
			t.Errorf("hostSession(%q, %q) = %q", c.host, c.id, got)
		}
		if h, id := splitSession(got); got != "" && (h != c.host || id != c.id) {
			t.Errorf("splitSession(%q) = %q, %q", got, h, id)
		}
	}
}

// An agent on a host records its oracles by FOREMAN_KEY.
func TestOracleTakesFOREMANKEY(t *testing.T) {
	tempState(t)
	t.Setenv("FOREMAN_KEY", "task:tool-1")
	var out strings.Builder
	if err := runOracle([]string{"a check", "green"}, &out); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(evidenceDir("task:tool-1"), "oracles.jsonl")) {
		t.Error("no oracle recorded for task:tool-1")
	}
}

// Rex calls about a session on a host go to that host's server.
func TestRexCallsGoToTheSessionsHost(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	bin := fakeRexBin(t, `for a in "$@"; do printf '[%s]' "$a"; done >>"$REX_CALLS"; echo >>"$REX_CALLS"`)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("REX_CALLS", log)
	c := rexCLI{}
	_ = c.submit("vps/s1", "b1", "hi")
	_ = c.press("s2", "b2", "Enter")
	_ = c.kill("vps/s1")
	got, _ := os.ReadFile(log)
	want := "[-S][vps][send][--submit][-s][s1][-b][b1][--][hi]\n[send-key][-s][s2][-b][b2][Enter]\n[-S][vps][kill][s1]\n"
	if string(got) != want {
		t.Errorf("rex ran as\n%s\nwant\n%s", got, want)
	}
}

func forgetHostListings() {
	hostListings.Lock()
	defer hostListings.Unlock()
	hostListings.sessions = map[string][]rexSession{}
	hostListings.asked = map[string]time.Time{}
	hostListings.down = map[string]time.Time{}
	hostListings.used = map[string]bool{}
}

// The board's picture of the sessions, from this machine's Rex events, has those of each host an
// agent is on added, listed at most every hostListEvery. A host nothing runs on is asked nothing.
func TestHostsSessionsJoinTheLivePicture(t *testing.T) {
	f, _ := hostSetup(t, nil)
	f.open = []rexSession{{ID: "s1", Label: "here"}, {ID: "vps/s2", Label: "there"}}
	if got := listHosts(0); len(got) != 0 || len(f.hostLists) != 0 {
		t.Fatalf("with no dispatch on it, vps was asked %d times and listed %v", len(f.hostLists), got)
	}
	if _, err := updateState(func(s *State) { s.Dispatched["task:tool-1"] = Dispatched{Host: "vps", Session: "vps/s2"} }); err != nil {
		t.Fatal(err)
	}
	if got := hostsSessions(); len(got) != 1 || got[0].ID != "vps/s2" {
		t.Fatalf("host sessions %v", got)
	}
	f.open = append(f.open, rexSession{ID: "vps/s3", Label: "new"})
	if got := hostsSessions(); len(got) != 1 {
		t.Errorf("listed again within %s: %v", hostListEvery, got)
	}
	if got := listHosts(0); len(got) != 2 {
		t.Errorf("a fresh listing has %v", got)
	}
}

// The queue reads a host agent's evidence through the agent's own session while it is open, and
// once more after it closes; after that it stops asking, so the host's foreman-host session,
// which only a call with no agent session to run in opens, closes.
func TestSyncHostsAsksOnlyWhileAnAgentCanWrite(t *testing.T) {
	f, _ := hostSetup(t, nil)
	if err := runDispatch([]string{"--repo", "tool", "--agent", "claude", "--", "Add a flag"}); err != nil {
		t.Fatal(err)
	}
	d := loadState().Dispatched["task:tool-1"]
	_, id := splitSession(d.Session)
	sync := func() []string {
		forgetHostListings()
		hostSyncs.Lock()
		clear(hostSyncs.last)
		hostSyncs.Unlock()
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		syncHosts(loadState())
		f.mu.Lock()
		defer f.mu.Unlock()
		var runs []string
		for _, c := range f.calls {
			if strings.HasPrefix(c, "run ") {
				runs = append(runs, c)
			}
		}
		return runs
	}
	files := hostForemanBin + " host files task:tool-1"
	f.open = []rexSession{{ID: d.Session, Label: "task-tool-1-add-a-flag"}}
	for range 2 {
		if got := sync(); !slices.Equal(got, []string{"run vps in " + id + " " + files}) {
			t.Fatalf("open agent: ran %q, want its files read in its session", got)
		}
	}
	f.open = nil
	if got := sync(); !slices.Equal(got, []string{"run vps " + files}) {
		t.Fatalf("just closed: ran %q, want one last read", got)
	}
	if got := sync(); len(got) != 0 {
		t.Fatalf("closed and read: ran %q, want nothing", got)
	}
	f.open = []rexSession{{ID: d.Session, Label: "task-tool-1-add-a-flag"}}
	if got := sync(); !slices.Equal(got, []string{"run vps in " + id + " " + files}) {
		t.Fatalf("resumed: ran %q", got)
	}
	f.open = nil
	if got := sync(); len(got) != 1 {
		t.Fatalf("closed again: ran %q, want one last read", got)
	}
}
