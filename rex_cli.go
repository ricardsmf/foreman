package main

// rexCLI is Rex through its command line: the only place foreman runs `rex`.

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type rexCLI struct{}

// attachLua attaches the script to a session: without it, listing another session's blocks gives
// none and the session looks as if no agent were running there.
const attachLua = `
local function attach(id)
  pcall(rex.session.attach, { session_id = id })
end
`

// portsLua turns a terminal's ports reply, or its ports_changed event, into the list foreman keeps:
// each TCP port with its address and the name of the program that holds it, a script's before its
// interpreter's. A server from before terminals listed their ports gives none.
const portsLua = `
local function ports(reply)
  local names, out = {}, {}
  for _, p in ipairs(reply.processes or {}) do
    local name = p.script or p.argv0 or p.name or ""
    names[p.pid] = (name:match("([^/]+)$") or name):gsub("^%-", "")
  end
  for _, p in ipairs(reply.ports or {}) do
    if p.protocol == "tcp" then
      table.insert(out, {port = p.port, address = p.address or "", process = names[p.pid or 0] or ""})
    end
  end
  return out
end
`

// sessionsScript returns every session with its panes: each one's label, whether it is placed, the
// records its programs report over OSC 7501 (Claude Code reports working, blocked, done…), and
// the ports its programs listen on.
const sessionsScript = attachLua + portsLua + `
local out = {}
local list = rex.call("session.list")
for _, s in ipairs((list or {}).sessions or {}) do
  attach(s.session_id)
  local panes = {}
  local blocks = rex.call("session.list_blocks", {session_id = s.session_id})
  for _, b in ipairs((blocks or {}).blocks or {}) do
    local pane = {id = b.block_id, label = b.label or "", placed = b.placement == "placed", records = {}}
    local ok, st = pcall(rex.call, "block.method", {session_id = s.session_id, block_id = b.block_id, method = "program_status"})
    if ok and st then
      for _, r in ipairs(st.records or {}) do
        table.insert(pane.records, {id = r.id or "", state = r.state or "", kind = r.kind or "", msg = r.msg or "", at = r.updated_at or ""})
      end
    end
    local okq, q = pcall(rex.call, "block.method", {session_id = s.session_id, block_id = b.block_id, method = "ports"})
    pane.ports = okq and q and ports(q) or {}
    table.insert(panes, pane)
  end
  table.insert(out, {id = s.session_id, label = s.label, panes = panes})
end
return out
`

// sessions lists this machine's sessions and every agent host's, a host's with their IDs
// qualified (hostSession). A host that doesn't answer keeps the sessions it last listed and is
// marked unreachable, so its agents don't read as closed.
func (c rexCLI) sessions() ([]rexSession, error) {
	var hosts []rexSession
	var wg sync.WaitGroup
	wg.Go(func() { hosts = listHosts(0) })
	local, err := c.listOn("")
	wg.Wait()
	if err != nil {
		return nil, err
	}
	return append(local, hosts...), nil
}

// hostListTimeout bounds a host's listing: one that doesn't answer is unreachable, not a wait.
const hostListTimeout = "5s"

func (rexCLI) listOn(host string) ([]rexSession, error) {
	args := []string{"do", "--all", "-e", sessionsScript, "--json"}
	if host != "" {
		args = append([]string{"--timeout", hostListTimeout}, args...)
	}
	// --all: otherwise rex do hears only the session this pane is in, and listing another
	// session's blocks fails.
	out, err := sh("", "rex", rexOn(host, args...)...)
	if err != nil {
		return nil, err
	}
	sessions, err := decodeSessions(out)
	for n := range sessions {
		sessions[n].ID = hostSession(host, sessions[n].ID)
	}
	return sessions, err
}

// rexOn is rex's arguments for host's server; "" is this machine's.
func rexOn(host string, args ...string) []string {
	if host == "" {
		return args
	}
	return append([]string{"-S", host}, args...)
}

