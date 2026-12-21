package core

// What an agent on a host leaves there, brought to this machine: its report and evidence, which
// the queue and the commands read here, and its commits, which the queue links to a PR. And the
// cleanup of its worktree there.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// hostSyncEvery is how often a host's agents' evidence is read at most.
const hostSyncEvery = 5 * time.Second

var HostSyncs = struct {
	sync.Mutex
	Last map[string]time.Time
	busy map[string]bool
}{Last: map[string]time.Time{}, busy: map[string]bool{}}

// SyncHosts brings the report and evidence of each agent on a host here, where the queue and the
// commands read them, and fetches the branch of each whose report changed, so its commits are
// here too. A host read less than hostSyncEvery ago, or being read, is left as it is. An agent
// is read while its session is open and once after it closes, as nothing writes its evidence
// then: foreman stops asking the host, whose helper session can close.
func SyncHosts(s state.State) {
	rex.HostsSessions()
	byHost := map[string][]string{}
	for key, d := range s.Dispatched {
		if d.Host != "" && !d.Hidden && (rex.LiveSession(d) != "" || !d.HostRead) {
			byHost[d.Host] = append(byHost[d.Host], key)
		}
	}
	var wg sync.WaitGroup
	for host, keys := range byHost {
		HostSyncs.Lock()
		if HostSyncs.busy[host] || time.Since(HostSyncs.Last[host]) < hostSyncEvery {
			HostSyncs.Unlock()
			continue
		}
		HostSyncs.busy[host] = true
		HostSyncs.Unlock()
		wg.Go(func() {
			defer func() {
				HostSyncs.Lock()
				HostSyncs.busy[host], HostSyncs.Last[host] = false, time.Now()
				HostSyncs.Unlock()
			}()
			syncHost(host, keys, s)
		})
	}
	wg.Wait()
}

func syncHost(host string, keys []string, s state.State) {
	if rex.Unreachable(host) {
		return
	}
	slices.Sort(keys)
	// Any of these agents' sessions will do to run in, and needs no helper.
	in := ""
	for _, key := range keys {
		in = cmp.Or(in, rex.LiveSession(s.Dispatched[key]))
	}
	var found map[string]HostEvidence
	if err := hostForeman(host, in, 30*time.Second, &found, append([]string{"files"}, keys...)...); err != nil {
		return
	}
	read := map[string]bool{}
	for _, key := range keys {
		ev := found[key]
		local := state.EvidenceDir(key)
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
			if err := rex.Client.HostCopy(host, false, path.Join(ev.Dir, f.Path), dst); err != nil {
				copied = false
			} else if f.Path == "report.md" {
				reported = true
			}
		}
		if reported {
			if _, _, err := FetchHostWork(key, s.Dispatched[key]); err != nil {
				copied = false
			}
		}
		closed := rex.LiveSession(s.Dispatched[key]) == ""
		if copied || !closed {
			read[key] = closed
		}
	}
	changed := false
	for key, done := range read {
		changed = changed || s.Dispatched[key].HostRead != done
	}
	if changed {
		_, _ = state.Update(func(st *state.State) {
			for key, done := range read {
				if d, ok := st.Dispatched[key]; ok && d.ID == s.Dispatched[key].ID {
					d.HostRead = done
					st.Dispatched[key] = d
				}
			}
		})
	}
}

// hostWorkRef is where an agent's branch on a host is kept in the repo's checkout here.
func hostWorkRef(key string) string { return "refs/foreman/" + state.KeySlug(key) }

