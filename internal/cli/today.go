package cli

// foreman today: the dispatches in progress, my tickets no agent is on yet, and what got done.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"foreman/internal/eventlog"
	"foreman/internal/jira"
	"foreman/internal/shell"
	"foreman/internal/today"
)

func RunToday(argv []string, out io.Writer) error {
	fs := newFlags("today")
	asJSON := fs.Bool("json", false, "")
	if _, err := parseFlags(fs, argv, 0); err != nil {
		return err
	}
	s, items, err := liveItems()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
	defer cancel()
	jira := &jira.Jira{Log: func(l string) { fmt.Fprintln(os.Stderr, l) }}
	defer jira.Close()
	jql, _ := ParseArgs(nil)
	// Without Jira the other two lists still stand.
	issues, _, err := jira.Issues(ctx, jql)
	if err != nil {
		fmt.Fprintln(os.Stderr, "up next: Jira: "+shell.FirstLine(err.Error()))
	}
	t := today.Of(s, items, issues, eventlog.Read(), time.Now())
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(t)
	}
	return writeToday(out, t)
}

// writeToday prints the three lists, a row a line: key, what it says, title.
func writeToday(out io.Writer, t today.List) error {
	lines := []string{today.Head(t)}
	keyW := 4
	for _, rows := range [][]today.Row{t.InProgress, t.UpNext, t.Done} {
		for _, r := range rows {
			keyW = max(keyW, len(r.Key))
		}
	}
	for _, l := range []struct {
		name string
		rows []today.Row
	}{{"in progress", t.InProgress}, {"up next", t.UpNext}, {"done since yesterday", t.Done}} {
		if len(l.rows) == 0 {
			continue
		}
		lines = append(lines, "", l.name)
		for _, r := range l.rows {
			lines = append(lines, fmt.Sprintf("  %-*s  %s  %s", keyW, r.Key, cmp.Or(r.State, r.Status, r.What), r.Title))
		}
	}
	_, err := fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}
