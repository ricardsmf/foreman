package stats

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"foreman/internal/testkit"
)

func claudePrompt(at time.Time) string {
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"go on"}}`, at.Format(time.RFC3339Nano))
}

func claudeToolResult(at time.Time) string {
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result","content":"ok"}]}}`, at.Format(time.RFC3339Nano))
}

func sum(samples []sample) tally {
	var t tally
	for _, s := range samples {
		t.add(s.tally)
	}
	return t
}

// A Claude Code conversation gives each message's tokens once, priced by its model, and the
// time the agent worked: not the wait for my next prompt, nor a gap too long to be work.
func TestClaudeSamples(t *testing.T) {
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	lines := strings.Join([]string{
		claudePrompt(at(0)),
		// Written twice, a block of its content each: the tokens it ended with count, once.
		testkit.ClaudeMsg(at(10), "a", "claude-opus-5-5", 100, 10, 1000, 2000),
		testkit.ClaudeMsg(at(12), "a", "claude-opus-5-5", 100, 50, 1000, 2000),
		claudeToolResult(at(60)),
		testkit.ClaudeMsg(at(90), "b", "claude-fable-5-2", 10, 100, 0, 0),
		testkit.ClaudeMsg(at(95), "s", "<synthetic>", 0, 0, 0, 0),
		// It waited for me from 95 to 600.
		claudePrompt(at(600)),
		testkit.ClaudeMsg(at(630), "c", "some-other-model", 5, 5, 0, 0),
		// The machine slept for 40 minutes.
		claudeToolResult(at(3030)),
		testkit.ClaudeMsg(at(3040), "d", "claude-opus-5-5", 1, 1, 0, 0),
		`{"type":"api-request-blob","note":"a line that names an \"assistant\" and isn't one"}`,
		"not json",
	}, "\n")
	got := sum(claudeSamples(strings.NewReader(lines), true))
	want := tally{In: 116, Out: 156, CacheRead: 1000, CacheWrite: 2000, Unpriced: 10, Seconds: 135,
		Cost: (100*4+50*20+1000*0.2+2000*8)/1e6 + (10*8+100*40)/1e6 + (1*4+1*20)/1e6}
	if got.In != want.In || got.Out != want.Out || got.CacheRead != want.CacheRead || got.CacheWrite != want.CacheWrite ||
		got.Unpriced != want.Unpriced || got.Seconds != want.Seconds || !testkit.Near(got.Cost, want.Cost) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// A subagent works while its caller waits: its tokens count, its time doesn't.
	if sub := sum(claudeSamples(strings.NewReader(lines), false)); sub.Seconds != 0 || sub.Tokens() != want.Tokens() {
		t.Errorf("a subagent's: %+v; want the same tokens and no time", sub)
	}
	// A cache write that doesn't say how long it is kept is one of five minutes; fast mode costs double.
	short := `{"type":"assistant","timestamp":"2026-11-20T09:00:00Z","message":{"id":"e","model":"claude-opus-5-5","usage":{"cache_creation_input_tokens":1000%s}}}`
	if got := sum(claudeSamples(strings.NewReader(fmt.Sprintf(short, "")), true)); !testkit.Near(got.Cost, 1000*4*1.25/1e6) {
		t.Errorf("a five-minute write cost %v", got.Cost)
	}
	if got := sum(claudeSamples(strings.NewReader(fmt.Sprintf(short, `,"speed":"fast"`)), true)); !testkit.Near(got.Cost, 2*1000*4*1.25/1e6) {
		t.Errorf("in fast mode it cost %v", got.Cost)
	}
}

func TestStatFigures(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{Money(0), "$0.00"}, {Money(0.004), "<$0.01"}, {Money(12.396), "$12.40"},
		{TokenCount(950), "950"}, {TokenCount(81_240), "81.2k"}, {TokenCount(63_000_000), "63M"}, {TokenCount(999_600), "1M"},
		{WorkTime(0), "0m"}, {WorkTime(20), "<1m"}, {WorkTime(45 * 60), "45m"}, {WorkTime(3*3600 + 12*60), "3h 12m"},
		{PeriodName(1), "today"}, {PeriodName(7), "7 days"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
	if p, ok := priceOf("claude-opus-5-5-20261101"); !ok || p.in != 4 {
		t.Errorf("a dated Opus 5.5: %+v, %t; want Opus 5.5's price, not Opus 5's", p, ok)
	}
	if p, ok := priceOf("claude-opus-5-6"); !ok || p != (price{4, 20, 0.20}) {
		t.Errorf("Opus 5.6: %+v, %t; want its own price, not Opus 5's", p, ok)
	}
	if p, ok := priceOf("claude-sonnet-5-6"); !ok || p != (price{2, 10, 0.10}) {
		t.Errorf("Sonnet 5.6: %+v, %t; want its own price, not Sonnet 5's", p, ok)
	}
}
