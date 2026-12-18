package main

// Agent hosts: other machines Rex reaches, where a dispatch's agent runs so that agents don't load
// this Mac. foreman here keeps the state, the board and the queue. A host has the worktree, the
// agent's session and a copy of foreman, whose `foreman host` commands do the work there; the
// agent's report and evidence come back here, as does its branch.

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// An agentHost is a host as config.json's hosts names it: its label is Rex's (rex hosts), and a
// repo whose origin is under one of owners dispatches there.
type agentHost struct {
	Label  string   `json:"label"`
	Owners []string `json:"owners"`
}

var agentHosts []agentHost

func hostLabels() []string {
	var out []string
	for _, h := range agentHosts {
		out = append(out, h.Label)
	}
	return out
}

// hostSession is a session's ID as foreman keeps it: a host's is qualified with the host, so that
// every call to Rex about it goes to that host's server.
func hostSession(host, id string) string {
	if host == "" || id == "" {
		return id
	}
	return host + "/" + id
}

// splitSession is the host a session is on, "" for this Mac, and its ID there.
func splitSession(id string) (host, session string) {
	if h, s, ok := strings.Cut(id, "/"); ok && h != "" {
		return h, s
	}
	return "", id
}

// sessionsOn is the sessions on host, "" for this Mac.
func sessionsOn(sessions []rexSession, host string) []rexSession {
	var out []rexSession
	for _, s := range sessions {
		if h, _ := splitSession(s.ID); h == host {
			out = append(out, s)
		}
	}
	return out
}

// hostListings is what each host last listed and when it was asked, and whether it answered.
var hostListings = struct {
	sync.Mutex
	sessions map[string][]rexSession
	asked    map[string]time.Time
	down     map[string]time.Time
}{sessions: map[string][]rexSession{}, asked: map[string]time.Time{}, down: map[string]time.Time{}}

// hostListEvery is how long the board keeps a host's listing: Rex's events, which keep this Mac's
// sessions current at no cost, don't come from a host.
const hostListEvery = 10 * time.Second

// hostsSessions is the agent hosts' sessions, each host listed again when its listing is older
// than hostListEvery.
func hostsSessions() []rexSession { return listHosts(hostListEvery) }

// listHosts lists each agent host whose listing is older than fresh, all at once, and returns
// every host's sessions.
func listHosts(fresh time.Duration) []rexSession {
	var wg sync.WaitGroup
	for _, host := range hostLabels() {
		hostListings.Lock()
		stale := time.Since(hostListings.asked[host]) >= fresh
		if stale {
			hostListings.asked[host] = time.Now()
		}
		hostListings.Unlock()
		if stale {
			wg.Go(func() {
				s, err := rex.listOn(host)
				hostListed(host, s, err)
			})
		}
	}
	wg.Wait()
	hostListings.Lock()
	defer hostListings.Unlock()
	var out []rexSession
	for _, host := range hostLabels() {
		out = append(out, hostListings.sessions[host]...)
	}
	return out
}

// hostListed records a host's listing and returns the sessions to show for it: the last it
// listed when it doesn't answer, so that its agents keep their rows, marked unreachable.
func hostListed(host string, sessions []rexSession, err error) []rexSession {
	hostListings.Lock()
	defer hostListings.Unlock()
	if err != nil {
		if _, ok := hostListings.down[host]; !ok {
			hostListings.down[host] = time.Now()
		}
		return hostListings.sessions[host]
	}
	delete(hostListings.down, host)
	hostListings.sessions[host] = sessions
	return sessions
}

// unreachable is whether host didn't answer its last listing.
func unreachable(host string) bool {
	if host == "" {
		return false
	}
	hostListings.Lock()
	defer hostListings.Unlock()
	_, down := hostListings.down[host]
	return down
}

// thisMac, as a dispatch's host, keeps it on this Mac whatever the repo's owner.
const thisMac = "mac"

// errHostDown is a host that didn't answer when a dispatch went to it.
var errHostDown = errors.New("didn't answer")

