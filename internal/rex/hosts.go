package rex

// The agent hosts' sessions: each host in use is listed through Rex, at most every
// HostListEvery, and its last listing stands in while it doesn't answer.

import (
	"slices"
	"sync"
	"time"

	"foreman/internal/config"
	"foreman/internal/state"
)

func HostLabels() []string {
	var out []string
	for _, h := range config.Hosts {
		out = append(out, h.Label)
	}
	return out
}

// HostListings is what each host last listed and when it was asked, and whether it answered. used
// has the hosts this process dispatched to, which the state says only once the agent has started.
var HostListings = struct {
	sync.Mutex
	Sessions map[string][]Session
	Asked    map[string]time.Time
	Down     map[string]time.Time
	Used     map[string]bool
}{Sessions: map[string][]Session{}, Asked: map[string]time.Time{}, Down: map[string]time.Time{}, Used: map[string]bool{}}

// hostsInUse is the agent hosts a dispatch is on or going to. Only they are listed: a host the
// config names costs no call to it until an agent runs there.
func hostsInUse() []string {
	labels := HostLabels()
	if len(labels) == 0 {
		return nil
	}
	s := state.Load()
	HostListings.Lock()
	defer HostListings.Unlock()
	return slices.DeleteFunc(labels, func(host string) bool {
		if HostListings.Used[host] {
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

// UseHost has host listed from now on, for a dispatch that is on its way there.
func UseHost(host string) {
	HostListings.Lock()
	defer HostListings.Unlock()
	HostListings.Used[host] = true
}

// HostListEvery is how long the board keeps a host's listing: Rex's events, which keep this
// machine's sessions current at no cost, don't come from a host.
const HostListEvery = 10 * time.Second

// HostsSessions is the sessions of the agent hosts in use, each host listed again when its listing
// is older than HostListEvery.
func HostsSessions() []Session { return ListHosts(HostListEvery) }

// ListHosts lists each agent host in use whose listing is older than fresh, all at once, and
// returns their sessions.
func ListHosts(fresh time.Duration) []Session {
	hosts := hostsInUse()
	var wg sync.WaitGroup
	for _, host := range hosts {
		HostListings.Lock()
		stale := time.Since(HostListings.Asked[host]) >= fresh
		if stale {
			HostListings.Asked[host] = time.Now()
		}
		HostListings.Unlock()
		if stale {
			wg.Go(func() {
				s, err := Client.ListOn(host)
				HostListed(host, s, err)
			})
		}
	}
	wg.Wait()
	HostListings.Lock()
	defer HostListings.Unlock()
	var out []Session
	for _, host := range hosts {
		out = append(out, HostListings.Sessions[host]...)
	}
	return out
}

// HostListed records a host's listing and returns the sessions to show for it: the last it
// listed when it doesn't answer, so that its agents keep their rows, marked unreachable.
func HostListed(host string, sessions []Session, err error) []Session {
	HostListings.Lock()
	defer HostListings.Unlock()
	if err != nil {
		if _, ok := HostListings.Down[host]; !ok {
			HostListings.Down[host] = time.Now()
		}
		return HostListings.Sessions[host]
	}
	delete(HostListings.Down, host)
	HostListings.Sessions[host] = sessions
	return sessions
}

// Unreachable is whether host didn't answer its last listing; this machine, "", always does.
func Unreachable(host string) bool {
	if host == "" {
		return false
	}
	HostListings.Lock()
	defer HostListings.Unlock()
	_, down := HostListings.Down[host]
	return down
}

// LiveSession is the ID on its host of d's agent session while the host's last listing has it
// open, else "".
func LiveSession(d state.Dispatched) string {
	if d.Host == "" || d.Session == "" {
		return ""
	}
	HostListings.Lock()
	defer HostListings.Unlock()
	for _, s := range HostListings.Sessions[d.Host] {
		if s.ID == d.Session {
			_, id := SplitSession(s.ID)
			return id
		}
	}
	return ""
}
