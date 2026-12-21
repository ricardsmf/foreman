package main

// foreman screen and reply: what an agent's pane shows, and an answer typed into it.

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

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
