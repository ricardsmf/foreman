package tui

// What both sides draw with: lines cut or padded to a width, two columns side by side, a list
// under quiet headings, the reading pane's surface, and titles without their tags.

import (
	"fmt"
	"image/color"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

func TextWidth(s string) int { return ansi.StringWidth(s) }

func spaces(n int) string { return strings.Repeat(" ", max(0, n)) }

// Cut shortens s to width columns, with an ellipsis where it cuts.
func Cut(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(s, width, "…")
}

// Lr puts left and right at the two ends of width columns; left gives way.
func Lr(left, right string, width int) string {
	switch rw := TextWidth(right); {
	case rw == 0:
		return Fit(left, width)
	case rw >= width:
		return Fit(right, width)
	default:
		return Fit(left, width-rw-2) + "  " + right
	}
}

// Paint is line on the background bg across width columns.
func Paint(bg color.Color, line string, width int) string {
	return styled(plainStyle.Background(bg), Fit(line, width))
}

// capitalize is s with its first letter a capital.
func capitalize(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

// Tall pads or cuts lines to h rows.
func Tall(lines []string, h int) []string {
	out := make([]string, max(0, h))
	copy(out, lines)
	return out
}

// Beside sets two columns next to each other, h rows of them.
func Beside(left []string, lw int, gap string, right []string, rw, h int) []string {
	left, right = Tall(left, h), Tall(right, h)
	out := make([]string, len(left))
	for n := range out {
		out[n] = Fit(left[n], lw) + gap + Fit(right[n], rw)
	}
	return out
}

func Indent(lines []string, n int) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = spaces(n) + l
	}
	return out
}

func DimAll(lines []string) []string {
	out := make([]string, len(lines))
	for n, l := range lines {
		out[n] = dim(l)
	}
	return out
}

// ScrollSpan is a list's first line, moved just far enough to show lines from to to.
func ScrollSpan(top, from, to, rows, total int) int {
	if to >= top+rows {
		top = to - rows + 1
	}
	if from < top {
		top = from
	}
	return max(0, min(top, max(0, total-rows)))
}

// A ListEntry is a row of a list and the lines it takes, in the group its heading names.
type ListEntry struct {
	Group string
	Tone  color.Color // the heading's colour
	Lines []string
}

// GroupedList lays out the entries under a heading wherever their group changes, rows lines of
// them from *top, which it moves to show the cursor's entry and the heading over it. A heading
// says how many entries it holds.
func GroupedList(entries []ListEntry, cursor int, top *int, rows int) []string {
	var lines []string
	from, to := 0, 0
	for n, e := range entries {
		start := len(lines)
		if n == 0 || entries[n-1].Group != e.Group {
			if n > 0 {
				lines = append(lines, "")
			}
			if e.Group != "" {
				count := 1
				for count < len(entries)-n && entries[n+count].Group == e.Group {
					count++
				}
				lines = append(lines, " "+Bold(Fg(e.Tone, capitalize(e.Group)))+Fg(Overlay, fmt.Sprintf("  %d", count)))
			}
		}
		lines = append(lines, e.Lines...)
		if n == cursor {
			from, to = start, len(lines)-1
		}
	}
	*top = ScrollSpan(*top, from, to, rows, len(lines))
	return Window(lines, top, rows)
}

// Row is a list's line for an entry: the bar that marks the cursor, the text, and what goes at
// the right edge, on the selection's background under the cursor.
func Row(sel bool, mark, text, right string, width int) string {
	left := " " + mark + " "
	if sel {
		left = Fg(Mauve, "▌") + mark + " "
	}
	line := left + Lr(text, right, width-TextWidth(left)-1)
	if sel {
		return Selected(line, width)
	}
	return line
}

// Peek is what the row under the cursor shows under itself: a few lines of what it holds, on
// the selection's background, from column in.
func Peek(lines []string, in, width int) []string {
	var out []string
	for _, l := range lines {
		out = append(out, Selected(Fg(Mauve, "▌")+spaces(in-1)+Fg(Subtext, l), width))
	}
	return out
}

// Panel is the reading pane, h lines of text on a surface a shade off the background.
func Panel(text []string, width, h int) []string {
	out := []string{Paint(BgPanel, "", width)}
	for _, l := range Tall(text, h-1) {
		out = append(out, Paint(BgPanel, "   "+l, width))
	}
	return out
}

// PaneText is how wide the reading pane's text runs: long lines are hard to read.
func PaneText(width int) int { return max(10, min(width-6, 92)) }

// A SidePane is a side of the program, the board or the queue.
type SidePane interface {
	// Body is its lists, or the screen it has open in their place, h lines.
	Body(width, h int) []string
	// Reader is what it has open to read, h lines, nil for nothing.
	Reader(width, h int) []string
	// Keys are the footer's: those of the moment, and those of the row under the cursor.
	Keys() string
	StatusLine() (text string, c color.Color, at time.Time)
}

