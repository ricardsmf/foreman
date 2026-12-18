package main

// The queue's reads and replies as commands, for scripts and for an agent that keeps track of the
// others: foreman agents, report, screen, reply, wait and cleanup.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const commandsUsage = `usage: foreman agents [--json] [--prs]   every dispatched agent, by queue group
       foreman repos [--json] [--in DIR] [--origin URL]
                                          the repos a dispatch takes, each with the agent it starts
                                          on; the one DIR is in (default: this directory) reads here,
                                          as does one whose origin is URL's owner/name
       foreman report KEY                the agent's report and its evidence files
       foreman screen [--lines N] KEY     the end of the agent's pane (0: all of it), then its seen token
       foreman reply [--now] [--seen TOKEN] KEY TEXT|-
                                          paste TEXT in the agent's pane and press enter (options before KEY).
                                          --seen TOKEN: refuse unless the pane still shows what screen or
                                          agents --json printed TOKEN for; answer what you read with it
       foreman oracle [--stays-green] NAME red|green [NOTE]
                                          from an agent: record the result of running the oracle NAME, which
                                          my queue counts (3/5 green). --stays-green: nothing can make it
                                          red first, as for a refactor
       foreman wait [--timeout D] KEY     block until the agent stops working (default 30m); print
                                          KEY and its state, then why it stopped, by exit code:
                                          0 done (idle, done, closed): the report's first line
                                          2 blocked (blocked, error): what its pane asks, and the seen
                                            token reply --seen takes, as screen prints it
                                          4 timeout: still working after D, on stderr
                                          1 wait failed, as for an unknown KEY
       foreman cleanup [--dry-run] [KEY…] remove finished worktrees, as ^x on the board
       foreman page [--in DIR]            open the PR of the dispatch that runs in this pane (else its ticket;
                                          with no dispatch, the PR of DIR's branch) in a browser beside the pane
       foreman today [--json]             the dispatches in progress, my tickets no agent is on yet, and
                                          what got done since yesterday: tickets done, PRs of mine merged
       foreman stats [--days N] [--by ticket|repo] [--json]
                                          what the agents used today (--days 7: the last seven days): cost
                                          at API prices, tokens and time worked, a dispatch or a repo a row
       foreman stack sync [--repo NAME] [--dry-run] PR
                                          carry PR (1635 or reports-app#1635) up its stack of my open PRs:
                                          from PR up, each branch merges origin/<its base> with a merge
                                          commit and is pushed without force, in the worktree that has it
                                          when that is clean, else in a temporary one. Stops at a conflict
                                          (merge aborted), an unclean worktree or a failed push.
                                          --dry-run: say what each would do, changing nothing

KEY is a dispatch's key (FLD-1700, reports-app#1185, fix:reports-app#1185, task:foreman-3), in
any case.`

// An agentInfo is a queue item as the agents command reports it.
type agentInfo struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`  // ticket, review, fix, task, pr
	Group string `json:"group"` // needs you, review, working, waiting, idle, closed
	// State is what the agent reports to Rex (working, blocked, error, done, idle, open), or
	// closed when its session is.
	State   string `json:"state"`
	Title   string `json:"title"`
	Agent   string `json:"agent,omitempty"` // Claude, Claude (auto), Claude (yolo)
	Session string `json:"session,omitempty"`
	// Pane is the agent's pane in its session.
	Pane string `json:"pane,omitempty"`
	// WaitsFor is what a blocked agent says it waits for: permission, question or auth. A PR's is
	// what it waits on, as its row in the queue says it.
	WaitsFor string `json:"waitsFor,omitempty"`
	// Ports are what the programs in the agent's session listen on, such as its dev server.
	Ports       []agentPort `json:"ports,omitempty"`
	Dir         string      `json:"dir,omitempty"`
	Report      string      `json:"report,omitempty"`
	ReportAt    *time.Time  `json:"reportAt,omitempty"`
	Screenshots int         `json:"screenshots,omitempty"`
	Videos      int         `json:"videos,omitempty"`
	// Seen is the token reply --seen takes, for what the pane shows now.
	Seen string `json:"seen,omitempty"`
	// Oracles are the checks it recorded with foreman oracle: each one's last result, and whether
	// it was ever red.
	Oracles []Oracle `json:"oracles,omitempty"`
	URL     string   `json:"url,omitempty"`    // a PR's
	Status  string   `json:"status,omitempty"` // a PR's: approved, changes, conflict…
}

// An agentPort is a TCP port the agent's session listens on, the program that holds it and where
// a browser opens it.
type agentPort struct {
	Port    int    `json:"port"`
	Process string `json:"process,omitempty"`
	URL     string `json:"url"`
}

func kindName(it queueItem) string {
	if it.Kind == prItem {
		return "pr"
	}
	return keyKind(it.Key)
}

func agentInfoOf(it queueItem, s State) agentInfo {
	a := agentInfo{
		Key: it.Key, Kind: kindName(it), Group: groupNames[it.Group], State: cmp.Or(it.Agent, "closed"),
		Title: it.Title, Session: it.Session, Pane: it.Block, WaitsFor: it.Waits, Dir: it.Dir, Report: it.Report,
		Screenshots: it.Shots, Videos: it.Videos, Oracles: it.Oracles, Agent: s.Dispatched[it.Key].Agent,
	}
	if it.Kind == prItem {
		a.State, a.Session, a.Pane, a.URL, a.Status, a.WaitsFor, a.Agent = "", "", "", it.Pr.URL, it.Pr.Status, it.Wait, ""
		return a
	}
	for _, p := range it.Ports {
		a.Ports = append(a.Ports, agentPort{Port: p.Port, Process: p.Proc, URL: p.url()})
	}
	if it.Report != "" {
		at := it.When
		a.ReportAt = &at
	}
	return a
}

// liveItems is the queue's list without PRs, from the state file and the open sessions.
func liveItems() (State, []queueItem, error) {
	syncHosts(loadState())
	sessions, err := agentSessions()
	if err != nil {
		return State{}, nil, fmt.Errorf("listing Rex sessions: %w", err)
	}
	s := loadState()
	return s, queueItems(s, sessions, nil), nil
}

// findItem is the agent with the key, in any case.
func findItem(items []queueItem, key string) (queueItem, error) {
	for _, it := range items {
		if it.Kind == agentItem && strings.EqualFold(it.Key, key) {
			return it, nil
		}
	}
	return queueItem{}, fmt.Errorf("no dispatched agent %q; foreman agents lists them", key)
}

func lookup(key string) (State, queueItem, error) {
	s, items, err := liveItems()
	if err != nil {
		return s, queueItem{}, err
	}
	it, err := findItem(items, key)
	return s, it, err
}

func runAgents(argv []string, out io.Writer) error {
	fs := newFlags("agents")
	asJSON := fs.Bool("json", false, "")
	withPrs := fs.Bool("prs", false, "")
	if _, err := parseFlags(fs, argv, 0); err != nil {
		return err
	}
	syncHosts(loadState())
	sessions, err := agentSessions()
	if err != nil {
		return fmt.Errorf("listing Rex sessions: %w", err)
	}
	var prs []Pr
	if *withPrs {
		if prs, _, err = openPrs(); err != nil {
			return fmt.Errorf("PRs: %w", err)
		}
	}
	s := loadState()
	infos := []agentInfo{}
	items := queueItems(s, sessions, prs)
	for _, it := range items {
		infos = append(infos, agentInfoOf(it, s))
	}
	if *asJSON {
		addSeen(infos, items, capturePane)
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(infos)
	}
	return writeAgents(out, infos)
}

// writeAgents prints one agent a line: group, key, state, title.
func writeAgents(out io.Writer, infos []agentInfo) error {
	keyW := 4
	for _, a := range infos {
		keyW = max(keyW, len(a.Key))
	}
	for _, a := range infos {
		state := a.State
		switch {
		case a.Kind == "pr":
			state = a.Status
		}
		note := ""
		if a.Report != "" {
			note = "  report"
		}
		if count := oracleCount(a.Oracles); count != "" {
			note += "  " + count
		}
		for _, p := range a.Ports {
			note += "  " + p.URL
		}
		if _, err := fmt.Fprintf(out, "%-9s  %-*s  %-8s  %s%s\n", a.Group, keyW, a.Key, state, a.Title, note); err != nil {
			return err
		}
	}
	return nil
}

func runReport(argv []string, out io.Writer) error {
	fs := newFlags("report")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	_, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	if it.Report == "" {
		return fmt.Errorf("%s has written no report yet (%s)", it.Key, cmp.Or(it.Agent, "closed"))
	}
	b, err := os.ReadFile(it.Report)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, strings.TrimRight(string(b), "\n"))
	media, captures := evidence(filepath.Dir(it.Report))
	if files := append(media, captures...); len(files) > 0 {
		fmt.Fprint(out, "\n## Evidence\n\n")
		for _, f := range files {
			fmt.Fprintln(out, "- "+f)
		}
	}
	return nil
}

