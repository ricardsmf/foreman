package main

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/creack/pty"
)

// foreman rex-plugin is a Rex block plugin: Rex runs it, from rex.plugin in init.lua, and it
// offers the board and the queue as block types of their own, each running foreman in a pty.
// Rex documents none of this protocol yet; it was read off Rex 1.1.0-snapshot.3518. README's
// "Rex block plugin" section says what each message carries.

const (
	pluginCreator  = "com.ricardsmf.foreman"
	frameInput     = 1
	frameResize    = 2
	dataHelloFrame = 1
)

// pluginKeys are the block actions that are a key pressed in foreman.
var pluginKeys = []struct{ name, title, keys string }{
	{"refresh", "Foreman: Refresh", "\x12"},
	{"toggle_side", "Foreman: Show One Side / Both", "\x1a"},
	{"switch_side", "Foreman: Switch Board / Queue", "\x0c"},
}

type pluginSettings struct {
	// Command runs in place of foreman through the login shell, for a test or another install.
	Command []string `json:"command"`
	Cwd     string   `json:"cwd"`
}

type pluginMsg struct {
	Type         string          `json:"type"`
	ID           *uint64         `json:"id,omitempty"`
	APIRevision  int             `json:"api_revision"`
	DataEndpoint string          `json:"data_endpoint"`
	Settings     json.RawMessage `json:"settings"`
	BlockID      string          `json:"block_id"`
	Flavor       string          `json:"flavor"`
	Method       string          `json:"method"`
	Seq          uint64          `json:"seq"`
	Token        string          `json:"token"`
	Size         struct {
		Columns uint16 `json:"columns"`
		Rows    uint16 `json:"rows"`
	} `json:"size"`
	Env []string `json:"env"`
}

type rexPlugin struct {
	out      io.Writer
	outMu    sync.Mutex
	endpoint string
	settings pluginSettings
	self     string // the foreman binary the blocks run

	mu      sync.Mutex
	flavors map[string]string // block ID: flavor
	blocks  map[string]*pluginBlock
}

func runRexPlugin() error {
	pipes := strings.Split(os.Getenv("REX_PLUGIN_PIPES"), ",")
	if len(pipes) != 2 {
		return errors.New("foreman rex-plugin is run by Rex: declare it with rex.plugin in ~/.config/rex/init.lua")
	}
	rfd, err1 := strconv.Atoi(pipes[0])
	wfd, err2 := strconv.Atoi(pipes[1])
	if err := errors.Join(err1, err2); err != nil {
		return fmt.Errorf("REX_PLUGIN_PIPES: %w", err)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	os.Unsetenv("REX_PLUGIN_PIPES")
	p := newRexPlugin(os.NewFile(uintptr(wfd), "rex-out"), self)
	return p.serve(os.NewFile(uintptr(rfd), "rex-in"))
}

func newRexPlugin(out io.Writer, self string) *rexPlugin {
	return &rexPlugin{out: out, self: self, flavors: map[string]string{}, blocks: map[string]*pluginBlock{}}
}

func (p *rexPlugin) serve(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var m pluginMsg
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			fmt.Fprintf(os.Stderr, "foreman rex-plugin: unreadable message: %v\n", err)
			continue
		}
		if p.handle(m) {
			return nil
		}
	}
	return sc.Err()
}

func (p *rexPlugin) send(v any) {
	b, _ := json.Marshal(v)
	p.outMu.Lock()
	defer p.outMu.Unlock()
	p.out.Write(append(b, '\n'))
}

func (p *rexPlugin) reply(m pluginMsg, err error) {
	if m.ID == nil {
		return
	}
	if err != nil {
		p.send(map[string]any{"type": "reply", "id": *m.ID, "error": map[string]string{"code": "failed", "message": err.Error()}})
		return
	}
	p.send(map[string]any{"type": "reply", "id": *m.ID, "result": map[string]any{}})
}

