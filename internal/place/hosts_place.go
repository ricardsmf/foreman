package place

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

	"foreman/internal/agents"
	"foreman/internal/config"
	"foreman/internal/evidence"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// onHost is an agent host, by its label, as the place of a dispatch.
type onHost string

func (h onHost) Label() string { return string(h) }

// HostWaitSettle is how long an agent just started on a host gets to say it is working: Claude
// Code takes longer there, and its state is read through a listing of that host.
const HostWaitSettle = time.Minute

func (onHost) Settle() time.Duration { return HostWaitSettle }

// Prepare readies the host and has its foreman make the worktree: in the repo's checkout there,
// which is where it is here under the home directory, cloned from origin when the host has none.
func (h onHost) Prepare(spec WorktreeSpec, progress func(string)) (Prepared, error) {
	host := string(h)
	var p Prepared
	if err := ensureHost(host, progress); err != nil {
		return p, err
	}
	rex.UseHost(host)
	progress("Preparing the worktree on " + host + "…")
	repo := spec.Repo
	origin, _ := shell.Run("", "git", "-C", repo, "remote", "get-url", "origin")
	spec.Repo, spec.Origin, spec.BranchPrefix = homePath(repo), strings.TrimSpace(origin), config.BranchPrefix
	b, _ := json.Marshal(spec)
	err := hostForeman(host, "", shell.FetchTimeout+time.Minute, &p, "prepare", base64.StdEncoding.EncodeToString(b))
	for _, line := range p.Log {
		progress(host + ": " + line)
	}
	// The worktree is there, and the checkout here has the same skills.
	p.Skills = repo
	return p, err
}

// start copies the prompt to the host and starts the agent there. The prompt names this machine's
// evidence paths, which become the host's.
func (h onHost) Start(l Launch, progress func(string)) (state.Dispatched, string, error) {
	host, p := string(h), l.At
	// The evidence directory here is where the queue reads what comes back from the host.
	if err := evidence.Reset(l.Key); err != nil {
		return state.Dispatched{}, "", err
	}
	file := agents.PromptFile(l.Key)
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(l.Prompt, paths.EvidenceRoot, p.EvidenceRoot)), 0o600); err != nil {
		return state.Dispatched{}, "", err
	}
	remoteFile := path.Join(p.Evidence, "prompt.md")
	if err := rex.Client.HostCopy(host, true, file, remoteFile); err != nil {
		return state.Dispatched{}, "", err
	}
	if err := l.addImages(); err != nil {
		return state.Dispatched{}, "", err
	}
	if l.Images != "" {
		if err := rex.Client.HostCopy(host, true, filepath.Join(state.EvidenceDir(l.Key), ImagesDir), path.Join(p.Evidence, ImagesDir)); err != nil {
			return state.Dispatched{}, "", err
		}
	}
	progress(fmt.Sprintf("Starting %s on %s…", l.Agent, host))
	session, name, err := rex.NewSession(host, l.Label, p.Dir, l.Agent, hostAgentCommand(l.Agent, l.Effort, l.Key, remoteFile, p.EvidenceRoot, ""))
	if err != nil {
		return state.Dispatched{}, "", err
	}
	return state.Dispatched{Dir: p.Dir, Session: session, Agent: l.Agent, Effort: l.Effort, Title: l.Title, StartedFrom: p.From,
		Host: host, Branch: p.Branch, Repo: l.Repo, HostEvidence: p.Evidence}, name, nil
}

func (h onHost) Resume(key string, d state.Dispatched, agent, message string) ([]string, error) {
	if rex.Unreachable(string(h)) {
		// Its agent may still run there: a second one would work on the same worktree.
		return nil, fmt.Errorf("%s doesn't answer, so %s may still be running there", h, key)
	}
	return hostAgentCommand(agent, d.Effort, key, "", path.Dir(d.HostEvidence), message), nil
}

// Work is the branch the host's worktree was given and the commit last fetched from there, in the
// repo's checkout here.
func (onHost) Work(key string, d state.Dispatched) (repo, branch, head string) {
	return d.Repo, d.Branch, HostWorkHead(d.Repo, key)
}