func runScreen(argv []string, out io.Writer) error {
	fs := newFlags("screen")
	lines := fs.Int("lines", 40, "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	_, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	if it.Agent == "" {
		return fmt.Errorf("%s's session is closed", it.Key)
	}
	screen, err := capturePane(it)
	if err != nil {
		return err
	}
	all := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	if *lines > 0 {
		all = all[max(0, len(all)-*lines):]
	}
	fmt.Fprintln(out, strings.Join(all, "\n"))
	fmt.Fprintln(out, "\n"+seenHint(it, screen))
	return nil
}

// seenHint is the line under a pane that gives its seen token and how reply takes it.
func seenHint(it queueItem, screen string) string {
	token := seenToken(it.Agent, screen)
	return fmt.Sprintf("seen %s: foreman reply --seen %s %s TEXT answers what this shows", token, token, it.Key)
}

// capturePane is the text of the agent's pane, its scrollback included.
func capturePane(it queueItem) (string, error) {
	if it.Block == "" {
		return "", fmt.Errorf("%s's session has no pane to read", it.Key)
	}
	return rex.capture(it.Session, it.Block, false)
}

// seenLines is how many of the pane's last non-blank lines a seen token covers. Twelve hold what
// a reply answers: Claude Code's permission prompt or menu with its options and footer, which
// replace its input box at the bottom. Output further up, a clock or a scrolled spinner, doesn't
// change the token.
const seenLines = 12

