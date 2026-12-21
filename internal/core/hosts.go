package core

// Agent hosts: other machines Rex reaches, where a dispatch's agent runs so that agents don't load
// this one. They are off unless config.json names some. foreman here keeps the state, the board and
// the queue. A host has the worktree, the agent's session and a copy of foreman, whose
// `foreman host` commands (cli's host.go, over hosts_cmd.go) do the work there, run through Rex
// (rex's hosts_cli.go, with each host's listing in rex's hosts.go); the agent's report and evidence
// come back here, as does its branch (hosts_work.go). A host is the place of a dispatch as onHost
// (hosts_place.go). A host nothing runs on is asked nothing.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"foreman/internal/config"
	"foreman/internal/git"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// hostFor is the host a dispatch in repo goes to, by its origin's owner; "" for this machine.
func hostFor(repo string) string {
	if len(config.Hosts) == 0 || repo == "" {
		return ""
	}
	url, err := shell.Run("", "git", "-C", repo, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	owner, _, _ := strings.Cut(git.RemoteRepo(url), "/")
	for _, h := range config.Hosts {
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
func placeFor(asked string, s state.State, key, repo string) (at place, byRule bool, err error) {
	switch {
	case asked == thisMachine:
		return Here{}, false, nil
	case asked != "":
		if !slices.Contains(rex.HostLabels(), asked) {
			return nil, false, fmt.Errorf("no host %q in %s; it has %s", asked, paths.Tilde(config.File), cmp.Or(strings.Join(rex.HostLabels(), ", "), "none"))
		}
		return onHost(asked), false, nil
	}
	if d, ok := s.Dispatched[key]; ok && key != "" {
		return PlaceOf(d), false, nil
	}
	if host := hostFor(repo); host != "" {
		return onHost(host), true, nil
	}
	return Here{}, false, nil
}
