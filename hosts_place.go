package main

// An agent host as a place (place.go): what a dispatch there asks of the host, through Rex and the
// host's own foreman, which this one installs.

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
	"time"
)

// onHost is an agent host, by its label, as the place of a dispatch.
type onHost string

func (h onHost) label() string { return string(h) }

// hostWaitSettle is how long an agent just started on a host gets to say it is working: Claude
// Code takes longer there, and its state is read through a listing of that host.
const hostWaitSettle = time.Minute

func (onHost) settle() time.Duration { return hostWaitSettle }

// prepare readies the host and has its foreman make the worktree: in the repo's checkout there,
// which is where it is here under the home directory, cloned from origin when the host has none.
func (h onHost) prepare(spec worktreeSpec, progress func(string)) (prepared, error) {
	host := string(h)
	var p prepared
	if err := ensureHost(host, progress); err != nil {
		return p, err
	}
	useHost(host)
	progress("Preparing the worktree on " + host + "…")
	repo := spec.Repo
	origin, _ := sh("", "git", "-C", repo, "remote", "get-url", "origin")
	spec.Repo, spec.Origin, spec.BranchPrefix = homePath(repo), strings.TrimSpace(origin), branchPrefix
	b, _ := json.Marshal(spec)
	err := hostForeman(host, "", fetchTimeout+time.Minute, &p, "prepare", base64.StdEncoding.EncodeToString(b))
	for _, line := range p.Log {
		progress(host + ": " + line)
	}
	// The worktree is there, and the checkout here has the same skills.
	p.Skills = repo
	return p, err
}

// start copies the prompt to the host and starts the agent there. The prompt names this machine's
// evidence paths, which become the host's.
func (h onHost) start(l launch, progress func(string)) (Dispatched, string, error) {
	host, p := string(h), l.at
	// The evidence directory here is where the queue reads what comes back from the host.
	if err := resetEvidence(l.key); err != nil {
		return Dispatched{}, "", err
	}
	file := promptFile(l.key)
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(l.prompt, evidenceRoot, p.EvidenceRoot)), 0o600); err != nil {
		return Dispatched{}, "", err
	}
	remoteFile := path.Join(p.Evidence, "prompt.md")
	if err := rex.hostCopy(host, true, file, remoteFile); err != nil {
		return Dispatched{}, "", err
	}
	progress(fmt.Sprintf("Starting %s on %s…", l.agent, host))
	session, name, err := newSession(host, l.label, p.Dir, l.agent, hostAgentCommand(l.agent, l.key, remoteFile, p.EvidenceRoot, ""))
	if err != nil {
		return Dispatched{}, "", err
	}
	return Dispatched{Dir: p.Dir, Session: session, Agent: l.agent, Title: l.title, StartedFrom: p.From,
		Host: host, Branch: p.Branch, Repo: l.repo, HostEvidence: p.Evidence}, name, nil
}

func (h onHost) resume(key string, d Dispatched, agent, message string) ([]string, error) {
	if unreachable(string(h)) {
		// Its agent may still run there: a second one would work on the same worktree.
		return nil, fmt.Errorf("%s doesn't answer, so %s may still be running there", h, key)
	}
	return hostAgentCommand(agent, key, "", path.Dir(d.HostEvidence), message), nil
}

// work is the branch the host's worktree was given and the commit last fetched from there, in the
// repo's checkout here.
func (onHost) work(key string, d Dispatched) (repo, branch, head string) {
	return d.Repo, d.Branch, hostWorkHead(d.Repo, key)
}

// diff is the agent's commits, fetched here first; what it hasn't committed stays on the host.
func (h onHost) diff(key string, d Dispatched, _ bool) (workDiff, error) {
	host := string(h)
	if unreachable(host) {
		return workDiff{}, errors.New(host + " doesn't answer")
	}
	args := []string{"-C", d.Repo, "diff"}
	if d.StartedFrom != "" {
		args = append(args, d.StartedFrom)
	}
	return workDiff{
		fetching: "Fetching " + key + "'s commits from " + host + "…",
		fetch: func() error {
			_, _, err := fetchHostWork(key, d)
			return err
		},
		args: append(args, hostWorkRef(key)),
		note: "Its commits only: what it hasn't committed is on " + host,
	}, nil
}

// hand copies file into the agent's evidence directory on the host.
func (h onHost) hand(d Dispatched, file string) (string, error) {
	there := path.Join(d.HostEvidence, filepath.Base(file))
	return there, rex.hostCopy(string(h), true, file, there)
}

// ensureHost readies host for a dispatch: it answers, and its foreman is the build kept for it in
// ~/.local/share/foreman, copied there when it isn't.
func ensureHost(host string, progress func(string)) error {
	out, err := rex.hostRun(host, "", []string{"sh", "-c", "uname -sm; " + hostForemanBin + " host version 2>/dev/null || true"}, 20*time.Second)
	if err != nil {
		return fmt.Errorf("%s %w: %w", host, errNoAnswer, err)
	}
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return fmt.Errorf("%s %w: it said nothing", host, errNoAnswer)
	}
	bin := hostBinary(fields[0], fields[1])
	if !exists(bin) {
		return fmt.Errorf("no foreman built for %s (%s %s) at %s: build it as README's Development says", host, fields[0], fields[1], tilde(bin))
	}
	if len(fields) > 2 && fields[2] == fileSum(bin) {
		return nil
	}
	progress("Copying foreman to " + host + "…")
	if _, err := rex.hostRun(host, "", []string{"mkdir", "-p", ".local/bin"}, 20*time.Second); err != nil {
		return err
	}
	return rex.hostCopy(host, true, bin, ".local/bin/foreman")
}

// hostBinaries is where foreman's builds for agent hosts are kept, one per system and architecture.
var hostBinaries = filepath.Join(home, ".local", "share", "foreman")

// hostBinary is the build of foreman for a host whose uname -s is system and uname -m is arch:
// foreman-linux-arm64 for Linux on aarch64.
func hostBinary(system, arch string) string {
	goarch := map[string]string{"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[arch]
	return filepath.Join(hostBinaries, "foreman-"+strings.ToLower(system)+"-"+cmp.Or(goarch, arch))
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
	return append(append(env, "/bin/sh", "-c", promptScript, file), append(args, "--")...)
}