// nonBlank is the screen's non-blank lines, trailing spaces dropped.
func nonBlank(screen string) []string {
	var lines []string
	for _, l := range strings.Split(screen, "\n") {
		if l = strings.TrimRight(l, " \t\r"); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// seenToken stands for what an agent showed: the state it reports over OSC 7501 and a hash of its
// pane's last seenLines non-blank lines, trailing spaces dropped, so redrawn padding doesn't count.
func seenToken(state, screen string) string {
	tail := nonBlank(screen)
	tail = tail[max(0, len(tail)-seenLines):]
	sum := sha256.Sum256([]byte(strings.Join(tail, "\n")))
	return cmp.Or(state, "closed") + "-" + hex.EncodeToString(sum[:4])
}

// addSeen gives each agent with an open session its seen token, reading the panes side by side.
// An agent whose pane can't be read gets none.
func addSeen(infos []agentInfo, items []queueItem, capture func(queueItem) (string, error)) {
	var wg sync.WaitGroup
	for n, it := range items {
		if it.Kind != agentItem || it.Agent == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if screen, err := capture(it); err == nil {
				infos[n].Seen = seenToken(it.Agent, screen)
			}
		}()
	}
	wg.Wait()
}

// stillSeen reads the agent's pane again and refuses when it no longer matches the seen token:
// what the caller answers may have been answered already, and the text would land as a message.
func stillSeen(it queueItem, seen string, capture func(queueItem) (string, error)) error {
	screen, err := capture(it)
	if err != nil {
		return fmt.Errorf("reading %s's pane to check --seen: %w", it.Key, err)
	}
	now := seenToken(it.Agent, screen)
	if now == seen {
		return nil
	}
	changed := "its pane changed"
	if was, _, _ := strings.Cut(seen, "-"); was != cmp.Or(it.Agent, "closed") {
		changed = fmt.Sprintf("it was %s and is %s now", was, cmp.Or(it.Agent, "closed"))
	}
	return fmt.Errorf("not sent: %s since you read it (seen %s, now %s), so what you answer may be gone. Run foreman screen %s again and reply to what it shows now",
		changed, seen, now, it.Key)
}

func runReply(argv []string, stdin io.Reader, out io.Writer) error {
	fs := newFlags("reply")
	now := fs.Bool("now", false, "")
	seen := fs.String("seen", "", "")
	if err := fs.Parse(argv); err != nil {
		return usageError(err)
	}
	if fs.NArg() < 2 {
		return usageError(errors.New("reply takes KEY and TEXT"))
	}
	text := strings.Join(fs.Args()[1:], " ")
	if text == "-" {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		text = string(b)
	}
	if text = strings.TrimSpace(text); text == "" {
		return errors.New("nothing to send")
	}
	_, it, err := lookup(fs.Arg(0))
	if err != nil {
		return err
	}
	if err := replyAllowed(it, *now); err != nil {
		return err
	}
	if *seen != "" {
		if err := stillSeen(it, *seen, capturePane); err != nil {
			return err
		}
	}
	if err := sendToAgent(it.Session, it.Block, text); err != nil {
		return fmt.Errorf("reply to %s: %w", it.Key, err)
	}
	fmt.Fprintln(out, "✓ Sent to "+it.Key)
	return nil
}

// replyAllowed refuses a reply to a closed session, and to a working agent unless now: Claude Code
// handles text typed mid-turn its own way.
func replyAllowed(it queueItem, now bool) error {
	switch {
	case it.Agent == "":
		return fmt.Errorf("%s's session is closed; enter on it in the queue resumes it", it.Key)
	case it.Agent == "working" && !now:
		return fmt.Errorf("%s is working; foreman wait %s, then reply, or pass --now", it.Key, it.Key)
	}
	return nil
}

func runWait(argv []string, out io.Writer) error {
	fs := newFlags("wait")
	timeout := fs.Duration("timeout", 30*time.Minute, "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	key := args[0]
	look := func() (queueItem, error) {
		_, it, err := lookup(key)
		return it, err
	}
	settle := waitSettle
	if s, it, err := lookup(key); err == nil {
		settle = waitSettleFor(it, s.Dispatched[it.Key])
	}
	it, err := waitIdle(look, *timeout, settle, waitPoll, time.Sleep)
	if err != nil {
		return err
	}
	if code := writeStopped(out, it, capturePane); code != waitDone {
		return exitError{code: code}
	}
	return nil
}

// foreman wait's exit codes, one for each way it returns; 1 stays a failure to wait at all.
const (
	waitDone    = 0
	waitBlocked = 2
	waitTimeout = 4
)

// An exitError ends foreman with its code, printing its message when it has one.
type exitError struct {
	code int
	msg  string
}

func (e exitError) Error() string { return e.msg }

// writeStopped prints the agent's key and state, the line wait has always printed, then why it
// stopped, and returns wait's exit code for that.
func writeStopped(out io.Writer, it queueItem, capture func(queueItem) (string, error)) int {
	switch {
	case it.Agent == "blocked" || it.Agent == "error":
		fmt.Fprintf(out, "%s %s\n", it.Key, it.Agent)
		screen, err := capture(it)
		if err != nil {
			fmt.Fprintf(out, "blocked: its pane can't be read: %s\n", firstLine(err.Error()))
			return waitBlocked
		}
		if it.Agent == "error" {
			fmt.Fprintln(out, "blocked: it failed; its pane shows")
		} else {
			fmt.Fprintln(out, "blocked: its pane asks")
		}
		for _, l := range paneAsks(screen) {
			fmt.Fprintln(out, "  "+l)
		}
		fmt.Fprintln(out, seenHint(it, screen))
		return waitBlocked
	}
	fmt.Fprintf(out, "%s %s\n", it.Key, cmp.Or(it.Agent, "closed"))
	if line := reportLine(it.Report); line != "" {
		fmt.Fprintln(out, "done: "+line)
	} else {
		fmt.Fprintln(out, "done: no report")
	}
	return waitDone
}

// reportLine is the report's first non-blank line without its heading marks: the outcome, as the
// agent is told to start it. Empty when there is no report.
func reportLine(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if lines := nonBlank(string(b)); len(lines) > 0 {
		return strings.TrimSpace(strings.TrimLeft(lines[0], "#"))
	}
	return ""
}

// promptReach is how far above the seen lines paneAsks looks for the top of a taller prompt.
const promptReach = 20

// paneAsks is what a blocked agent's pane asks: the last seenLines non-blank lines, which its seen
// token covers and which hold a permission prompt or a menu with its choices. Claude Code tops its
// prompt with a solid rule, and dashed ones split it; when the lines hold no solid rule, the prompt
// may be taller, its header or a long command above them, so they reach up to the solid rule.
// Rules and box sides are dropped.
func paneAsks(screen string) []string {
	lines := nonBlank(screen)
	start := max(0, len(lines)-seenLines)
	if !slices.ContainsFunc(lines[start:], isTopRule) {
		for n := start - 1; n >= max(0, start-promptReach); n-- {
			if isTopRule(lines[n]) {
				start = n
				break
			}
		}
	}
	var out []string
	for _, l := range lines[start:] {
		if isRule(l) {
			continue
		}
		if side, ok := strings.CutPrefix(strings.TrimLeft(l, " "), "│"); ok {
			l = side
		}
		if side, ok := strings.CutSuffix(l, "│"); ok {
			l = strings.TrimRight(side, " ")
		}
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// isRule is whether the line only draws: a horizontal rule, solid or dashed, or a box's top or bottom.
func isRule(l string) bool {
	return drawnOf(l, func(r rune) bool { return r >= 0x2500 && r <= 0x257f })
}

// isTopRule is whether the line is a solid rule or a box's top, which a prompt starts with.
func isTopRule(l string) bool {
	return drawnOf(l, func(r rune) bool { return strings.ContainsRune("─━═╭╮┌┐", r) })
}

// drawnOf is whether the line, spaces aside, is three or more runes that all pass drawn.
func drawnOf(l string, drawn func(rune) bool) bool {
	l = strings.TrimSpace(l)
	return utf8.RuneCountInString(l) >= 3 && strings.IndexFunc(l, func(r rune) bool { return !drawn(r) }) < 0
}

const (
	waitPoll = 2 * time.Second
	// waitSettle is how long wait gives an agent that isn't working to start: a reply sent just
	// before takes a moment to show as working.
	waitSettle = 10 * time.Second
	// hostWaitSettle is waitSettle for an agent on an agent host, whose Claude Code takes longer to
	// say it is working, and whose state is read through a listing of that host.
	hostWaitSettle = time.Minute
)

// waitSettleFor is how long wait gives the agent to start working: longer for one just started on
// an agent host, open with no state of its own yet and no report.
func waitSettleFor(it queueItem, d Dispatched) time.Duration {
	if d.Host != "" && it.Agent == "open" && it.Report == "" {
		return hostWaitSettle
	}
	return waitSettle
}

// waitIdle polls look until the agent stops working: it is blocked, fails, finishes or its
// session closes. An agent not working at the start gets settle to begin.
func waitIdle(look func() (queueItem, error), timeout, settle, poll time.Duration, sleep func(time.Duration)) (queueItem, error) {
	started := false
	for waited := time.Duration(0); ; waited += poll {
		it, err := look()
		if err != nil {
			return it, err
		}
		switch {
		case it.Agent == "working":
			started = true
		case started || waited >= settle:
			return it, nil
		}
		if waited >= timeout {
			return it, exitError{waitTimeout, fmt.Sprintf("%s is still working after %s", it.Key, timeout)}
		}
		sleep(poll)
	}
}

func runCleanup(argv []string, out io.Writer) error {
	fs := newFlags("cleanup")
	dryRun := fs.Bool("dry-run", false, "")
	keys, err := parseFlags(fs, argv, -1)
	if err != nil {
		return err
	}
	keys, onlyHosts, err := cleanupOnHosts(keys, *dryRun, out)
	if err != nil || onlyHosts {
		return err
	}
	states, err := agentStates()
	if err != nil {
		return fmt.Errorf("listing Rex sessions: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), jiraTimeout)
	defer cancel()
	jira := &Jira{log: func(l string) { fmt.Fprintln(os.Stderr, l) }}
	defer jira.close()
	found := cleanupCandidates(ctx, jira, loadState(), states)
	if found.err != nil {
		return found.err
	}
	for _, f := range found.failed {
		fmt.Fprintln(os.Stderr, "couldn't check "+f)
	}
	picked, err := pickCandidates(found.candidates, keys)
	if err != nil {
		return err
	}
	for _, c := range found.candidates {
		mark := "  "
		if containsKey(picked, c.Key) {
			mark = "✓ "
		}
		fmt.Fprintf(out, "%s%s  %s  %s\n", mark, c.Key, tilde(c.Dir), strings.Join(candidateNotes(c), " · "))
	}
	if len(found.candidates) == 0 {
		fmt.Fprintln(out, "Nothing to clean up: every dispatched ticket, PR and task is still open")
	}
	if *dryRun || len(picked) == 0 {
		return nil
	}
	done := removeCandidates(picked)
	fmt.Fprintf(out, "Removed %d worktrees, forgot %d dispatches without one\n", done.removed, done.forgotten)
	if len(done.errs) > 0 {
		return errors.New(strings.Join(done.errs, "; "))
	}
	return nil
}

// pickCandidates is the candidates named by keys, or with none named, those ^x ticks unasked.
func pickCandidates(all []cleanupCandidate, keys []string) ([]cleanupCandidate, error) {
	var picked []cleanupCandidate
	if len(keys) == 0 {
		for _, c := range all {
			if defaultPicked(c) {
				picked = append(picked, c)
			}
		}
		return picked, nil
	}
	for _, k := range keys {
		n := indexKey(all, k)
		if n < 0 {
			return nil, fmt.Errorf("%s isn't ready to clean up: its ticket is open, its PR open or its session running", k)
		}
		picked = append(picked, all[n])
	}
	return picked, nil
}

func indexKey(cs []cleanupCandidate, key string) int {
	for n, c := range cs {
		if strings.EqualFold(c.Key, key) {
			return n
		}
	}
	return -1
}

func containsKey(cs []cleanupCandidate, key string) bool { return indexKey(cs, key) >= 0 }

func candidateNotes(c cleanupCandidate) []string {
	notes := []string{c.Reason}
	if c.Main {
		notes = append(notes, "checkout stays")
	}
	if c.Dirty {
		notes = append(notes, "uncommitted changes")
	}
	if c.Kept != "" {
		notes = append(notes, "kept: "+c.Kept)
	}
	if c.Agent != "" {
		notes = append(notes, "agent "+c.Agent)
	}
	return notes
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags parses argv, options before or after the keys, and returns the keys: exactly args
// of them, or any number when args is -1.
func parseFlags(fs *flag.FlagSet, argv []string, args int) ([]string, error) {
	var keys []string
	for {
		if err := fs.Parse(argv); err != nil {
			return nil, usageError(err)
		}
		if fs.NArg() == 0 {
			break
		}
		keys, argv = append(keys, fs.Arg(0)), fs.Args()[1:]
	}
	if args >= 0 && len(keys) != args {
		return nil, usageError(fmt.Errorf("%s takes %d argument(s), got %d", fs.Name(), args, len(keys)))
	}
	return keys, nil
}

func usageError(err error) error { return fmt.Errorf("%w\n\n%s", err, commandsUsage) }

// cleanupOnHosts removes the worktrees of the dispatches keys name on an agent host, which cleanup
// never picks itself, and returns the other keys, and whether keys named only those.
func cleanupOnHosts(keys []string, dryRun bool, out io.Writer) (rest []string, onlyHosts bool, err error) {
	s := loadState()
	done := map[string]string{}
	var errs []string
	for _, k := range keys {
		key, d, ok := "", Dispatched{}, false
		for have, dd := range s.Dispatched {
			if strings.EqualFold(have, k) && dd.Host != "" {
				key, d, ok = have, dd, true
			}
		}
		if !ok {
			rest = append(rest, k)
			continue
		}
		fmt.Fprintf(out, "✓ %s  %s on %s\n", key, d.Dir, d.Host)
		if dryRun {
			continue
		}
		if err := removeOnHost(key, d); err != nil {
			errs = append(errs, key+": "+firstLine(err.Error()))
			continue
		}
		done[key] = "removed on " + d.Host
	}
	discard(done, byMe)
	if len(done) > 0 {
		fmt.Fprintf(out, "Removed %d worktrees on agent hosts; their work is in refs/foreman/ here\n", len(done))
	}
	if len(errs) > 0 {
		return nil, true, errors.New(strings.Join(errs, "; "))
	}
	return rest, len(keys) > 0 && len(rest) == 0, nil
}
