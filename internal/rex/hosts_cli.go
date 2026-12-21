package rex

// Rex on an agent host: its sessions, a command run there and a file copied there. Rex runs a
// command on a host only inside a session of that host, so foreman keeps a helper session there
// while it uses the host.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"foreman/internal/shell"
)

// hostListTimeout bounds a host's listing: one that doesn't answer is unreachable, not a wait.
const hostListTimeout = "5s"

func (rexCLI) ListOn(host string) ([]Session, error) {
	args := []string{"do", "--all", "-e", sessionsScript, "--json"}
	if host != "" {
		args = append([]string{"--timeout", hostListTimeout}, args...)
	}
	// --all: otherwise rex do hears only the session this pane is in, and listing another
	// session's blocks fails.
	out, err := shell.Run("", "rex", rexOn(host, args...)...)
	if err != nil {
		return nil, err
	}
	sessions, err := DecodeSessions(out)
	for n := range sessions {
		sessions[n].ID = HostSession(host, sessions[n].ID)
	}
	return sessions, err
}

// hostHelper is the label of the session foreman opens on an agent host while it uses it:
// rex.exec.session needs a session on the host to run in.
const hostHelper = "foreman-host"

// hostHelperIdle is how long the helper session waits for foreman's next call before it closes
// itself: it goes between one and two of these after the last.
var hostHelperIdle = 5 * time.Minute

// hostUsedFile is the file each call touches on the host while it runs, and the helper looks at.
const hostUsedFile = `"${TMPDIR:-/tmp}/foreman-host-used.$(id -u)"`

// helperScript is what the helper session runs, its idle seconds as $1: each period it removes
// hostUsedFile, and when a period ends with no call having touched it again, it closes its own
// session. A session whose program exits stays open in Rex, so it kills itself.
const helperScript = `f=` + hostUsedFile + `; touch "$f"
while [ -e "$f" ]; do rm -f "$f"; sleep "$1"; done
exec "${REX_BIN_DIR:+$REX_BIN_DIR/}rex" kill "$REX_BLOCK"`

// helpers caches each host's helper session by its ID.
var helpers sync.Map

// helper is host's helper session, started when it has none.
func (rexCLI) helper(host string) (string, error) {
	if id, ok := helpers.Load(host); ok {
		return id.(string), nil
	}
	out, err := shell.Run("", "rex", "-S", host, "ls", "--json")
	if err != nil {
		return "", err
	}
	var listed struct {
		Sessions []struct {
			ID    string `json:"session_id"`
			Label string `json:"label"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		return "", err
	}
	id := ""
	for _, s := range listed.Sessions {
		if s.Label == hostHelper {
			id = s.ID
		}
	}
	if id == "" {
		idle := strconv.Itoa(int(hostHelperIdle.Seconds()))
		out, err := shell.Run("", "rex", "-S", host, "new", hostHelper, "--json", "--", "sh", "-c", helperScript, "sh", idle)
		if err != nil {
			return "", err
		}
		var made struct {
			ID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(out), &made); err != nil || made.ID == "" {
			return "", fmt.Errorf("%s made no session to run in", host)
		}
		id = made.ID
	}
	helpers.Store(host, id)
	return id, nil
}

// hostRunLua runs rex.args.argv in the session's host. In the helper (rex.args.used) it touches
// hostUsedFile every 20 seconds while it runs, so the helper stays for it; in an agent's session
// it doesn't, so the helper closes while foreman works through the agent's. Rex gives back what
// the terminal shows, with tabs as spaces, so the command's output comes back in base64, whole.
const hostRunLua = `
local run = 'f=$(mktemp) || exit 125; "$@" >"$f" 2>&1; c=$?; '
local tail = 'base64 <"$f" | tr -d "\\n"; rm -f "$f"; exit $c'
local wrap = run .. tail
if rex.args.used then
  wrap = 'u=` + hostUsedFile + `; touch "$u"; (while sleep 20 && kill -0 $$; do touch "$u"; done) >/dev/null 2>&1 & t=$!; ' ..
    run .. 'kill $t; ' .. tail
end
local argv = {"sh", "-c", wrap, "sh"}
for _, v in ipairs(rex.args.argv) do argv[#argv + 1] = v end
local r, err = rex.exec.session(argv, {timeout = rex.args.timeout})
if not r then error(err, 0) end
return {code = r.code, out = r.output, timed_out = r.timed_out or false}
`

func (c rexCLI) HostRun(host, in string, argv []string, timeout time.Duration) (string, error) {
	run := func(session string, used bool) (string, error) {
		args, _ := json.Marshal(map[string]any{"argv": argv, "timeout": int(timeout.Seconds()), "used": used})
		wait := timeout + 30*time.Second
		return shell.RunInput(wait, string(args), "rex", "-S", host, "--timeout", wait.String(),
			"do", "-s", session, "-e", hostRunLua, "--args", "-", "--json")
	}
	var out string
	var err error
	if in != "" {
		out, err = run(in, false)
	}
	// The agent's session may have closed since it was listed.
	if in == "" || err != nil && strings.Contains(err.Error(), "not found") {
		out, err = c.inHelper(host, func(helper string) (string, error) { return run(helper, true) })
	}
	if err != nil {
		return "", err
	}
	var r struct {
		Code     int    `json:"code"`
		Out      string `json:"out"`
		TimedOut bool   `json:"timed_out"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return "", fmt.Errorf("%s: %w", host, err)
	}
	b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(r.Out), ""))
	if err != nil {
		return "", fmt.Errorf("%s: unreadable output: %w", host, err)
	}
	switch {
	case r.TimedOut:
		return string(b), fmt.Errorf("%s: %s timed out after %s", host, strings.Join(argv, " "), timeout)
	case r.Code != 0:
		if msg := strings.TrimSpace(string(b)); msg != "" {
			return string(b), fmt.Errorf("%s: %s", host, shell.ErrorLines(msg))
		}
		return string(b), fmt.Errorf("%s: %s exited %d", host, strings.Join(argv, " "), r.Code)
	}
	return string(b), nil
}

// HostCopy copies through rex cp, which opens a block of its own on the host and closes it.
func (rexCLI) HostCopy(host string, up bool, src, dst string) error {
	args := []string{"cp", "-r", src, host + ":" + dst}
	if !up {
		args = []string{"cp", "-r", host + ":" + src, dst}
	}
	_, err := shell.RunFor(hostCopyTimeout, "", "rex", args...)
	return err
}

// hostCopyTimeout bounds a copy: a binary or a video over the tailnet.
const hostCopyTimeout = 5 * time.Minute

// inHelper runs call with host's helper session, starting a new one when the one it had is gone.
func (c rexCLI) inHelper(host string, call func(helper string) (string, error)) (string, error) {
	helper, err := c.helper(host)
	if err != nil {
		return "", fmt.Errorf("%s: %w", host, err)
	}
	out, err := call(helper)
	if err != nil && strings.Contains(err.Error(), "not found") {
		helpers.Delete(host)
		if helper, err = c.helper(host); err != nil {
			return "", fmt.Errorf("%s: %w", host, err)
		}
		out, err = call(helper)
	}
	return out, err
}