// decodeSessions reads what sessionsScript returns.
func decodeSessions(out string) ([]rexSession, error) {
	type pane struct {
		ID      string          `json:"id"`
		Label   string          `json:"label"`
		Placed  bool            `json:"placed"`
		Records json.RawMessage `json:"records"`
		Ports   json.RawMessage `json:"ports"`
	}
	var raw []struct {
		ID    string          `json:"id"`
		Label string          `json:"label"`
		Panes json.RawMessage `json:"panes"`
	}
	if strings.TrimSpace(out) == "{}" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}
	sessions := make([]rexSession, 0, len(raw))
	for _, r := range raw {
		s := rexSession{ID: r.ID, Label: r.Label}
		for _, p := range luaList[pane](r.Panes) {
			rp := rexPane{ID: p.ID, Label: p.Label, Placed: p.Placed, Ports: luaList[rexPort](p.Ports)}
			for _, w := range luaList[wireRecord](p.Records) {
				rp.Records = append(rp.Records, w.record())
			}
			s.Panes = append(s.Panes, rp)
		}
		sessions = append(sessions, s)
	}
	return sessions, nil
}

// sessionEnv sets REX_SESSION to the session the pane is in, then runs the command it is given.
// Rex gives a pane its block alone, and the session's ID exists only once the session does, so
// the pane asks for it. Without Rex's answer the command runs all the same.
const sessionEnv = `s=$("${REX_BIN_DIR:+$REX_BIN_DIR/}rex" --timeout 3s whoami --json 2>/dev/null |
  sed -n 's/.*"session_id": *"\(session:[^"]*\)".*/\1/p' | head -n 1)
[ -n "$s" ] && export REX_SESSION="$s"
exec "$@"`

// inSession is the command run with REX_SESSION set: with REX_BLOCK, which Rex sets, it names the
// agent's pane to a tool that shows the pane's Rex status or goes to it.
func inSession(cmd []string) []string {
	if len(cmd) == 0 {
		return cmd
	}
	return append([]string{"/bin/sh", "-c", sessionEnv, "sh"}, cmd...)
}

