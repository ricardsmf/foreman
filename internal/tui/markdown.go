package tui

// Markdown as the reading pane shows it: styled line by line and wrapped to the pane.

import (
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var (
	// A line's indent, with a list marker: what its wrapped lines hang under.
	ListIndent = regexp.MustCompile(`^\s*(?:[-*+•]|\d+[.)])?\s+`)
	subheading = regexp.MustCompile(`^#{2,} `)
	boldRe     = regexp.MustCompile(`\*\*(.+?)\*\*`)
	codeRe     = regexp.MustCompile("`([^`]+)`")
)

// markdownLine styles a line in greys and weights: colour is for states.
func markdownLine(l string) string {
	if strings.HasPrefix(l, "# ") {
		return Bold(Inline(l[2:]))
	}
	if subheading.MatchString(l) {
		return Bold(Fg(Subtext, Plain(subheading.ReplaceAllString(l, ""))))
	}
	return Inline(l)
}

// Inline styles a line's bold and code, and keeps its links' text.
func Inline(l string) string {
	l = boldRe.ReplaceAllStringFunc(unlink(l), func(m string) string { return Bold(m[2 : len(m)-2]) })
	// Code recedes a shade instead of taking a hue: a report is half file names.
	return codeRe.ReplaceAllStringFunc(l, func(m string) string { return Fg(Subtext, m[1:len(m)-1]) })
}

// Wrap breaks s into lines width wide. A style that runs past a line's end is closed there and
// opened again on the next, so a line can sit beside another column.
func Wrap(s string, width int) []string {
	return strings.Split(lipgloss.Wrap(s, max(1, width), ""), "\n")
}

// WrapN wraps s to at most n lines, the last one ending in an ellipsis when there was more.
func WrapN(s string, width, n int) []string {
	lines := Wrap(s, width)
	if len(lines) <= n {
		return lines
	}
	lines = lines[:n]
	lines[n-1] = ansi.Truncate(lines[n-1], max(0, width-2), "") + " …"
	return lines
}

// RenderMarkdown styles each line and wraps it to width: a list item's or an indented line's
// wrapped lines hang under its text, and a fenced block keeps its text as written.
func RenderMarkdown(lines []string, width int) []string {
	var out []string
	fenced := false
	for _, l := range lines {
		switch {
		case strings.HasPrefix(strings.TrimSpace(l), "```"):
			fenced = !fenced
			out = append(out, Fg(Overlay, l))
		case l == "":
			out = append(out, "")
		case fenced:
			out = append(out, Wrap(Fg(Subtext, l), width)...)
		default:
			prefix := ListIndent.FindString(l)
			indent := ansi.StringWidth(prefix)
			if indent > width/2 {
				prefix, indent = "", 0
			}
			mark := prefix
			if bullet := strings.TrimLeft(prefix, " "); strings.HasPrefix(bullet, "- ") || strings.HasPrefix(bullet, "* ") {
				mark = Fg(Overlay, strings.Replace(strings.Replace(prefix, "- ", "· ", 1), "* ", "· ", 1))
			}
			for n, w := range Wrap(markdownLine(l[len(prefix):]), width-indent) {
				if n == 0 {
					out = append(out, mark+w)
				} else {
					out = append(out, strings.Repeat(" ", indent)+w)
				}
			}
		}
	}
	return out
}

// Plain drops a line's markdown marks.
func Plain(l string) string {
	l = boldRe.ReplaceAllString(unlink(l), "$1")
	l = strings.TrimSpace(codeRe.ReplaceAllString(l, "$1"))
	if len(l) > 2 && strings.HasPrefix(l, "_") && strings.HasSuffix(l, "_") {
		l = l[1 : len(l)-1]
	}
	return l
}

var escapeRe = regexp.MustCompile(`\\([\[\]_*#>-])`)

// unlink keeps a link's text and drops the backslashes markdown escapes with.
func unlink(l string) string {
	return escapeRe.ReplaceAllString(linkRe.ReplaceAllString(l, "$1"), "$1")
}

var linkRe = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