// Diff is the agent's commits, fetched here first; what it hasn't committed stays on the host.
func (h onHost) Diff(key string, d state.Dispatched, _ bool) (workDiff, error) {
	host := string(h)
	if rex.Unreachable(host) {
		return workDiff{}, errors.New(host + " doesn't answer")
	}
	args := []string{"-C", d.Repo, "diff"}
	if d.StartedFrom != "" {
		args = append(args, d.StartedFrom)
	}
	return workDiff{
		Fetching: "Fetching " + key + "'s commits from " + host + "…",
		Fetch: func() error {
			_, _, err := FetchHostWork(key, d)
			return err
		},
		Args: append(args, hostWorkRef(key)),
		Note: "Its commits only: what it hasn't committed is on " + host,
	}, nil
}

// Hand copies file into the agent's evidence directory on the host.
func (h onHost) Hand(d state.Dispatched, file string) (string, error) {
	there := path.Join(d.HostEvidence, filepath.Base(file))
	return there, rex.Client.HostCopy(string(h), true, file, there)
}

// ensureHost readies host for a dispatch: it answers, and its foreman is the build kept for it in
// ~/.local/share/foreman, copied there when it isn't.
func ensureHost(host string, progress func(string)) error {
	out, err := rex.Client.HostRun(host, "", []string{"sh", "-c", "uname -sm; " + HostForemanBin + " host version 2>/dev/null || true"}, 20*time.Second)
	if err != nil {
		return fmt.Errorf("%s %w: %w", host, errNoAnswer, err)
	}
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return fmt.Errorf("%s %w: it said nothing", host, errNoAnswer)
	}
	bin := HostBinary(fields[0], fields[1])
	if !paths.Exists(bin) {
		return fmt.Errorf("no foreman built for %s (%s %s) at %s: build it as README's Development says", host, fields[0], fields[1], paths.Tilde(bin))
	}
	if len(fields) > 2 && fields[2] == FileSum(bin) {
		return nil
	}
	progress("Copying foreman to " + host + "…")
	if _, err := rex.Client.HostRun(host, "", []string{"mkdir", "-p", ".local/bin"}, 20*time.Second); err != nil {
		return err
	}
	return rex.Client.HostCopy(host, true, bin, ".local/bin/foreman")
}

// HostBinaries is where foreman's builds for agent hosts are kept, one per system and architecture.
var HostBinaries = filepath.Join(paths.Home, ".local", "share", "foreman")

// HostBinary is the build of foreman for a host whose uname -s is system and uname -m is arch:
// foreman-linux-arm64 for Linux on aarch64.
func HostBinary(system, arch string) string {
	goarch := map[string]string{"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[arch]
	return filepath.Join(HostBinaries, "foreman-"+strings.ToLower(system)+"-"+cmp.Or(goarch, arch))
}

// hostForeman runs foreman host on host, in session in as hostRun does, and decodes what it
// prints into out.
func hostForeman(host, in string, timeout time.Duration, out any, args ...string) error {
	text, err := rex.Client.HostRun(host, in, append([]string{HostForemanBin, "host"}, args...), timeout)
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
func hostAgentCommand(agent, effort, key, file, evidence, message string) []string {
	args := append([]string{"claude"}, agents.EffortArgs(effort)...)
	switch agent {
	case agents.Auto:
		args = append(args, "--permission-mode", "auto")
	case "Claude (yolo)":
		args = append(args, "--dangerously-skip-permissions")
	}
	args = append(args, "--allowedTools", "Bash(foreman oracle claim:*)", "--add-dir", evidence)
	env := []string{"/usr/bin/env", "FOREMAN_KEY=" + key}
	if file == "" {
		args = slices.Insert(args, 1, "--continue")
		if message != "" {
			args = append(args, "--", message)
		}
		return append(env, args...)
	}
	return append(append(env, "/bin/sh", "-c", agents.PromptScript, file), append(args, "--")...)
}
