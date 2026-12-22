package evidence

// Showing an agent's evidence, on one page in a browser beside.

import (
	"fmt"
	"os"
	"path/filepath"

	"foreman/internal/browser"
	"foreman/internal/platform"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// Show writes the key's evidence page and opens it: in a new tab of the browser already in
// this Rex tab, or else in a browser split right of the pane. Outside Rex, or without
// terminal-browser, the media open in their default apps. It says what it did.
func Show(key, title string, media []string) (string, error) {
	dir := state.EvidenceDir(key)
	page := filepath.Join(dir, PageName)
	block, ls, ok := browser.BesideBoard()
	if !ok {
		if len(media) == 0 {
			return "No screenshots or video for " + key + ", and no terminal-browser to show its captures", nil
		}
		if err := platform.OpenFiles(media...); err != nil {
			return "", fmt.Errorf("opening %s's evidence: %w", key, err)
		}
		return "", nil
	}
	html, err := Page(dir, key, title)
	if err == nil {
		err = os.WriteFile(page, []byte(html), 0o644)
	}
	if err != nil {
		return "", fmt.Errorf("writing %s's evidence page: %w", key, err)
	}
	newTab, err := browser.ShowBeside(block, ls, page)
	if err != nil {
		return "", fmt.Errorf("opening %s's evidence: %s", key, shell.FirstLine(err.Error()))
	}
	if newTab {
		return "✓ Opened " + key + "'s evidence in a new tab of the browser beside", nil
	}
	return "✓ Opened " + key + "'s evidence beside the board", nil
}