// handle answers one message, and reports whether the plugin should exit.
func (p *rexPlugin) handle(m pluginMsg) bool {
	switch m.Type {
	case "hello":
		p.endpoint = m.DataEndpoint
		if len(m.Settings) > 0 {
			json.Unmarshal(m.Settings, &p.settings)
		}
		p.send(pluginWelcome(m.APIRevision))
	case "block.create", "block.restore":
		p.mu.Lock()
		p.flavors[m.BlockID] = m.Flavor
		p.mu.Unlock()
		p.reply(m, nil)
	case "block.event":
		// Unacked events make Rex take the block for stuck and restart the plugin.
		p.send(map[string]any{"type": "ack", "block_id": m.BlockID, "seq": m.Seq})
	case "terminal.open":
		p.reply(m, p.openTerminal(m))
	case "block.call":
		p.reply(m, p.call(m.BlockID, m.Method))
	case "block.close":
		p.mu.Lock()
		b := p.blocks[m.BlockID]
		delete(p.blocks, m.BlockID)
		delete(p.flavors, m.BlockID)
		p.mu.Unlock()
		if b != nil {
			b.hangup()
		}
		p.reply(m, nil)
	case "shutdown":
		p.mu.Lock()
		for _, b := range p.blocks {
			b.hangup()
		}
		p.mu.Unlock()
		p.send(map[string]any{"type": "bye"})
		return true
	default:
		p.reply(m, nil)
	}
	return false
}

func pluginWelcome(apiRevision int) map[string]any {
	methods := map[string]any{}
	action := func(name, title, desc string) {
		methods[name] = map[string]any{
			"description":   desc,
			"input_schema":  map[string]any{"type": "object"},
			"output_schema": map[string]any{"type": "object"},
			"actions":       []any{map[string]any{"name": name, "title": title, "category": "Foreman"}},
		}
	}
	for _, k := range pluginKeys {
		action(k.name, k.title, strings.TrimPrefix(k.title, "Foreman: ")+".")
	}
	action("restart", "Foreman: Restart", "Stop foreman and start it again in the same pane.")
	flavor := func(name, title, desc string) map[string]any {
		return map[string]any{"name": name, "flavor": pluginCreator + "." + name, "title": title, "description": desc, "ui": []string{"terminal"}}
	}
	return map[string]any{
		"type": "welcome", "api_revision": apiRevision, "version": "foreman",
		"creators": []any{map[string]any{
			"name": pluginCreator, "title": "Foreman", "description": "foreman's Jira board and agent queue.",
			"flavors": []any{
				flavor("board", "Foreman", "foreman's board beside its queue."),
				flavor("queue", "Foreman Queue", "foreman's agent queue alone."),
			},
			"api": map[string]any{"methods": methods},
		}},
	}
}

func (p *rexPlugin) call(blockID, method string) error {
	p.mu.Lock()
	b := p.blocks[blockID]
	p.mu.Unlock()
	if b == nil {
		return errors.New("foreman isn't running in this block; press a key in it to start it")
	}
	if method == "restart" {
		b.restart()
		return nil
	}
	for _, k := range pluginKeys {
		if k.name == method {
			return b.typeKeys([]byte(k.keys))
		}
	}
	return fmt.Errorf("no method %q", method)
}

// openTerminal connects the block's terminal stream, which Rex asks for when the block first
// gets a size and again after a key in a block whose program ended.
func (p *rexPlugin) openTerminal(m pluginMsg) error {
	token, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(m.Token, "="))
	if err != nil {
		return fmt.Errorf("terminal token: %w", err)
	}
	conn, err := net.Dial("unix", p.endpoint)
	if err != nil {
		return err
	}
	if _, err := conn.Write(append([]byte{dataHelloFrame}, token...)); err != nil {
		conn.Close()
		return err
	}
	p.mu.Lock()
	argv := p.command(p.flavors[m.BlockID])
	old := p.blocks[m.BlockID]
	b := &pluginBlock{
		plugin: p, id: m.BlockID, conn: conn, argv: argv, dir: p.dir(),
		env:  append(os.Environ(), m.Env...),
		size: pty.Winsize{Cols: max(m.Size.Columns, 1), Rows: max(m.Size.Rows, 1)},
	}
	p.blocks[m.BlockID] = b
	p.mu.Unlock()
	if old != nil {
		old.hangup()
	}
	if err := b.spawn(); err != nil {
		conn.Close()
		return err
	}
	go b.readFrames()
	return nil
}