// FetchHostWork brings the commits of key's agent on its host into the repo's checkout here, under
// hostWorkRef, and returns that ref and its commit.
func FetchHostWork(key string, d state.Dispatched) (ref, head string, err error) {
	if d.Host == "" || d.Repo == "" {
		return "", "", fmt.Errorf("%s isn't on a host", key)
	}
	ref = hostWorkRef(key)
	var b HostBundle
	// Beside its evidence directory, which the host keeps for it.
	remote := d.HostEvidence + ".bundle"
	if err := hostForeman(d.Host, rex.LiveSession(d), time.Minute, &b, "bundle", d.Dir, d.StartedFrom, remote); err != nil {
		return "", "", err
	}
	if b.Bundle == "" {
		// No commit of its own yet: its work is where it started.
		_, err := shell.Run(d.Repo, "git", "update-ref", ref, b.Head)
		return ref, b.Head, err
	}
	local := filepath.Join(os.TempDir(), "foreman-"+state.KeySlug(key)+".bundle")
	defer func() { _ = os.Remove(local) }()
	if err := rex.Client.HostCopy(d.Host, false, b.Bundle, local); err != nil {
		return "", "", err
	}
	if d.StartedFrom != "" {
		if _, err := shell.Run(d.Repo, "git", "cat-file", "-e", d.StartedFrom+"^{commit}"); err != nil {
			// The bundle needs the commit the agent started from, which the host fetched.
			_, _ = shell.RunFor(shell.FetchTimeout, d.Repo, "git", "fetch", "--quiet", "origin")
		}
	}
	if _, err := shell.Run(d.Repo, "git", "fetch", "--quiet", local, "+HEAD:"+ref); err != nil {
		return "", "", err
	}
	return ref, b.Head, nil
}

// HostWorkHead is the commit key's work was last fetched at from its host, "" before any fetch. It
// reads the ref's file, as git.WorktreeHead reads git's: the queue asks at each poll.
func HostWorkHead(repo, key string) string {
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
// closes its session: what cleanup does for one on this machine. Like git there, it refuses a worktree
// with changes.
func removeOnHost(key string, d state.Dispatched) error {
	if rex.Unreachable(d.Host) {
		return fmt.Errorf("%s doesn't answer", d.Host)
	}
	var status map[string]HostWorktree
	if err := hostForeman(d.Host, rex.LiveSession(d), 30*time.Second, &status, "status", d.Dir); err != nil {
		return err
	}
	if w := status[d.Dir]; w.Exists {
		if _, head, err := FetchHostWork(key, d); err != nil {
			return fmt.Errorf("fetching its work first: %w", err)
		} else if w.Head == "" {
			w.Head = head
		}
		var removed map[string]bool
		if err := hostForeman(d.Host, rex.LiveSession(d), time.Minute, &removed, "remove", homePath(d.Repo), d.Dir, w.Branch, w.Head); err != nil {
			return err
		}
	}
	if d.Session != "" {
		_ = rex.Client.Kill(d.Session)
	}
	return nil
}

// CleanupOnHosts removes the worktrees of the dispatches keys name on an agent host, which cleanup
// never picks itself, and returns the other keys, and whether keys named only those.
func CleanupOnHosts(keys []string, dryRun bool, out io.Writer) (rest []string, onlyHosts bool, err error) {
	s := state.Load()
	done := map[string]string{}
	var errs []string
	for _, k := range keys {
		key, d, ok := "", state.Dispatched{}, false
		for have, dd := range s.Dispatched {
			if strings.EqualFold(have, k) && dd.Host != "" {
				key, d, ok = have, dd, true
			}
		}
		if !ok {
			rest = append(rest, k)
			continue
		}
		fmt.Fprintf(out, "✓ %s  %s on %s\n", key, d.Dir, d.Host)
		if dryRun {
			continue
		}
		if err := removeOnHost(key, d); err != nil {
			errs = append(errs, key+": "+shell.FirstLine(err.Error()))
			continue
		}
		done[key] = "removed on " + d.Host
	}
	discard(done, ByMe)
	if len(done) > 0 {
		fmt.Fprintf(out, "Removed %d worktrees on agent hosts; their work is in refs/foreman/ here\n", len(done))
	}
	if len(errs) > 0 {
		return nil, true, errors.New(strings.Join(errs, "; "))
	}
	return rest, len(keys) > 0 && len(rest) == 0, nil
}
