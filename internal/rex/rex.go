package rex

// Rex as foreman sees it: the open sessions, their panes and the status each pane's program
// reports. An agent is one pane of its session, the one Rex made at dispatch, so its state is that
// pane's, whatever else runs beside it. Every call to Rex goes through rexAPI.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"foreman/internal/git"
	"foreman/internal/state"
)

// A Record is one status a program reported over OSC 7501.
type Record struct {
	ID    string // "" for the program's own record, a path for one of its workers'
	State string
	Kind  string // with blocked, what it waits for: permission, question or auth
	Msg   string
	At    time.Time
}

// A Pane is a terminal of a session, with what its program reports and the ports its programs
// listen on.
type Pane struct {
	ID, Label string
	Placed    bool // in a window, rather than detached
	Records   []Record
	Ports     []Port
}

// A Port is a TCP port a program in a terminal listens on, such as a dev server an agent
// started there.
type Port struct {
	Port int    `json:"port"`
	Addr string `json:"address"`
	Proc string `json:"process"` // the program that holds it, by name: vite, python3
}

// local is whether localhost reaches the port: a socket on loopback or on every interface.
func (p Port) local() bool {
	ip, err := netip.ParseAddr(p.Addr)
	return err != nil || ip.IsLoopback() || ip.IsUnspecified()
}

// Url is where a browser on this machine opens the port.
func (p Port) Url() string {
	host := "localhost"
	if !p.local() {
		host = p.Addr
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(p.Port))
}

// SessionPorts are the ports the programs in the panes listen on, lowest first, one entry a port
// number: a server on both 127.0.0.1 and ::1 is one thing to open. Claude Code's own aren't among
// them: every one listens on a loopback port that answers a browser 404.
func SessionPorts(panes []Pane) []Port {
	var out []Port
	for _, p := range panes {
		for _, port := range p.Ports {
			if port.Proc == "claude" {
				continue
			}
			n := slices.IndexFunc(out, func(o Port) bool { return o.Port == port.Port })
			switch {
			case n < 0:
				out = append(out, port)
			case !out[n].local() && port.local():
				out[n] = port
			}
		}
	}
	slices.SortFunc(out, func(a, b Port) int { return a.Port - b.Port })
	return out
}

// A Session is an open Rex session. State, Kind, Msg and Block describe its agent's pane, once
// ResolveAgents or on has picked it: the most urgent state the pane's program reports ("open" when
// it reports none), what a blocked one waits for, and what it says it is doing. Ports are every
// pane's: a server started in a shell split beside the agent serves the same worktree.
type Session struct {
	ID, Label string
	State     string
	Msg       string
	Kind      string
	Block     string
	Panes     []Pane
	Ports     []Port
}

// agentPane is the pane the session's agent runs in: the recorded one while it is open, else the
// oldest placed pane whose program reports a status, else the oldest placed pane. Oldest, since a
// pane split beside the agent later (a shell, a fork of its conversation) isn't it; Rex's IDs
// sort by age.
func (s Session) agentPane(recorded string) string {
	var reporting, first string
	for _, p := range s.Panes {
		if p.ID == recorded && recorded != "" {
			return p.ID
		}
		if !p.Placed {
			continue
		}
		if len(p.Records) > 0 && (reporting == "" || p.ID < reporting) {
			reporting = p.ID
		}
		if first == "" || p.ID < first {
			first = p.ID
		}
	}
	return cmp.Or(reporting, first)
}

// on is the session with block as its agent's pane. A session listed without its panes stays as
// it is.
func (s Session) on(block string) Session {
	if len(s.Panes) == 0 {
		return s
	}
	s.Block, s.State, s.Kind, s.Msg = block, "open", "", ""
	n := slices.IndexFunc(s.Panes, func(p Pane) bool { return p.ID == block })
	if n < 0 {
		s.Block = ""
		return s
	}
	var states []string
	for _, r := range s.Panes[n].Records {
		states = append(states, r.State)
	}
	s.State = mostUrgent(states)
	if r := slices.Index(states, s.State); r >= 0 {
		s.Kind, s.Msg = s.Panes[n].Records[r].Kind, s.Panes[n].Records[r].Msg
	}
	return s
}

// ResolveAgents gives each session its agent's pane: the one recorded for it in panes, by session
// ID, else the one agentPane picks.
func ResolveAgents(sessions []Session, panes map[string]string) []Session {
	out := make([]Session, len(sessions))
	for n, s := range sessions {
		s.Ports = SessionPorts(s.Panes)
		out[n] = s.on(s.agentPane(panes[s.ID]))
		// A session with no pane left is still open.
		if out[n].State == "" {
			out[n].State = "open"
		}
	}
	return out
}

func mostUrgent(states []string) string {
	for _, want := range []string{"blocked", "error", "working", "done", "idle"} {
		for _, s := range states {
			if s == want {
				return want
			}
		}
	}
	return "open"
}

