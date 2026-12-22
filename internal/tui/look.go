package tui

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// A Color is one of the terminal's own, so what foreman prints follows its theme.
type Color string

const (
	Red    Color = "31"
	Green  Color = "32"
	Yellow Color = "33"
	// Overlay is the grey of what matters less.
	Overlay Color = "90"
)

const reset = "\x1b[m"

// Fg is s in c, which carries on past the colours s holds.
func Fg(c Color, s string) string {
	open := "\x1b[" + string(c) + "m"
	return open + strings.ReplaceAll(s, reset, reset+open) + reset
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

func Plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