// Screen is a pane alone, height lines of width columns: what it has open to read takes the
// place of its lists.
func Screen(p SidePane, width, height int) string {
	footer := Hints(p.Keys(), width-2)
	rows := max(0, height-len(footer)-1)
	lines := p.Reader(width, rows)
	if lines == nil {
		lines = p.Body(width, rows)
	}
	text, c, _ := p.StatusLine()
	return Frame(lines, footer, text, c, width, rows)
}

var (
	TagRe          = regexp.MustCompile(`^\[([^\]]*)\]\s*`)
	ConventionalRe = regexp.MustCompile(`^(fix|feat|docs|chore|refactor|test|perf|build|ci|style|revert)(\([^)]*\))?!?:\s*`)
)

// DisplayTitle is a summary without the tags its row has no use for: a PR's "fix: [FLD-1885]",
// a ticket's "[Reports App][Tests]". What is left starts with a capital.
func DisplayTitle(s string) string {
	whole := strings.TrimSpace(s)
	t := whole
	for {
		next := strings.TrimSpace(TagRe.ReplaceAllString(ConventionalRe.ReplaceAllString(t, ""), ""))
		if next == t {
			break
		}
		t = next
	}
	if t == "" {
		return whole
	}
	if t != whole {
		r := []rune(t)
		r[0] = unicode.ToUpper(r[0])
		t = string(r)
	}
	return t
}

// TitleTags are the bracketed tags a summary starts with, after a conventional commit's type.
func TitleTags(s string) []string {
	var out []string
	t := ConventionalRe.ReplaceAllString(strings.TrimSpace(s), "")
	for m := TagRe.FindStringSubmatch(t); m != nil; m = TagRe.FindStringSubmatch(t) {
		if m[1] != "" {
			out = append(out, m[1])
		}
		t = t[len(m[0]):]
	}
	return out
}

func Fit(text string, width int) string {
	if width <= 0 {
		return ""
	}
	cut := ansi.Truncate(text, width, "…")
	return cut + strings.Repeat(" ", max(0, width-ansi.StringWidth(cut)))
}

// Selected is a list's row under the cursor, on a background across the whole width.
func Selected(line string, width int) string {
	return Paint(BgSelected, line, width)
}

// Hints lays out a footer's keys, "key what · key what", on as many lines as width needs, breaking
// between keys so none is cut off.
func Hints(text string, width int) []string {
	var lines []string
	line, used := "", 0
	for _, h := range strings.Split(text, " · ") {
		key, what, _ := strings.Cut(h, " ")
		w := ansi.StringWidth(h)
		switch {
		case used == 0:
		case used+3+w > width:
			lines = append(lines, line)
			line, used = "", 0
		default:
			line += "   "
			used += 3
		}
		line += Fg(Subtext, key)
		if what != "" {
			line += " " + Fg(Overlay, what)
		}
		used += w
	}
	return append(lines, line)
}

// Divider is the rule over a pane of rows lines scrolled to scroll, naming the lines shown when
// the text has more.
func Divider(width, scroll, rows, total int) string {
	if total <= rows || rows <= 0 {
		return Fg(Surface, strings.Repeat("─", width))
	}
	pos := fmt.Sprintf(" %d–%d of %d ", scroll+1, min(total, scroll+rows), total)
	return Fg(Surface, strings.Repeat("─", max(0, width-ansi.StringWidth(pos)-2))) + Fg(Overlay, pos) + Fg(Surface, "──")
}

// ScrollTo is the list's first row, moved just far enough to show the cursor.
func ScrollTo(top, cursor, rows, total int) int {
	if cursor < top {
		top = cursor
	}
	if cursor >= top+rows {
		top = cursor - rows + 1
	}
	return max(0, min(top, max(0, total-rows)))
}

// Window is the rows lines from *scroll on, padded with empty ones. It keeps *scroll within the text.
func Window(lines []string, scroll *int, rows int) []string {
	*scroll = max(0, min(*scroll, len(lines)-rows))
	var out []string
	for n := 0; n < rows; n++ {
		if at := *scroll + n; at < len(lines) {
			out = append(out, lines[at])
		} else {
			out = append(out, "")
		}
	}
	return out
}

// Frame is the screen: rows lines of the body, then the footer's keys and the status line.
func Frame(body, footer []string, status string, statusColor color.Color, width, rows int) string {
	lines := make([]string, 0, rows+len(footer)+1)
	for _, l := range Tall(body, rows) {
		lines = append(lines, Fit(l, width))
	}
	for _, l := range footer {
		lines = append(lines, " "+Fit(l, width-1))
	}
	if status != "" {
		status = Fg(statusColor, status)
	}
	return strings.Join(append(lines, " "+Fit(status, width-1)), "\n")
}

// dim is a line in faint text, for the side that isn't in focus.
func dim(line string) string { return styled(plainStyle.Faint(true), line) }

func Plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