// A Layout is a window's panes as Rex's API takes them.
type Layout map[string]any

// PaneLayout is one terminal running cmd in cwd.
func PaneLayout(label, cwd string, cmd []string) Layout {
	return Layout{"block": map[string]any{
		"flavor":  "com.superlogical.terminal.shell",
		"label":   label,
		"options": map[string]any{"command": cmd, "cwd": cwd},
	}}
}

// BlockLayout is a window of one block of the flavor, a type a plugin or the config declared.
func BlockLayout(label, flavor string) Layout {
	return Layout{"block": map[string]any{"flavor": flavor, "label": label}}
}

// rexAPI is everything foreman asks of Rex. Sessions are given by ID or label, panes by ID.
type rexAPI interface {
	// Sessions lists the open sessions with their panes; no agent's pane is picked yet.
	Sessions() ([]Session, error)
	// NewSession starts cmd in a background session on host ("" for this machine), and returns its
	// ID, qualified with the host (HostSession), and its pane's.
	NewSession(host, label, cwd, window string, cmd []string) (id, block string, err error)
	// CreateSession makes a session with one window laid out as layout.
	CreateSession(label, window string, layout Layout) (id string, err error)
	// Flavors lists the types of block this machine's server can make.
	Flavors() ([]string, error)
	Kill(session string) error
	// Move puts session right after another in Rex's session order, which the sidebar shows.
	Move(session, after string) error
	// Show brings the session up in the Rex app, as cmd+s would.
	Show(session string) error
	// Capture is the pane's text, scrollback included; without a block, the focused pane's.
	Capture(session, block string, unwrap bool) (string, error)
	// Submit pastes text into the pane and presses enter, as one piece of input; press presses a
	// key there.
	Submit(session, block, text string) error
	Press(session, block, key string) error
	// Split starts cmd in a new pane right of block.
	Split(block string, cmd []string) error
	// Events calls each for every event until the stream ends or ctx does.
	Events(ctx context.Context, each func(Event)) error
	// HostRun runs argv on an agent host and returns what it printed, stdout and stderr together;
	// a non-zero exit is an error carrying that output. It runs in session in, an agent's there by
	// its ID on the host, else in the helper session foreman opens there for it.
	HostRun(host, in string, argv []string, timeout time.Duration) (string, error)
	// HostCopy copies a file or a directory to the host (up) or from it, whole.
	HostCopy(host string, up bool, src, dst string) error
	// ListOn lists the sessions on host's server alone, their IDs qualified (HostSession).
	ListOn(host string) ([]Session, error)
}

// A session of another machine's Rex server, an agent host's, has its ID qualified with the host:
// HOST/ID. Every call about a session goes to the server its ID names.

// HostSession is a session's ID as foreman keeps it: a host's is qualified with the host.
func HostSession(host, id string) string {
	if host == "" || id == "" {
		return id
	}
	return host + "/" + id
}

// SplitSession is the host a session is on, "" for this machine, and its ID there.
func SplitSession(id string) (host, session string) {
	if h, s, ok := strings.Cut(id, "/"); ok && h != "" {
		return h, s
	}
	return "", id
}

// SessionsOn is the sessions on host, "" for this machine.
func SessionsOn(sessions []Session, host string) []Session {
	var out []Session
	for _, s := range sessions {
		if h, _ := SplitSession(s.ID); h == host {
			out = append(out, s)
		}
	}
	return out
}

// Client is the Rex foreman talks to; tests put a fake here.
var Client rexAPI = rexCLI{}

// A Event is something that changed in Rex, as the listener reports it.
type Event struct {
	// Type is listening (the stream started), status (a pane's program reported), removed (records
	// went), ports (what a pane's programs listen on changed), closed (a pane), gone (a session),
	// renamed (a session), sync (something only a listing shows: a new session or pane, a program
	// that exited) or down (the stream ended).
	Type    string          `json:"e"`
	Session string          `json:"session"`
	Block   string          `json:"block"`
	Label   string          `json:"label"`
	IDs     json.RawMessage `json:"ids"`
	Ports   json.RawMessage `json:"ports"`
	WireRecord
}

// WireRecord is a status record as Rex's JSON gives it.
type WireRecord struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Kind  string `json:"kind"`
	Msg   string `json:"msg"`
	At    string `json:"at"`
}

func (w WireRecord) record() Record {
	at, _ := time.Parse(time.RFC3339Nano, w.At)
	return Record{ID: w.ID, State: w.State, Kind: w.Kind, Msg: w.Msg, At: at}
}

// luaList decodes a list from a Lua script: a table with no entries encodes as {} rather than [],
// which decodes to none.
func luaList[T any](raw json.RawMessage) []T {
	var out []T
	_ = json.Unmarshal(raw, &out)
	return out
}