// hostFor is the host a dispatch in repo goes to, by its origin's owner; "" for this Mac.
func hostFor(repo string) string {
	if len(agentHosts) == 0 || repo == "" {
		return ""
	}
	url, err := sh("", "git", "-C", repo, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	owner, _, _ := strings.Cut(remoteRepo(url), "/")
	for _, h := range agentHosts {
		for _, o := range h.Owners {
			if owner != "" && strings.EqualFold(o, owner) {
				return h.Label
			}
		}
	}
	return ""
}

// dispatchHost is where key's agent runs: the host asked for (thisMac for this Mac), else where
// key ran before, so that a ticket's unpushed commits aren't left on another machine, else the
// repo's host. byRule says the repo's owner chose it, which alone may fall back to this Mac.
func dispatchHost(asked string, s State, key, repo string) (host string, byRule bool, err error) {
	switch {
	case asked == thisMac:
		return "", false, nil
	case asked != "":
		if !slices.Contains(hostLabels(), asked) {
			return "", false, fmt.Errorf("no host %q in %s; it has %s", asked, tilde(configFile), cmp.Or(strings.Join(hostLabels(), ", "), "none"))
		}
		return asked, false, nil
	}
	if d, ok := s.Dispatched[key]; ok && key != "" {
		return d.Host, false, nil
	}
	host = hostFor(repo)
	return host, host != "", nil
}

// ensureHost readies host for a dispatch: it answers, and its foreman is the build kept for it in
// ~/.local/share/foreman, copied there when it isn't.
func ensureHost(host string, progress func(string)) error {
	out, err := rex.hostRun(host, "", []string{"sh", "-c", "uname -m; " + hostForemanBin + " host version 2>/dev/null || true"}, 20*time.Second)
	if err != nil {
		return fmt.Errorf("%s %w: %w", host, errHostDown, err)
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return fmt.Errorf("%s %w: it said nothing", host, errHostDown)
	}
	bin := hostBinary(fields[0])
	if !exists(bin) {
		return fmt.Errorf("no foreman built for %s (%s) at %s: build it as README's Development says", host, fields[0], tilde(bin))
	}
	if len(fields) > 1 && fields[1] == fileSum(bin) {
		return nil
	}
	progress("Copying foreman to " + host + "…")
	if _, err := rex.hostRun(host, "", []string{"mkdir", "-p", ".local/bin"}, 20*time.Second); err != nil {
		return err
	}
	return rex.hostCopy(host, true, bin, ".local/bin/foreman")
}

// hostBinaries is where foreman's builds for agent hosts are kept, one per architecture.
var hostBinaries = filepath.Join(home, ".local", "share", "foreman")

// hostBinary is the build of foreman for a host whose uname -m is arch.
func hostBinary(arch string) string {
	goarch := map[string]string{"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[arch]
	return filepath.Join(hostBinaries, "foreman-linux-"+cmp.Or(goarch, arch))
}

// hostForeman runs foreman host on host, in session in as hostRun does, and decodes what it
// prints into out.
func hostForeman(host, in string, timeout time.Duration, out any, args ...string) error {
	text, err := rex.hostRun(host, in, append([]string{hostForemanBin, "host"}, args...), timeout)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		return fmt.Errorf("%s: foreman host %s: %w", host, args[0], err)
	}
	return nil
}

// A hostRun is a dispatch on a host, past choosing it: the worktree the spec asks for, and the
// agent started there on the prompt built for it.
type hostRun struct {
	host, agent, title, label, repo string
	spec                            hostSpec
	// prompt builds the agent's prompt for the worktree the host prepared, with this Mac's
	// evidence paths, which become the host's.
	prompt func(hostPrepared) string
}

// dispatchOnHost prepares the worktree on the host, starts the agent there and records the
// dispatch. errHostDown says nothing was done there.
func dispatchOnHost(r hostRun, progress func(string)) (string, error) {
	if err := ensureHost(r.host, progress); err != nil {
		return "", err
	}
	progress("Preparing the worktree on " + r.host + "…")
	var p hostPrepared
	b, _ := json.Marshal(r.spec)
	err := hostForeman(r.host, "", fetchTimeout+time.Minute, &p, "prepare", base64.StdEncoding.EncodeToString(b))
	for _, line := range p.Log {
		progress(r.host + ": " + line)
	}
	if err != nil {
		return "", err
	}
	key := r.spec.Key
	if err := resetEvidence(key); err != nil {
		return "", err
	}
	prompt := strings.ReplaceAll(r.prompt(p), evidenceRoot, p.EvidenceRoot)
	file := promptFile(key)
	if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
		return "", err
	}
	remoteFile := path.Join(p.Evidence, "prompt.md")
	if err := rex.hostCopy(r.host, true, file, remoteFile); err != nil {
		return "", err
	}
	progress(fmt.Sprintf("Starting %s on %s…", r.agent, r.host))
	cmd := hostAgentCommand(r.agent, key, remoteFile, p.EvidenceRoot, "")
	session, name, err := newSession(r.host, r.label, p.Dir, r.agent, cmd)
	if err != nil {
		return "", err
	}
	recordDispatch(key, r.title, p.Dir, session, r.agent, p.From, hostPlace{r.host, p.Branch, r.repo, p.Evidence})
	return fmt.Sprintf("✓ %s is working on %s on %s in session %s · %s (%s)", r.agent, key, r.host, name, p.Dir, p.Branch), nil
}

