package dispatch

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"foreman/internal/jira"
	"foreman/internal/place"
	"foreman/internal/state"
)

// ticketImages saves the ticket's images in dir. It returns the prompt's section on them, "" for
// a ticket without any, and dir when it holds one. An image that can't be had doesn't stop a
// dispatch: the section names it.
func ticketImages(ctx context.Context, j *jira.Jira, key, dir string, progress func(string)) (section, saved string) {
	progress("Reading the ticket's images…")
	images, err := j.SaveImages(ctx, key, dir)
	if err != nil {
		progress(fmt.Sprintf("Can't read %s's images: %v", key, err))
		return "\n\n## Images on the ticket\n\nThe ticket's attachments couldn't be read. If its text points to an image, ask me for it.", ""
	}
	if len(images) == 0 {
		return "", ""
	}
	lines := []string{"", "", "## Images on the ticket", "",
		"Open each one before you start. In your report, say what in them doesn't match the ticket's text; ask, as below, when that changes what to build.", ""}
	for _, i := range images {
		if i.Err != nil {
			progress(fmt.Sprintf("Can't download %s: %v", i.Name, i.Err))
			lines = append(lines, "- "+i.Name+": couldn't be downloaded. Ask me for it if the work depends on it.")
			continue
		}
		saved = dir
		lines = append(lines, "- `"+filepath.Join(state.EvidenceDir(key), place.ImagesDir, i.File)+"`")
	}
	return strings.Join(lines, "\n"), saved
}
