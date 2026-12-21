package main

// Colours: the terminal's own, so both sides follow its theme.

import (
	"image/color"
	"math"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The palette: the terminal's own hues, so the board follows its theme, and for the greys, which
// a palette of sixteen doesn't hold, shades between the terminal's background and its text (see
// setTheme). cText is the terminal's text colour.
var (
	cText   color.Color = lipgloss.NoColor{}
	cMauve  color.Color = lipgloss.Magenta
	cBlue   color.Color = lipgloss.Blue
	cYellow color.Color = lipgloss.Yellow
	cGreen  color.Color = lipgloss.Green
	cRed    color.Color = lipgloss.Red
	cCode   color.Color = lipgloss.Cyan
)

// The greys, and the selected row's background, until the terminal says what its colours are:
// Catppuccin Macchiato's.
var (
	cSubtext   color.Color = lipgloss.Color("#a5adcb")
	cOverlay   color.Color = lipgloss.Color("#8087a2")
	cSurface   color.Color = lipgloss.Color("#494d64")
	bgSelected color.Color = lipgloss.Color("#363a4f")
	// bgPanel is the reading pane's surface and a card's, a shade off the background.
	bgPanel color.Color = lipgloss.Color("#2b2e42")
)

// greyShare is where each grey sits between Catppuccin Macchiato's background and its text, in the
// order setTheme sets them: its contrast against the background as a power of the text's.
var greyShare = func() []float64 {
	base := lipgloss.Color("#24273a")
	top := math.Log(contrast(lipgloss.Color("#cad3f5"), base))
	var out []float64
	for _, c := range []color.Color{cSubtext, cOverlay, cSurface, bgSelected, bgPanel} {
		out = append(out, math.Log(contrast(c, base))/top)
	}
	return out
}()

// setTheme derives the greys from the terminal's own background and text colours: each is the
// first shade on the way from the background to the text whose contrast sits where Catppuccin's
// grey's does below its text. Measured in contrast rather than mixed by share of RGB, a light
// theme's greys read as well as a dark one's, and a soft theme's keep their steps below its text.
func setTheme(text, background color.Color) {
	shades := lipgloss.Blend1D(256, background, text)
	greys := make([]color.Color, len(greyShare))
	for n, share := range greyShare {
		want := math.Pow(contrast(text, background), share)
		greys[n] = text
		for _, s := range shades {
			if contrast(s, background) >= want {
				greys[n] = s
				break
			}
		}
	}
	cSubtext, cOverlay, cSurface, bgSelected, bgPanel = greys[0], greys[1], greys[2], greys[3], greys[4]
}

// contrast is WCAG's contrast ratio between two colours, from 1 for the same to 21 for black and
// white.
func contrast(a, b color.Color) float64 {
	lum := func(c color.Color) float64 {
		r, g, b, _ := c.RGBA()
		lin := func(v uint32) float64 {
			s := float64(v) / 0xffff
			if s <= 0.03928 {
				return s / 12.92
			}
			return math.Pow((s+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
	}
	la, lb := lum(a), lum(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// A theme collects the terminal's answers about its colours; the greys follow once both are in.
type theme struct{ text, background color.Color }

// requestTheme asks the terminal for its text and background colours.
func requestTheme() tea.Cmd {
	return tea.Batch(tea.RequestForegroundColor, tea.RequestBackgroundColor)
}

// take applies the terminal's answer, and says whether msg was one.
func (t *theme) take(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case tea.ForegroundColorMsg:
		t.text = msg.Color
	case tea.BackgroundColorMsg:
		t.background = msg.Color
	default:
		return false
	}
	if t.text != nil && t.background != nil {
		setTheme(t.text, t.background)
	}
	return true
}

// styled is s in style, which carries on past the styles s holds: Lip Gloss ends each with a reset
// of every attribute, so style opens again after each one.
func styled(style lipgloss.Style, s string) string {
	open, _, _ := strings.Cut(style.Render("x"), "x")
	if open == "" {
		return s
	}
	return style.Render(strings.ReplaceAll(s, ansi.ResetStyle, ansi.ResetStyle+open))
}

var plainStyle = lipgloss.NewStyle().TabWidth(lipgloss.NoTabConversion)

func fg(c color.Color, s string) string { return styled(plainStyle.Foreground(c), s) }

func bold(s string) string { return styled(plainStyle.Bold(true), s) }