// A Picture is the open sessions as Rex's events last left them. It is live while the event
// stream runs and a listing has filled it; otherwise the sessions have to be listed.
type Picture struct {
	mu       sync.Mutex
	live     bool
	sessions []Session
}

// Following is the picture this process keeps, when it follows Rex's events: the board and the queue.
var Following atomic.Pointer[Picture]

func (p *Picture) Set(sessions []Session, live bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessions, p.live = sessions, live
}

// Snapshot is a copy of the sessions, and whether the picture is live.
func (p *Picture) Snapshot() ([]Session, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Session, len(p.sessions))
	for n, s := range p.sessions {
		s.Panes = slices.Clone(s.Panes)
		for i := range s.Panes {
			s.Panes[i].Records = slices.Clone(s.Panes[i].Records)
		}
		out[n] = s
	}
	return out, p.live
}

// Apply brings the picture up to date with an event. changed is whether anything an agent's row
// shows is different; resync is whether only a listing can tell what the event did.
func (p *Picture) Apply(ev Event) (changed, resync bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := slices.IndexFunc(p.sessions, func(s Session) bool { return s.ID == ev.Session })
	switch ev.Type {
	case "gone":
		if s >= 0 {
			p.sessions = slices.Delete(p.sessions, s, s+1)
		}
		return s >= 0, false
	case "renamed":
		if s < 0 {
			return false, true
		}
		changed = p.sessions[s].Label != ev.Label
		p.sessions[s].Label = ev.Label
		return changed, false
	case "closed", "status", "removed", "ports":
	default:
		return false, true
	}
	if s < 0 {
		// A session newer than the last listing; one already gone has nothing to close.
		return false, ev.Type == "status"
	}
	panes := p.sessions[s].Panes
	b := slices.IndexFunc(panes, func(p Pane) bool { return p.ID == ev.Block })
	if b < 0 {
		return false, ev.Type == "status"
	}
	switch ev.Type {
	case "closed":
		p.sessions[s].Panes = slices.Delete(panes, b, b+1)
		return true, false
	case "removed":
		ids := luaList[string](ev.IDs)
		before := len(panes[b].Records)
		panes[b].Records = slices.DeleteFunc(panes[b].Records, func(r Record) bool { return slices.Contains(ids, r.ID) })
		return len(panes[b].Records) != before, false
	case "ports":
		now := luaList[Port](ev.Ports)
		changed = !slices.Equal(panes[b].Ports, now)
		panes[b].Ports = now
		return changed, false
	}
	now := ev.record()
	r := slices.IndexFunc(panes[b].Records, func(r Record) bool { return r.ID == now.ID })
	if r < 0 {
		panes[b].Records = append(panes[b].Records, now)
		return true, false
	}
	was := panes[b].Records[r]
	// An event from before the last listing, read after it: the listing is newer.
	if !now.At.IsZero() && now.At.Before(was.At) {
		return false, false
	}
	panes[b].Records[r] = now
	return was.State != now.State || was.Kind != now.Kind || was.Msg != now.Msg, false
}

const (
	// sessionsFallback is how often the picture is listed anew while events arrive, in case one was missed.
	sessionsFallback = 15 * time.Second
	// A program that redraws its status line reports in bursts: one redraw answers them all.
	rexEventSettle = 300 * time.Millisecond
	rexEventsRetry = 10 * time.Second
)

// EventMsg says the sessions changed: read them now rather than at the next tick.
type EventMsg struct{}

// Follow keeps this process's picture of Rex from its events until ctx ends, calling changed
// after each burst of them. A status report is applied as it arrives, with no call to Rex; a new
// session or pane takes a listing, as does the start of the stream. A stream that ends is started
// again, and until it is back the sessions are listed on every read.
func Follow(ctx context.Context, changed func()) {
	p := &Picture{}
	Following.Store(p)
	defer Following.Store(nil)
	events := make(chan Event, 256)
	put := func(ev Event) {
		select {
		case events <- ev:
		case <-ctx.Done():
		}
	}
	go func() {
		for ctx.Err() == nil {
			_ = Client.Events(ctx, put)
			put(Event{Type: "down"})
			select {
			case <-ctx.Done():
			case <-time.After(rexEventsRetry):
			}
		}
	}()
	var notify, resync <-chan time.Time
	up := false
	list := func() {
		resync = nil
		sessions, err := Client.Sessions()
		p.Set(sessions, err == nil && up)
		if notify == nil {
			notify = time.After(rexEventSettle)
		}
	}
	fallback := time.NewTicker(sessionsFallback)
	defer fallback.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			switch ev.Type {
			case "listening":
				up = true
				list()
			case "down":
				up = false
				p.Set(nil, false)
			default:
				moved, unsure := p.Apply(ev)
				if unsure && resync == nil {
					resync = time.After(rexEventSettle)
				}
				if moved && notify == nil {
					notify = time.After(rexEventSettle)
				}
			}
		case <-resync:
			list()
		case <-fallback.C:
			if up {
				list()
			}
		case <-notify:
			notify = nil
			changed()
		}
	}
}