// A hostPlace is where a dispatch on a host is: the host, the branch its worktree is on, the
// repo's checkout here and the agent's evidence directory there.
type hostPlace struct{ host, branch, repo, evidence string }

// hostAgentCommand runs the agent on a host: with the prompt read from file, or resumed with
// --continue and message when file is "". It knows its dispatch by FOREMAN_KEY, as foreman oracle
// there has no state to find it in, and takes claude from the host's PATH.
func hostAgentCommand(agent, key, file, evidence, message string) []string {
	args := []string{"claude"}
	switch agent {
	case agentAuto:
		args = append(args, "--permission-mode", "auto")
	case "Claude (yolo)":
		args = append(args, "--dangerously-skip-permissions")
	}
	args = append(args, "--allowedTools", "Bash(foreman oracle:*)", "--add-dir", evidence)
	env := []string{"/usr/bin/env", "FOREMAN_KEY=" + key}
	if file == "" {
		args = slices.Insert(args, 1, "--continue")
		if message != "" {
			args = append(args, "--", message)
		}
		return append(env, args...)
	}
	return append(append(env, "/bin/sh", "-c", `p=$(cat "$0") || exit; exec "$@" "$p"`, file), append(args, "--")...)
}

// hostSyncEvery is how often a host's agents' evidence is read at most.
const hostSyncEvery = 5 * time.Second

var hostSyncs = struct {
	sync.Mutex
	last map[string]time.Time
	busy map[string]bool
}{last: map[string]time.Time{}, busy: map[string]bool{}}

// syncHosts brings the report and evidence of each agent on a host here, where the queue and the
// commands read them, and fetches the branch of each whose report changed, so its commits are
// here too. A host read less than hostSyncEvery ago, or being read, is left as it is. An agent
// is read while its session is open and once after it closes, as nothing writes its evidence
// then: foreman stops asking the host, whose helper session can close.
func syncHosts(s State) {
	hostsSessions()
	byHost := map[string][]string{}
	for key, d := range s.Dispatched {
		if d.Host != "" && !d.Hidden && (liveSession(d) != "" || !d.HostRead) {
			byHost[d.Host] = append(byHost[d.Host], key)
		}
	}
	var wg sync.WaitGroup
	for host, keys := range byHost {
		hostSyncs.Lock()
		if hostSyncs.busy[host] || time.Since(hostSyncs.last[host]) < hostSyncEvery {
			hostSyncs.Unlock()
			continue
		}
		hostSyncs.busy[host] = true
		hostSyncs.Unlock()
		wg.Go(func() {
			defer func() {
				hostSyncs.Lock()
				hostSyncs.busy[host], hostSyncs.last[host] = false, time.Now()
				hostSyncs.Unlock()
			}()
			syncHost(host, keys, s)
		})
	}
	wg.Wait()
}

func syncHost(host string, keys []string, s State) {
	if unreachable(host) {
		return
	}
	slices.Sort(keys)
	// Any of these agents' sessions will do to run in, and needs no helper.
	in := ""
	for _, key := range keys {
		in = cmp.Or(in, liveSession(s.Dispatched[key]))
	}
	var found map[string]hostEvidence
	if err := hostForeman(host, in, 30*time.Second, &found, append([]string{"files"}, keys...)...); err != nil {
		return
	}
	read := map[string]bool{}
	for _, key := range keys {
		ev := found[key]
		local := evidenceDir(key)
		reported, copied := false, true
		for _, f := range ev.Files {
			dst := filepath.Join(local, f.Path)
			if st, err := os.Stat(dst); err == nil && st.Size() == f.Size && st.ModTime().Unix() == f.Mod {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				copied = false
				continue
			}
			if err := rex.hostCopy(host, false, path.Join(ev.Dir, f.Path), dst); err != nil {
				copied = false
			} else if f.Path == "report.md" {
				reported = true
			}
		}
		if reported {
			if _, _, err := fetchHostWork(key, s.Dispatched[key]); err != nil {
				copied = false
			}
		}
		closed := liveSession(s.Dispatched[key]) == ""
		if copied || !closed {
			read[key] = closed
		}
	}
	changed := false
	for key, done := range read {
		changed = changed || s.Dispatched[key].HostRead != done
	}
	if changed {
		_, _ = updateState(func(st *State) {
			for key, done := range read {
				if d, ok := st.Dispatched[key]; ok && d.ID == s.Dispatched[key].ID {
					d.HostRead = done
					st.Dispatched[key] = d
				}
			}
		})
	}
}

