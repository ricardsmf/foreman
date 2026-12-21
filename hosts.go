package main

// Agent hosts: other machines Rex reaches, where a dispatch's agent runs so that agents don't load
// this one. They are off unless config.json names some. foreman here keeps the state, the board and
// the queue. A host has the worktree, the agent's session and a copy of foreman, whose
// `foreman host` commands (hosts_cmd.go) do the work there, run through Rex (hosts_rex.go); the
// agent's report and evidence come back here, as does its branch (hosts_work.go). A host is the
// place of a dispatch as onHost (hosts_place.go). A host nothing runs on is asked nothing.

import (
	"cmp"
	"fmt"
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

// hostFor is the host a dispatch in repo goes to, by its origin's owner; "" for this machine.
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

// placeFor is where key's agent runs: the host asked for (thisMachine for this machine), else
// where key ran before, so that a ticket's unpushed commits aren't left on another machine, else
// the repo's host. byRule says the repo's owner chose it, which alone may fall back to this
// machine.
func placeFor(asked string, s State, key, repo string) (at place, byRule bool, err error) {
	switch {
	case asked == thisMachine:
		return here{}, false, nil
	case asked != "":
		if !slices.Contains(hostLabels(), asked) {
			return nil, false, fmt.Errorf("no host %q in %s; it has %s", asked, tilde(configFile), cmp.Or(strings.Join(hostLabels(), ", "), "none"))
		}
		return onHost(asked), false, nil
	}
	if d, ok := s.Dispatched[key]; ok && key != "" {
		return placeOf(d), false, nil
	}
	if host := hostFor(repo); host != "" {
		return onHost(host), true, nil
	}
	return here{}, false, nil
}

// hostListings is what each host last listed and when it was asked, and whether it answered. used
// has the hosts this process dispatched to, which the state says only once the agent has started.
var hostListings = struct {
	sync.Mutex
	sessions map[string][]rexSession
	asked    map[string]time.Time
	down     map[string]time.Time
	used     map[string]bool
}{sessions: map[string][]rexSession{}, asked: map[string]time.Time{}, down: map[string]time.Time{}, used: map[string]bool{}}

// hostsInUse is the agent hosts a dispatch is on or going to. Only they are listed: a host the
// config names costs no call to it until an agent runs there.
func hostsInUse() []string {
	labels := hostLabels()
	if len(labels) == 0 {
		return nil
	}
	s := loadState()
	hostListings.Lock()
	defer hostListings.Unlock()
	return slices.DeleteFunc(labels, func(host string) bool {
		if hostListings.used[host] {
			return false
		}
		for _, d := range s.Dispatched {
			if d.Host == host {
				return false
			}
		}
		return true
	})
}

// useHost has host listed from now on, for a dispatch that is on its way there.
func useHost(host string) {
	hostListings.Lock()
	defer hostListings.Unlock()
	hostListings.used[host] = true
}

// hostListEvery is how long the board keeps a host's listing: Rex's events, which keep this
// machine's sessions current at no cost, don't come from a host.
const hostListEvery = 10 * time.Second

// hostsSessions is the sessions of the agent hosts in use, each host listed again when its listing
// is older than hostListEvery.
func hostsSessions() []rexSession { return listHosts(hostListEvery) }

// listHosts lists each agent host in use whose listing is older than fresh, all at once, and
// returns their sessions.
func listHosts(fresh time.Duration) []rexSession {
	hosts := hostsInUse()
	var wg sync.WaitGroup
	for _, host := range hosts {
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
	for _, host := range hosts {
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

// unreachable is whether host didn't answer its last listing; this machine, "", always does.
func unreachable(host string) bool {
	if host == "" {
		return false
	}
	hostListings.Lock()
	defer hostListings.Unlock()
	_, down := hostListings.down[host]
	return down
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