// OpenSessions lists the open sessions: from the picture while this process follows Rex's events,
// else from Rex.
func OpenSessions() ([]Session, error) {
	if p := Following.Load(); p != nil {
		if sessions, live := p.Snapshot(); live {
			// Rex's events are this machine's server's: the agent hosts' sessions are listed.
			return append(sessions, HostsSessions()...), nil
		}
	}
	return Client.Sessions()
}

// AgentSessions lists the open sessions, each with its agent's pane and that pane's state.
func AgentSessions() ([]Session, error) {
	sessions, err := OpenSessions()
	if err != nil {
		return nil, err
	}
	return ResolveAgents(sessions, state.Load().Panes), nil
}

// AgentStates maps each Rex session's ID to its agent's state.
func AgentStates() (map[string]string, error) {
	sessions, err := AgentSessions()
	if err != nil {
		return nil, err
	}
	return statesByName(sessions), nil
}

func statesByName(sessions []Session) map[string]string {
	states := map[string]string{}
	for _, s := range sessions {
		states[s.ID] = s.State
	}
	return states
}

// FindSession is the open session for a dispatched key: the recorded one, by ID, else one whose
// label still starts with the key, as dispatch names it (fld-1704-…, review-repo-12-…).
func FindSession(sessions []Session, key, recorded string) (Session, bool) {
	for _, s := range sessions {
		if recorded != "" && s.ID == recorded {
			return s, true
		}
	}
	k := state.Slug(key)
	if state.IsTask(key) || state.IsFix(key) {
		k = state.KeySlug(key)
	}
	for _, s := range sessions {
		for _, base := range []string{k, "review-" + k} {
			if s.Label == base || strings.HasPrefix(s.Label, base+"-") {
				return s, true
			}
		}
	}
	return Session{}, false
}

// freeLabel is base, or base-2… when a session already has that label.
func freeLabel(base string, sessions []Session) string {
	taken := func(label string) bool {
		return slices.ContainsFunc(sessions, func(s Session) bool { return s.Label == label })
	}
	label := base
	for n := 2; taken(label); n++ {
		label = base + "-" + strconv.Itoa(n)
	}
	return label
}

// NewSession starts cmd in a background Rex session on host ("" for this machine) named label, or
// label-2… when that is taken there, and records its pane as the agent's. It returns the session's
// ID, to track it by, and its label.
func NewSession(host, label, cwd, window string, cmd []string) (id, name string, err error) {
	sessions, err := OpenSessions()
	if err != nil {
		return "", "", err
	}
	name = freeLabel(label, SessionsOn(sessions, host))
	id, block, err := Client.NewSession(host, name, cwd, window, cmd)
	if err != nil {
		return "", "", err
	}
	if block != "" {
		_, _ = state.Update(func(s *state.State) { recordPane(s, id, block, sessions) })
	}
	if after := repoSibling(state.Load(), git.RepoOf("", cwd), sessions); after != "" {
		// Only the sidebar's order: the session is there and tracked either way.
		_ = Client.Move(id, after)
	}
	return id, name, nil
}

// repoSibling is the last open session, in Rex's order, of an agent working in repo:
// a new session there goes after it, so the sidebar keeps a repo's sessions together. "" for none,
// or when repo is "".
func repoSibling(s state.State, repo string, open []Session) string {
	if repo == "" {
		return ""
	}
	same := map[string]bool{}
	for key, d := range s.Dispatched {
		if d.Session != "" && git.RepoOf(key, d.Dir) == repo {
			same[d.Session] = true
		}
	}
	after := ""
	for _, o := range open {
		if same[o.ID] {
			after = o.ID
		}
	}
	return after
}

// recordPane notes block as the pane of the session's agent, and forgets the panes of sessions
// that are neither open nor anything's recorded session. Not by openness alone: a session another
// foreman started since open was listed isn't in it.
func recordPane(s *state.State, session, block string, open []Session) {
	keep := map[string]bool{}
	for _, o := range open {
		keep[o.ID] = true
	}
	for _, d := range s.Dispatched {
		keep[d.Session] = true
	}
	for id := range s.Panes {
		if !keep[id] {
			delete(s.Panes, id)
		}
	}
	s.Panes[session] = block
}

// SendToAgent submits text in the agent's pane, as if I had replied there.
func SendToAgent(session, block, text string) error {
	if block == "" {
		return fmt.Errorf("no pane in session %s", session)
	}
	return Client.Submit(session, block, text)
}
