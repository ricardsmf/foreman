package agents

// The agent a dispatch starts: Claude Code, in the permission mode its name says, with the prompt
// as its last argument.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/shell"
	"foreman/internal/state"
)

const (
	Claude = "Claude"
	// AgentAuto is Claude in auto mode: a classifier reviews what it runs, where yolo checks nothing.
	Auto = "Claude (auto)"
)

type Agent struct {
	Label string `json:"label"`
	Note  string `json:"note"`
}

var All = []Agent{
	{Claude, "claude, default permission prompts"},
	{Auto, "claude --permission-mode auto"},
	{"Claude (yolo)", "claude --dangerously-skip-permissions"},
}

// promptScript runs the command it is given with the prompt in the file $0 as its last argument,
// read by a shell on the far side of `rex new`: in the request itself it could be no larger than
// Rex takes, 64 KB before server 0.1.0-preview.22, which a ticket with a long description or a PR
// with many files passes, and 1 MiB since. What one argument holds depends on the system: Linux
// gives each 128 KB, macOS 1 MB to all of them together. A prompt past that is left in its file,
// and the agent is told to read it.
const PromptScript = `p=$(cat "$0") || exit
max=900000; [ "$(uname -s)" = Linux ] && max=120000
if [ $(($(wc -c <"$0"))) -gt $max ]; then
  p="Your instructions are in $0, too long to give you here. Read that file to its end first, then do what it says."
fi
exec "$@" "$p"`

// agentCommand runs the agent with the prompt in file as its last argument (promptScript).
func agentCommand(agent, effort, file string) []string {
	// Absolute paths: the fish `claude` function would otherwise add a second --mcp-config.
	// --add-dir takes a list, so without `--` it swallows the prompt as a second directory.
	cmd := append(Args(agent, effort), "--")
	return append([]string{"/bin/sh", "-c", PromptScript, file}, cmd...)
}

// AgentArgs starts the agent without a prompt, at effort, or at the level saved for its model
// when that is "".
func Args(agent, effort string) []string {
	cmd := append([]string{shell.Which("claude")}, EffortArgs(effort)...)
	// My MCP servers, on a machine that has the file listing them.
	if paths.Exists(paths.McpConfig) {
		cmd = append(cmd, "--mcp-config", paths.McpConfig)
	}
	cmd = append(cmd, "--settings", claudeSettings())
	switch agent {
	case Auto:
		cmd = append(cmd, "--permission-mode", "auto")
	case "Claude (yolo)":
		cmd = append(cmd, "--dangerously-skip-permissions")
	}
	// Without a permission prompt, which would park a result on me: recording an oracle, and leaving a
	// review pending, which foreman refuses an agent I didn't dispatch for it.
	cmd = append(cmd, "--allowedTools", "Bash(foreman oracle claim:*)", "Bash(foreman draft-review:*)")
	// The report and evidence go outside the working directory.
	return append(cmd, "--add-dir", paths.EvidenceRoot)
}

// Efforts are the levels Claude Code's --effort takes.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// EffortArgs has claude run at effort, none for "".
func EffortArgs(effort string) []string {
	if effort == "" {
		return nil
	}
	return []string{"--effort", effort}
}

// resumeCommand continues the agent's latest conversation in its working directory. A worktree is
// the ticket's alone, so that conversation is the dispatched one. With a message, the agent starts
// on it as its next turn.
func ResumeCommand(agent, effort, message string) []string {
	// Before --add-dir, which takes a list.
	cmd := slices.Insert(Args(agent, effort), 1, "--continue")
	if message == "" {
		return cmd
	}
	// As in agentCommand: without `--`, --add-dir takes the message as a directory.
	return append(cmd, "--", message)
}

// DispatchedAgent is the agent to resume key with: the one recorded at dispatch, else Claude.
func DispatchedAgent(s state.State, key string) string {
	return cmp.Or(s.Dispatched[key].Agent, Claude)
}

// ClaudeProjectDir is where Claude Code keeps the conversations started in dir.
func ClaudeProjectDir(dir string) string {
	return filepath.Join(paths.Home, ".claude", "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(dir, "-"))
}

// start returns the new session's ID, to track it by, and its label, to show.
func Start(agent, effort, key, prompt, cwd, label string, progress func(string)) (id, name string, err error) {
	file := PromptFile(key)
	if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
		return "", "", err
	}
	progress(fmt.Sprintf("Starting %s…", agent))
	return rex.NewSession("", label, cwd, agent, agentCommand(agent, effort, file))
}

// claudeSettings is what a dispatched Claude Code takes over my own settings: foreman's status
// line, run again every few seconds, since what waits elsewhere changes while the agent sits idle.
func claudeSettings() string {
	foreman := "'" + strings.ReplaceAll(shell.Which("foreman"), "'", `'\''`) + "'"
	b, _ := json.Marshal(map[string]any{"statusLine": map[string]any{
		"type": "command", "command": foreman + " statusline", "refreshInterval": statusLineEvery,
	}})
	return string(b)
}

// statusLineEvery is how often, in seconds, Claude Code runs the status line again by itself.
const statusLineEvery = 10

// PromptFile is where a dispatch leaves the agent's prompt, beside its report: a new dispatch and
// a cleanup remove it with the rest.
func PromptFile(key string) string { return filepath.Join(state.EvidenceDir(key), "prompt.md") }