func (rexCLI) newSession(host, label, cwd, window string, cmd []string) (id, block string, err error) {
	// `rex new` starts the session in the background; the app stays where it is.
	args := append([]string{"new", label, "--json", "--cwd", cwd, "--window", window, "--"}, inSession(cmd)...)
	out, err := sh("", "rex", rexOn(host, args...)...)
	if err != nil {
		return "", "", err
	}
	// The ID, not the label: an agent may rename its session to describe the work.
	var made struct {
		ID      string `json:"session_id"`
		Windows []struct {
			Blocks []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if json.Unmarshal([]byte(out), &made) != nil || made.ID == "" {
		return hostSession(host, label), "", nil
	}
	if len(made.Windows) > 0 && len(made.Windows[0].Blocks) > 0 {
		block = made.Windows[0].Blocks[0]
	}
	return hostSession(host, made.ID), block, nil
}

// call runs a method of Rex's API with args as its JSON object, and decodes the result into out
// unless it is nil.
func (rexCLI) call(method string, args map[string]any, out any) error {
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	res, err := sh("", "rex", "api", "call", method, string(b))
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal([]byte(res), out)
}

func (c rexCLI) createSession(label, window string, layout rexLayout) (string, error) {
	var made struct {
		ID string `json:"session_id"`
	}
	err := c.call("session.create", map[string]any{
		"label":           label,
		"initial_windows": []map[string]any{{"window_label": window, "layout": layout}},
	}, &made)
	if err == nil && made.ID == "" {
		err = fmt.Errorf("Rex made the session %s without saying its ID", label)
	}
	return made.ID, err
}

func (rexCLI) kill(session string) error {
	host, id := splitSession(session)
	_, err := sh("", "rex", rexOn(host, "kill", id)...)
	return err
}

func (rexCLI) move(session, after string) error {
	host, id := splitSession(session)
	afterHost, afterID := splitSession(after)
	if host != afterHost {
		// The sidebar orders each server's sessions apart.
		return nil
	}
	_, err := sh("", "rex", rexOn(host, "session", "move", id, "--after", afterID)...)
	return err
}

// rexClient is a client "rex client ls --json" lists.
type rexClient struct {
	ID   string `json:"client_id"`
	Info struct {
		Kind  string `json:"kind"`
		Label string `json:"label"`
	} `json:"info"`
	Principal struct {
		Transport string `json:"transport"`
	} `json:"principal"`
	ConnectedAt time.Time `json:"connected_at"`
}

// pickApp chooses the Rex app to switch sessions in. Rex picks one only when exactly one app is
// connected, so with a phone connected too, prefer the app on this machine (a unix socket), then
// the latest to connect.
func pickApp(clients []rexClient) (string, error) {
	var best *rexClient
	for i := range clients {
		c := &clients[i]
		if c.Info.Kind != "app" {
			continue
		}
		if best == nil {
			best = c
			continue
		}
		local, bestLocal := c.Principal.Transport == "unix", best.Principal.Transport == "unix"
		if local != bestLocal {
			if local {
				best = c
			}
			continue
		}
		if c.ConnectedAt.After(best.ConnectedAt) {
			best = c
		}
	}
	if best == nil {
		return "", fmt.Errorf("no Rex app is connected")
	}
	return best.ID, nil
}

// clientsOn lists the clients connected to host's server.
func clientsOn(host string) ([]rexClient, error) {
	out, err := sh("", "rex", rexOn(host, "client", "ls", "--json")...)
	if err != nil {
		return nil, err
	}
	var data struct {
		Clients []rexClient `json:"clients"`
	}
	err = json.Unmarshal([]byte(out), &data)
	return data.Clients, err
}

// appOn is the client on host's server that is the app pickApp picks here: the one with its label,
// since on another server no app connects over a unix socket.
func appOn(host string) (string, error) {
	here, err := clientsOn("")
	if err != nil {
		return "", err
	}
	app, err := pickApp(here)
	if err != nil || host == "" {
		return app, err
	}
	label := ""
	for _, c := range here {
		if c.ID == app {
			label = c.Info.Label
		}
	}
	there, err := clientsOn(host)
	if err != nil {
		return "", err
	}
	for _, c := range there {
		if c.Info.Kind == "app" && label != "" && c.Info.Label == label {
			return c.ID, nil
		}
	}
	return "", fmt.Errorf("the Rex app here isn't connected to %s", host)
}

func (rexCLI) show(target string) error {
	host, session := splitSession(target)
	client, err := appOn(host)
	if err != nil {
		return err
	}
	script := fmt.Sprintf(`
for _, s in ipairs(rex.call("session.list").sessions or {}) do
  if s.session_id == %[1]s or s.label == %[1]s then
    rex.client.queue("session.select", {session_id = s.session_id})
    return s.session_id
  end
end
error("no session " .. %[1]s, 0)
`, strconv.Quote(session))
	_, err = sh("", "rex", rexOn(host, "-C", client, "do", "-e", script)...)
	return err
}

func (rexCLI) capture(target, block string, unwrap bool) (string, error) {
	host, session := splitSession(target)
	args := []string{"capture", "-s", session}
	if block != "" {
		args = append(args, "-b", block)
	}
	args = append(args, "--trim")
	if unwrap {
		args = append(args, "--unwrap")
	}
	return sh("", "rex", rexOn(host, args...)...)
}

func (rexCLI) submit(target, block, text string) error {
	host, session := splitSession(target)
	// --submit pastes and presses enter in one write, outside the paste, so the agent's editor
	// takes the enter as a key and nothing typed meanwhile lands between them. After --: a reply
	// that starts with a dash isn't a flag.
	_, err := sh("", "rex", rexOn(host, "send", "--submit", "-s", session, "-b", block, "--", text)...)
	return err
}

func (rexCLI) press(target, block, key string) error {
	host, session := splitSession(target)
	_, err := sh("", "rex", rexOn(host, "send-key", "-s", session, "-b", block, key)...)
	return err
}

func (rexCLI) split(block string, cmd []string) error {
	_, err := sh("", "rex", append([]string{"split", "-b", block, "--split", "right", "--"}, cmd...)...)
	return err
}

// eventsScript prints a line of JSON for each thing an agent's row shows that changed, in any
// session: a status with the record itself and a pane's ports with the list, so they need no
// reading back, and what closed or was renamed. What only a listing can show (a new session or
// pane, a program that exited) is a sync.
const eventsScript = portsLua + `
local function say(t) print(rex.json.encode(t)) end
rex.on("terminal.ports_changed", function(ctx, ev)
  say{e = "ports", session = ev.session_id, block = ev.block_id, ports = ports(ev)}
end)
rex.on("terminal.program_status_changed", function(ctx, ev)
  local r = ev.record or {}
  say{e = "status", session = ev.session_id, block = ev.block_id, id = ev.id or "",
      state = r.state or "", kind = r.kind or "", msg = r.msg or "", at = r.updated_at or ""}
end)
rex.on("terminal.program_status_removed", function(ctx, ev)
  say{e = "removed", session = ev.session_id, block = ev.block_id, ids = ev.ids or {}}
end)
rex.on("block_closed", function(ctx, ev) say{e = "closed", session = ev.session_id, block = ev.block_id} end)
rex.on("session_destroyed", function(ctx, ev) say{e = "gone", session = ev.session_id} end)
rex.on("session_label_changed", function(ctx, ev) say{e = "renamed", session = ev.session_id, label = ev.label} end)
for _, name in ipairs({"session_created", "block_created", "terminal.child_exited"}) do
  rex.on(name, function() say{e = "sync"} end)
end
say{e = "listening"}
`

func (rexCLI) events(ctx context.Context, each func(rexEvent)) error {
	cmd := exec.CommandContext(ctx, "rex", "do", "--all", "-e", eventsScript)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		var ev rexEvent
		// Rex's own lines about the script aren't JSON.
		if json.Unmarshal(lines.Bytes(), &ev) == nil && ev.Type != "" {
			each(ev)
		}
	}
	return cmd.Wait()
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
	out, err := sh("", "rex", "-S", host, "ls", "--json")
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
		out, err := sh("", "rex", "-S", host, "new", hostHelper, "--json", "--", "sh", "-c", helperScript, "sh", idle)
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

func (c rexCLI) hostRun(host, in string, argv []string, timeout time.Duration) (string, error) {
	run := func(session string, used bool) (string, error) {
		args, _ := json.Marshal(map[string]any{"argv": argv, "timeout": int(timeout.Seconds()), "used": used})
		wait := timeout + 30*time.Second
		return shInput(wait, string(args), "rex", "-S", host, "--timeout", wait.String(),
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
			return string(b), fmt.Errorf("%s: %s", host, errorLines(msg))
		}
		return string(b), fmt.Errorf("%s: %s exited %d", host, strings.Join(argv, " "), r.Code)
	}
	return string(b), nil
}

// hostCopy copies through rex cp, which opens a block of its own on the host and closes it.
func (rexCLI) hostCopy(host string, up bool, src, dst string) error {
	args := []string{"cp", "-r", src, host + ":" + dst}
	if !up {
		args = []string{"cp", "-r", host + ":" + src, dst}
	}
	_, err := shFor(hostCopyTimeout, "", "rex", args...)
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

// shInput is sh with input on the command's stdin.
func shInput(timeout time.Duration, input, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = 5 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("%s: timed out after %s", name, timeout)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return string(out), errors.New(errorLines(msg))
		}
		return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}
