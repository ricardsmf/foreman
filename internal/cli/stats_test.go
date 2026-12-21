package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"foreman/internal/agents"
	"foreman/internal/eventlog"
	"foreman/internal/paths"
	"foreman/internal/shell"
	"foreman/internal/state"
	"foreman/internal/stats"
	"foreman/internal/testkit"
)

func putLines(t *testing.T, file string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// What a directory's conversations hold goes to the dispatch that was running there at the
// time, in the days asked for, and a dispatch without a worktree is left out.
func TestStatsCountEachDispatch(t *testing.T) {
	testkit.TempState(t)
	testkit.TempHome(t)
	now := time.Now()
	today := stats.DaysBack(now, 1)
	old := today.Add(-3 * 24 * time.Hour)
	app := filepath.Join(paths.Home, "w", "app")
	wt1, wt2, wt5 := app+"-fld-1", app+"-fld-2", filepath.Join(paths.Home, "w", "other-fld-5")
	if err := eventlog.Write(
		eventlog.Entry{At: old, Key: "FLD-1", Dispatch: "a", Kind: eventlog.KindDispatched, Title: "One", Dir: wt1, Repo: app},
		eventlog.Entry{At: old, Key: "FLD-2", Dispatch: "a", Kind: eventlog.KindDispatched, Title: "Two", Dir: wt2, Repo: app},
		eventlog.Entry{At: old, Key: "task:app-2", Dispatch: "a", Kind: eventlog.KindDispatched, Title: "In the main checkout", Dir: app, Repo: app},
		eventlog.Entry{At: old, Key: "FLD-5", Dispatch: "a", Kind: eventlog.KindDispatched, Title: "Five", Dir: wt5, Repo: filepath.Join(paths.Home, "w", "other")},
		eventlog.Entry{At: old, Key: "FLD-3", Kind: "ticket-done"},
		eventlog.Entry{At: today.Add(time.Hour), Key: "FLD-1", Dispatch: "b", Kind: eventlog.KindDispatched, Title: "One again", Dir: wt1, Repo: app},
		eventlog.Entry{At: today.Add(2 * time.Hour), Key: "FLD-1", Dispatch: "b", Kind: "ticket-done"},
		eventlog.Entry{At: today.Add(2 * time.Hour), Key: "FLD-2", Dispatch: "a", Kind: "pr-merged", Text: "app#3"},
		// A review's PR merging is someone else's.
		eventlog.Entry{At: today.Add(2 * time.Hour), Key: "app#9", Dispatch: "a", Kind: "pr-merged"},
	); err != nil {
		t.Fatal(err)
	}
	const million = 1_000_000
	putLines(t, filepath.Join(agents.ClaudeProjectDir(wt1), "c.jsonl"),
		testkit.ClaudeMsg(old.Add(-time.Hour), "before", "claude-opus-5-5", million, 0, 0, 0),
		testkit.ClaudeMsg(old.Add(time.Hour), "first", "claude-opus-5-5", million, 0, 0, 0),
		testkit.ClaudeMsg(today.Add(2*time.Hour), "second", "claude-opus-5-5", 0, 100_000, 0, 0))
	// A fork of that conversation holds its messages too.
	putLines(t, filepath.Join(agents.ClaudeProjectDir(wt1), "fork.jsonl"),
		testkit.ClaudeMsg(today.Add(2*time.Hour), "second", "claude-opus-5-5", 0, 100_000, 0, 0))
	putLines(t, filepath.Join(agents.ClaudeProjectDir(wt1), "c", "subagents", "agent-1.jsonl"),
		testkit.ClaudeMsg(today.Add(2*time.Hour), "sub", "claude-haiku-5-5", million, 0, 0, 0))
	putLines(t, filepath.Join(agents.ClaudeProjectDir(wt2), "c.jsonl"),
		testkit.ClaudeMsg(today.Add(30*time.Minute), "two", "claude-fable-5-2", 0, 37_500, 0, 0))
	putLines(t, filepath.Join(agents.ClaudeProjectDir(app), "mine.jsonl"),
		testkit.ClaudeMsg(today.Add(time.Hour), "mine", "claude-opus-5-5", million, 0, 0, 0))
	putLines(t, filepath.Join(agents.ClaudeProjectDir(wt5), "c.jsonl"),
		testkit.ClaudeMsg(today.Add(time.Minute), "five", "claude-sonnet-5-5", million, 0, 0, 0))

	costs := func(rep stats.Report) string {
		var out []string
		for _, r := range rep.Rows {
			out = append(out, r.Name+" "+stats.Money(r.Cost))
		}
		return strings.Join(out, ", ")
	}
	rep := stats.Of(state.Load(), eventlog.Read(), 1, stats.ByTicket, now)
	if got := costs(rep); got != "FLD-1 $2.10, FLD-5 $2.00, FLD-2 $1.50" {
		t.Errorf("today's rows: %s", got)
	}
	if !testkit.Near(rep.Total.Cost, 5.6) || rep.TicketsDone != 1 || rep.PrsMerged != 1 {
		t.Errorf("today: $%v, %d tickets done, %d PRs merged; want $5.60, 1 and 1", rep.Total.Cost, rep.TicketsDone, rep.PrsMerged)
	}
	if rep.Rows[0].Title != "One again" || rep.Rows[0].Repo != "app" {
		t.Errorf("FLD-1's row: %+v", rep.Rows[0])
	}
	// The key's two dispatches are one row; what the worktree held before the first isn't its.
	week := stats.Of(state.Load(), eventlog.Read(), 7, stats.ByTicket, now)
	if got := costs(week); got != "FLD-1 $6.10, FLD-5 $2.00, FLD-2 $1.50" || week.TicketsDone != 2 {
		t.Errorf("the week's rows: %s, %d tickets done", got, week.TicketsDone)
	}
	if got := costs(stats.Of(state.Load(), eventlog.Read(), 1, stats.ByRepo, now)); got != "app $3.60, other $2.00" {
		t.Errorf("by repo: %s", got)
	}

	var out bytes.Buffer
	if err := RunStats([]string{"--by", "repo"}, &out); err != nil {
		t.Fatal(err)
	}
	if first := shell.FirstLine(out.String()); !strings.HasPrefix(first, "today · $5.60 · 2.1M tokens · ") || !strings.HasSuffix(first, "1 ticket done · 1 PR merged") {
		t.Errorf("foreman stats printed %q", out.String())
	}
	for _, bad := range [][]string{{"--days", "0"}, {"--by", "agent"}} {
		if err := RunStats(bad, &out); err == nil {
			t.Errorf("foreman stats %v: want an error", bad)
		}
	}
}
