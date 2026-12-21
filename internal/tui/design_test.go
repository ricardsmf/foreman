package tui

import (
	"image/color"
	"math"
	"testing"

	"foreman/internal/testkit"
)

// Each grey sits as far between the terminal's background and its text, in contrast, as
// Catppuccin's does on its dark theme: a soft theme's greys keep their steps below its text, and
// a light theme's read as well as a dark one's.
func TestGreysKeepTheirPlace(t *testing.T) {
	sub, over, sur, sel, pan := Subtext, Overlay, Surface, BgSelected, BgPanel
	t.Cleanup(func() { Subtext, Overlay, Surface, BgSelected, BgPanel = sub, over, sur, sel, pan })
	base := color.RGBA{0x24, 0x27, 0x3a, 0xff}
	top := math.Log(contrast(color.RGBA{0xca, 0xd3, 0xf5, 0xff}, base))
	names := []string{"subtext", "overlay", "surface", "selected", "panel"}
	var share []float64
	for _, c := range []color.Color{sub, over, sur, sel, pan} {
		share = append(share, math.Log(contrast(c, base))/top)
	}
	for _, theme := range []struct {
		name             string
		text, background color.Color
	}{
		{"Pierre Light", color.RGBA{0x52, 0x52, 0x52, 0xff}, color.White},
		{"Pierre Dark", color.RGBA{0xa3, 0xa3, 0xa3, 0xff}, color.RGBA{0x17, 0x17, 0x17, 0xff}},
		{"black on white", color.Black, color.White},
		{"Catppuccin Latte", color.RGBA{0x4c, 0x4f, 0x69, 0xff}, color.RGBA{0xef, 0xf1, 0xf5, 0xff}},
		{"Catppuccin Macchiato", color.RGBA{0xca, 0xd3, 0xf5, 0xff}, base},
	} {
		SetTheme(theme.text, theme.background)
		greys := []color.Color{Subtext, Overlay, Surface, BgSelected, BgPanel}
		for n, c := range greys {
			want := math.Pow(contrast(theme.text, theme.background), share[n])
			if got := contrast(c, theme.background); math.Abs(got-want)/want > 0.05 {
				t.Errorf("%s: %s %s is %.2f:1 against the background; want %.2f:1", theme.name, names[n], testkit.ColourName(c), got, want)
			}
		}
		// The quiet text still reads, and the titles stay a step below the text.
		if got := contrast(Overlay, theme.background); got < 3 {
			t.Errorf("%s: overlay %s is %.2f:1; want at least 3:1", theme.name, testkit.ColourName(Overlay), got)
		}
		if step := contrast(theme.text, theme.background) / contrast(Subtext, theme.background); step < 1.25 {
			t.Errorf("%s: subtext %s is only %.2f times fainter than the text", theme.name, testkit.ColourName(Subtext), step)
		}
	}
}
