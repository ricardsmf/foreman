package cli

// foreman stats: what the agents used, by ticket or by repo.

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"foreman/internal/core"
	"foreman/internal/state"
)

func RunStats(argv []string, out io.Writer) error {
	fs := newFlags("stats")
	days := fs.Int("days", 1, "")
	by := fs.String("by", core.ByTicket, "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parseFlags(fs, argv, 0); err != nil {
		return err
	}
	if *days < 1 {
		return usageError(fmt.Errorf("--days counts back from today, which is 1, so not %d", *days))
	}
	if *by != core.ByTicket && *by != core.ByRepo {
		return usageError(fmt.Errorf("--by is ticket or repo, not %q", *by))
	}
	rep := core.StatsOf(state.Load(), core.ReadEvents(), *days, *by, time.Now())
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	return writeStats(out, rep)
}

// writeStats prints the totals, then a row a line: name, cost, tokens, time worked, title.
func writeStats(out io.Writer, rep core.StatsReport) error {
	if _, err := fmt.Fprintln(out, strings.Join(core.StatsHead(rep), " · ")); err != nil {
		return err
	}
	nameW := 4
	for _, r := range rep.Rows {
		nameW = max(nameW, len(r.Name))
	}
	for _, r := range rep.Rows {
		if _, err := fmt.Fprintf(out, "%-*s  %8s  %7s  %7s  %s\n", nameW, r.Name, core.Money(r.Cost), core.TokenCount(r.Tokens()), core.WorkTime(r.Seconds), r.Title); err != nil {
			return err
		}
	}
	if rep.Total.Unpriced > 0 {
		_, err := fmt.Fprintf(out, "%s tokens are on models foreman has no price for; the cost leaves them out\n", core.TokenCount(rep.Total.Unpriced))
		return err
	}
	return nil
}