// liveSession is the ID on its host of d's agent session while the host's last listing has it
// open, else "".
func liveSession(d Dispatched) string {
	if d.Host == "" || d.Session == "" {
		return ""
	}
	hostListings.Lock()
	defer hostListings.Unlock()
	for _, s := range hostListings.sessions[d.Host] {
		if s.ID == d.Session {
			_, id := splitSession(s.ID)
			return id
		}
	}
	return ""
}

// hostWorkRef is where an agent's branch on a host is kept in the repo's checkout here.
func hostWorkRef(key string) string { return "refs/foreman/" + keySlug(key) }

// fetchHostWork brings the commits of key's agent on its host into the repo's checkout here, under
// hostWorkRef, and returns that ref and its commit.
func fetchHostWork(key string, d Dispatched) (ref, head string, err error) {
	if d.Host == "" || d.Repo == "" {
		return "", "", fmt.Errorf("%s isn't on a host", key)
	}
	ref = hostWorkRef(key)
	var b hostBundle
	// Beside its evidence directory, which the host keeps for it.
	remote := d.HostEvidence + ".bundle"
	if err := hostForeman(d.Host, liveSession(d), time.Minute, &b, "bundle", d.Dir, d.StartedFrom, remote); err != nil {
		return "", "", err
	}
	if b.Bundle == "" {
		// No commit of its own yet: its work is where it started.
		_, err := sh(d.Repo, "git", "update-ref", ref, b.Head)
		return ref, b.Head, err
	}
	local := filepath.Join(os.TempDir(), "foreman-"+keySlug(key)+".bundle")
	defer func() { _ = os.Remove(local) }()
	if err := rex.hostCopy(d.Host, false, b.Bundle, local); err != nil {
		return "", "", err
	}
	if d.StartedFrom != "" {
		if _, err := sh(d.Repo, "git", "cat-file", "-e", d.StartedFrom+"^{commit}"); err != nil {
			// The bundle needs the commit the agent started from, which the host fetched.
			_, _ = shFor(fetchTimeout, d.Repo, "git", "fetch", "--quiet", "origin")
		}
	}
	if _, err := sh(d.Repo, "git", "fetch", "--quiet", local, "+HEAD:"+ref); err != nil {
		return "", "", err
	}
	return ref, b.Head, nil
}

// hostWorkHead is the commit key's work was last fetched at from its host, "" before any fetch. It
// reads the ref's file, as worktreeHead reads git's: the queue asks at each poll.
func hostWorkHead(repo, key string) string {
	if repo == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(repo, ".git", hostWorkRef(key)))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// removeOnHost removes the worktree of key's agent on its host, after fetching its work here, and
// closes its session: what cleanup does for one on this Mac. Like git there, it refuses a worktree
// with changes.
func removeOnHost(key string, d Dispatched) error {
	if unreachable(d.Host) {
		return fmt.Errorf("%s doesn't answer", d.Host)
	}
	var status map[string]hostWorktree
	if err := hostForeman(d.Host, liveSession(d), 30*time.Second, &status, "status", d.Dir); err != nil {
		return err
	}
	if w := status[d.Dir]; w.Exists {
		if _, head, err := fetchHostWork(key, d); err != nil {
			return fmt.Errorf("fetching its work first: %w", err)
		} else if w.Head == "" {
			w.Head = head
		}
		var removed map[string]bool
		if err := hostForeman(d.Host, liveSession(d), time.Minute, &removed, "remove", homePath(d.Repo), d.Dir, w.Branch, w.Head); err != nil {
			return err
		}
	}
	if d.Session != "" {
		_ = rex.kill(d.Session)
	}
	return nil
}