// command runs foreman through the login shell, whose PATH has what foreman runs (git, gh, rex,
// the agents) and the server's own lacks. The program is named in the environment, not quoted
// into the command line.
func (p *rexPlugin) command(flavor string) []string {
	args := ""
	if flavor == "queue" {
		args = " queue"
	}
	prog := `exec "$FOREMAN_PLUGIN_PROGRAM"`
	if len(p.settings.Command) > 0 {
		prog = "exec " + shellQuoteAll(p.settings.Command)
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	return []string{sh, "-lc", prog + args}
}

func (p *rexPlugin) dir() string {
	home, _ := os.UserHomeDir()
	switch d := p.settings.Cwd; {
	case d == "":
		return home
	case d == "~" || strings.HasPrefix(d, "~/"):
		return home + d[1:]
	default:
		return d
	}
}

func shellQuoteAll(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

type pluginBlock struct {
	plugin *rexPlugin
	id     string
	conn   net.Conn
	argv   []string
	dir    string
	env    []string

	mu         sync.Mutex
	size       pty.Winsize
	ptmx       *os.File
	cmd        *exec.Cmd
	restarting bool
	closed     bool
}

func (b *pluginBlock) spawn() error {
	cmd := exec.Command(b.argv[0], b.argv[1:]...)
	cmd.Dir = b.dir
	cmd.Env = append(b.env, "FOREMAN_PLUGIN_PROGRAM="+b.plugin.self)
	b.mu.Lock()
	defer b.mu.Unlock()
	ptmx, err := pty.StartWithSize(cmd, &b.size)
	if err != nil {
		return err
	}
	b.ptmx, b.cmd = ptmx, cmd
	go b.pumpOutput(cmd, ptmx)
	return nil
}

// pumpOutput copies the program's output to Rex until it exits. A restart starts it again on the
// same stream; otherwise the stream ends, and Rex offers a key to open a new one.
func (b *pluginBlock) pumpOutput(cmd *exec.Cmd, ptmx *os.File) {
	io.Copy(b.conn, ptmx)
	cmd.Wait()
	ptmx.Close()
	b.mu.Lock()
	again := b.restarting && !b.closed
	b.restarting = false
	b.mu.Unlock()
	if again {
		b.conn.Write([]byte("\x1b[0m\x1b[2J\x1b[H"))
		if err := b.spawn(); err == nil {
			return
		}
	}
	b.end()
}

// readFrames takes what Rex sends on the stream: [type u8][length u32 BE][payload].
func (b *pluginBlock) readFrames() {
	r := bufio.NewReader(b.conn)
	var head [5]byte
	for {
		if _, err := io.ReadFull(r, head[:]); err != nil {
			break
		}
		payload := make([]byte, binary.BigEndian.Uint32(head[1:]))
		if _, err := io.ReadFull(r, payload); err != nil {
			break
		}
		switch head[0] {
		case frameInput:
			b.typeKeys(payload)
		case frameResize:
			if len(payload) >= 8 {
				b.resize(binary.BigEndian.Uint32(payload), binary.BigEndian.Uint32(payload[4:]))
			}
		}
	}
	b.hangup()
}

func (b *pluginBlock) typeKeys(keys []byte) error {
	b.mu.Lock()
	ptmx := b.ptmx
	b.mu.Unlock()
	if ptmx == nil {
		return errors.New("foreman isn't running in this block")
	}
	_, err := ptmx.Write(keys)
	return err
}

func (b *pluginBlock) resize(cols, rows uint32) {
	if cols == 0 || rows == 0 || cols > 0xffff || rows > 0xffff {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.size = pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}
	if b.ptmx != nil {
		pty.Setsize(b.ptmx, &b.size)
	}
}

func (b *pluginBlock) signal() {
	if b.cmd != nil && b.cmd.Process != nil {
		b.cmd.Process.Signal(syscall.SIGHUP)
	}
}

func (b *pluginBlock) restart() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.restarting = true
	b.signal()
}

func (b *pluginBlock) hangup() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.signal()
}

func (b *pluginBlock) end() {
	b.conn.Close()
	p := b.plugin
	p.mu.Lock()
	if p.blocks[b.id] == b {
		delete(p.blocks, b.id)
	}
	p.mu.Unlock()
}
