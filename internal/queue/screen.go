package queue

// Reading an agent's pane: what it shows, whether it asks something, and whether it still shows
// what was seen of it. cli's screen.go has foreman screen, reply and answer.

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"foreman/internal/rex"
)

// CapturePane is the text of the agent's pane, its scrollback included.
func CapturePane(it Item) (string, error) {
	if it.Block == "" {
		return "", fmt.Errorf("%s's session has no pane to read", it.Key)
	}
	return rex.Client.Capture(it.Session, it.Block)
}

// seenLines is how many of the pane's last non-blank lines a seen token covers. Twelve hold what
// a reply answers: Claude Code's permission prompt or menu with its options and footer, which
// replace its input box at the bottom. Output further up, a clock or a scrolled spinner, doesn't
// change the token.
const seenLines = 12

// NonBlank is the screen's non-blank lines, trailing spaces dropped.
func NonBlank(screen string) []string {
	var lines []string
	for _, l := range strings.Split(screen, "\n") {
		if l = strings.TrimRight(l, " \t\r"); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// SeenToken stands for what an agent showed: the state it reports over OSC 7501 and a hash of its
// pane's last seenLines non-blank lines, trailing spaces dropped, so redrawn padding doesn't count.
func SeenToken(state, screen string) string {
	tail := NonBlank(screen)
	tail = tail[max(0, len(tail)-seenLines):]
	sum := sha256.Sum256([]byte(strings.Join(tail, "\n")))
	return cmp.Or(state, "closed") + "-" + hex.EncodeToString(sum[:4])
}

// A ChangedError is StillSeen's refusal: how the pane differs from what the seen token stood for. It
// speaks of a reply; answer, which presses a key, says it its own way.
type ChangedError struct {
	Key, Changed, Seen, Now string
}

func (e ChangedError) Error() string {
	return fmt.Sprintf("not sent: %s since you read it (seen %s, now %s), so what you answer may be gone. Run foreman screen %s again and reply to what it shows now",
		e.Changed, e.Seen, e.Now, e.Key)
}

// StillSeen reads the agent's pane again and refuses when it no longer matches the seen token:
// what the caller answers may have been answered already, and the text would land as a message.
func StillSeen(it Item, seen string, capture func(Item) (string, error)) error {
	screen, err := capture(it)
	if err != nil {
		return fmt.Errorf("reading %s's pane to check --seen: %w", it.Key, err)
	}
	now := SeenToken(it.Agent, screen)
	if now == seen {
		return nil
	}
	changed := "its pane changed"
	if was, _, _ := strings.Cut(seen, "-"); was != cmp.Or(it.Agent, "closed") {
		changed = fmt.Sprintf("it was %s and is %s now", was, cmp.Or(it.Agent, "closed"))
	}
	return ChangedError{Key: it.Key, Changed: changed, Seen: seen, Now: now}
}

// promptReach is how far above the seen lines PaneAsks looks for the top of a taller prompt.
const promptReach = 20

// PaneAsks is what a blocked agent's pane asks: the last seenLines non-blank lines, which its seen
// token covers and which hold a permission prompt or a menu with its choices. Claude Code tops its
// prompt with a solid rule, and dashed ones split it; when the lines hold no solid rule, the prompt
// may be taller, its header or a long command above them, so they reach up to the solid rule.
// Rules and box sides are dropped.
func PaneAsks(screen string) []string {
	lines := NonBlank(screen)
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
		if IsRule(l) {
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

// IsRule is whether the line only draws: a horizontal rule, solid or dashed, or a box's top or bottom.
func IsRule(l string) bool {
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
