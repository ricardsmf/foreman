package main

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeRexServer plays the Rex server's side of the plugin protocol: the control lines both ways, and
// the data socket that terminal.open points the plugin at.
type fakeRexServer struct {
	t      *testing.T
	toPlug *io.PipeWriter
	lines  chan map[string]any
	ln     net.Listener
	sock   string
}

func startPluginHost(t *testing.T, settings map[string]any) *fakeRexServer {
	t.Setenv("SHELL", "/bin/sh")
	dir, err := os.MkdirTemp("", "fp") // a unix socket path must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	f := &fakeRexServer{t: t, toPlug: inW, lines: make(chan map[string]any, 64), ln: ln, sock: sock}
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m map[string]any
			json.Unmarshal(sc.Bytes(), &m)
			f.lines <- m
		}
	}()
	p := newRexPlugin(outW, "/bin/false")
	go p.serve(inR)
	t.Cleanup(func() {
		f.send(map[string]any{"type": "shutdown", "grace_ms": 1000})
		inW.Close()
	})
	f.send(map[string]any{"type": "hello", "api_revision": 57, "data_endpoint": sock, "settings": settings})
	return f
}

func (f *fakeRexServer) send(m map[string]any) {
	b, _ := json.Marshal(m)
	f.toPlug.Write(append(b, '\n'))
}

func (f *fakeRexServer) next(typ string) map[string]any {
	f.t.Helper()
	for {
		select {
		case m := <-f.lines:
			if m["type"] == typ {
				return m
			}
		case <-time.After(5 * time.Second):
			f.t.Fatalf("no %s from the plugin", typ)
		}
	}
}

// stream reads a terminal stream's output until it holds want.
type stream struct {
	t    *testing.T
	conn net.Conn
	seen strings.Builder
}

func (s *stream) waitFor(want string) {
	s.t.Helper()
	s.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 4096)
	for !strings.Contains(s.seen.String(), want) {
		n, err := s.conn.Read(buf)
		s.seen.Write(buf[:n])
		if err != nil {
			s.t.Fatalf("stream ended before %q: %v; it had %q", want, err, s.seen.String())
		}
	}
	s.seen.Reset()
}

func (s *stream) frame(typ byte, payload []byte) {
	head := []byte{typ, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(head[1:], uint32(len(payload)))
	s.conn.Write(append(head, payload...))
}

func (f *fakeRexServer) openTerminal(id int, block string, cols, rows int) *stream {
	f.t.Helper()
	token := []byte("0123456789abcdef")
	f.send(map[string]any{
		"type": "terminal.open", "id": id, "block_id": block, "stream_id": 1,
		"token": base64.RawURLEncoding.EncodeToString(token),
		"size":  map[string]any{"columns": cols, "rows": rows}, "env": []string{"TERM=xterm-256color"},
	})
	conn, err := f.ln.Accept()
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { conn.Close() })
	hello := make([]byte, 17)
	if _, err := io.ReadFull(conn, hello); err != nil || hello[0] != 1 || string(hello[1:]) != string(token) {
		f.t.Fatalf("data hello = %q, %v", hello, err)
	}
	if r := f.next("reply"); r["error"] != nil {
		f.t.Fatalf("terminal.open failed: %v", r["error"])
	}
	return &stream{t: f.t, conn: conn}
}

func TestRexPluginWelcomeOffersBoardAndQueue(t *testing.T) {
	f := startPluginHost(t, nil)
	w := f.next("welcome")
	c := w["creators"].([]any)[0].(map[string]any)
	if c["name"] != pluginCreator {
		t.Fatalf("creator = %v", c["name"])
	}
	var flavors []string
	for _, fl := range c["flavors"].([]any) {
		flm := fl.(map[string]any)
		flavors = append(flavors, flm["flavor"].(string))
		if ui := flm["ui"].([]any); len(ui) != 1 || ui[0] != "terminal" {
			t.Fatalf("%v ui = %v", flm["flavor"], ui)
		}
	}
	if strings.Join(flavors, " ") != pluginCreator+".board "+pluginCreator+".queue" {
		t.Fatalf("flavors = %v", flavors)
	}
	methods := c["api"].(map[string]any)["methods"].(map[string]any)
	for _, m := range []string{"refresh", "toggle_side", "switch_side", "restart"} {
		if methods[m] == nil {
			t.Fatalf("no method %s in %v", m, methods)
		}
	}
}

func TestRexPluginAcksEvents(t *testing.T) {
	f := startPluginHost(t, nil)
	f.next("welcome")
	f.send(map[string]any{"type": "block.event", "block_id": "block:1", "seq": 7, "event": map[string]any{"type": "session_view_changed"}})
	if a := f.next("ack"); a["block_id"] != "block:1" || a["seq"] != float64(7) {
		t.Fatalf("ack = %v", a)
	}
}

func TestRexPluginCallWithoutProgram(t *testing.T) {
	f := startPluginHost(t, nil)
	f.next("welcome")
	f.send(map[string]any{"type": "block.call", "id": 3, "block_id": "block:1", "method": "refresh"})
	if r := f.next("reply"); r["error"] == nil {
		t.Fatalf("refresh with nothing running = %v, want an error", r)
	}
}

func TestRexPluginTerminal(t *testing.T) {
	// Prints its size at the start and after each line it reads, and the line itself.
	script := `stty size; echo ready; while read l; do echo "got $l"; stty size; done`
	f := startPluginHost(t, map[string]any{"command": []string{"/bin/sh", "-c", script}, "cwd": t.TempDir()})
	f.next("welcome")
	f.send(map[string]any{"type": "block.create", "id": 1, "block_id": "block:1", "flavor": "board"})
	f.next("reply")
	s := f.openTerminal(2, "block:1", 80, 24)
	s.waitFor("24 80")
	s.waitFor("ready")

	s.frame(frameInput, []byte("hello\r"))
	s.waitFor("got hello")

	size := make([]byte, 16)
	binary.BigEndian.PutUint32(size, 100)
	binary.BigEndian.PutUint32(size[4:], 30)
	s.frame(frameResize, size)
	s.frame(frameInput, []byte("again\r"))
	s.waitFor("30 100")

	// Refresh is ^r, which the tty echoes as ^R.
	f.send(map[string]any{"type": "block.call", "id": 3, "block_id": "block:1", "method": "refresh"})
	if r := f.next("reply"); r["error"] != nil {
		t.Fatalf("refresh = %v", r["error"])
	}
	s.waitFor("^R")

	// Restart starts the program again on the same stream, at the size it had.
	f.send(map[string]any{"type": "block.call", "id": 4, "block_id": "block:1", "method": "restart"})
	f.next("reply")
	s.waitFor("30 100")
	s.waitFor("ready")
}

func TestRexPluginQueueFlavorRunsQueue(t *testing.T) {
	f := startPluginHost(t, map[string]any{"command": []string{"/bin/echo", "args:"}})
	f.next("welcome")
	f.send(map[string]any{"type": "block.restore", "id": 1, "block_id": "block:q", "flavor": "queue"})
	f.next("reply")
	s := f.openTerminal(2, "block:q", 80, 24)
	s.waitFor("args: queue")
}

func TestRexPluginNeedsRex(t *testing.T) {
	t.Setenv("REX_PLUGIN_PIPES", "")
	if err := runRexPlugin(); err == nil || !strings.Contains(err.Error(), "rex.plugin") {
		t.Fatalf("runRexPlugin outside Rex = %v", err)
	}
}
