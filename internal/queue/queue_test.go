package queue

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"foreman/internal/github"
	"foreman/internal/paths"
	"foreman/internal/rex"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

func TestQueueItems(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	report := func(key string, files ...string) {
		dir := state.EvidenceDir(key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range append(files, "report.md") {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("# done\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	report("FLD-1", "01-list.png", "demo.webm", "tui.txt")
	report("repo#7")
	report("FLD-4")
	s := state.State{
		Dispatched: map[string]state.Dispatched{
			"FLD-1": {Dir: "/w/1", Session: "s1"}, "FLD-2": {Dir: "/w/2", Session: "s2"}, "FLD-3": {Dir: "/w/3", Session: "s3"},
			"FLD-4": {Dir: "/w/4", Session: "s4"}, "repo#7": {Dir: "/w/7", Session: "s7"}, "FLD-5": {Dir: "/w/5", Session: "s5"},
		},
		Dismissed: map[string]string{},
	}
	// FLD-2 asks, FLD-3 works, FLD-5 finished without a report, FLD-4's session is closed.
	sessions := []rex.Session{{ID: "s1", Label: "fld-1-a", State: "done"}, {ID: "s2", Label: "fld-2-b", State: "blocked"}, {ID: "s3", Label: "fld-3-c", State: "working"}, {ID: "s7", Label: "review-repo-7", State: "idle"}, {ID: "s5", Label: "fld-5-e", State: "done"}}
	prs := []github.Pr{
		{Key: "repo#9", Mine: true, CI: "failed", Failing: []string{"test"}},
		{Key: "repo#10", Mine: true, Review: "approved", CI: "passed"},
		{Key: "repo#11", Category: "Blocked"},
	}
	groups := func(items []Item) map[string]Group {
		out := map[string]Group{}
		for _, it := range items {
			out[it.Key] = it.Group
		}
		return out
	}
	items := Items(s, sessions, prs)
	want := map[string]Group{"FLD-2": NeedsYou, "repo#9": NeedsYou, "FLD-1": ToReview, "FLD-4": ToReview, "repo#7": ToReview, "repo#10": ToReview, "FLD-3": Working, "FLD-5": Idle}
	if got := groups(items); !maps.Equal(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
	// Agents that ask come before my PRs.
	if items[0].Key != "FLD-2" || items[1].Key != "repo#9" || items[len(items)-1].Key != "FLD-5" {
		t.Errorf("order = %v", items)
	}
	first := items[slices.IndexFunc(items, func(it Item) bool { return it.Key == "FLD-1" })]
	if first.Shots != 2 || first.Videos != 1 {
		t.Errorf("FLD-1 evidence = %d shots, %d videos", first.Shots, first.Videos)
	}

	// Marking reviewed moves a report down to idle, or closed once its session goes; it stays listed.
	s.Dismissed["FLD-1"] = first.Sig
	if got := groups(Items(s, sessions, prs))["FLD-1"]; got != Idle {
		t.Errorf("reviewed FLD-1 = %v, want idle", got)
	}
	sessions = slices.DeleteFunc(sessions, func(r rex.Session) bool { return r.ID == "s1" })
	if got, ok := groups(Items(s, sessions, prs))["FLD-1"]; !ok || got != Closed {
		t.Errorf("FLD-1 with its session closed = %v (listed %t), want closed", got, ok)
	}
	// Its report written again says nothing new until its outcome or its question does.
	for _, tc := range []struct {
		name, report string
		want         Group
	}{
		{"with more to read", "# done\n\nMore of it\n", Closed},
		{"with a question", "# done\n\n## Question\n\nWhich one?\n", ToReview},
		{"with another outcome", "# done again\n", ToReview},
	} {
		file := filepath.Join(state.EvidenceDir("FLD-1"), "report.md")
		if err := os.WriteFile(file, []byte(tc.report), 0o644); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(time.Minute)
		if err := os.Chtimes(file, later, later); err != nil {
			t.Fatal(err)
		}
		if got := groups(Items(s, sessions, prs))["FLD-1"]; got != tc.want {
			t.Errorf("FLD-1 written again %s = %v, want %v", tc.name, got, tc.want)
		}
	}
	// A reviewed PR waits with the rest until what it waits on changes.
	pr := items[slices.IndexFunc(items, func(it Item) bool { return it.Kind == PrItem && it.Key == "repo#9" })]
	s.Dismissed[pr.DismissKey()] = pr.Sig
	if got := groups(Items(s, sessions, prs))["repo#9"]; got != Waiting {
		t.Errorf("reviewed repo#9 = %v, want waiting", got)
	}

	// A review agent and its PR share a key; marking the PR reviewed leaves the agent's report.
	s.Dispatched["repo#9"] = state.Dispatched{Dir: "/w/9"}
	report("repo#9")
	agent := slices.IndexFunc(Items(s, sessions, prs), func(it Item) bool { return it.Kind == AgentItem && it.Key == "repo#9" })
	if got := Items(s, sessions, prs)[agent].Group; got != ToReview {
		t.Errorf("repo#9's agent = %v after its PR was marked reviewed, want review", got)
	}

	// A closed agent can be dropped; it shows again when its session reopens.
	s.Change("FLD-4", func(d *state.Dispatched) { d.Hidden = true })
	if _, ok := groups(Items(s, sessions, prs))["FLD-4"]; ok {
		t.Error("hidden FLD-4 still listed")
	}
	sessions = append(sessions, rex.Session{ID: "s4", Label: "fld-4-d", State: "idle"})
	if _, ok := groups(Items(s, sessions, prs))["FLD-4"]; !ok {
		t.Error("FLD-4 not listed with its session open again")
	}
}

// Where an agent's row sits, by what its session shows and what came of its work.
func TestQueueGroupOfAnAgent(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "rf/fld-1-x")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	start := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
	pr := github.Pr{Key: "app#7", Mine: true, Branch: "rf/fld-1-x", Checkout: dir, Head: testkit.Git(t, dir, "rev-parse", "HEAD")}
	unpushed := pr
	unpushed.Head = start
	testkit.MarkDispatched(t, "FLD-1", dir)
	file := filepath.Join(state.EvidenceDir("FLD-1"), "report.md")
	const done, asks = "# done\n", "# done\n\n## Question\n\nWhich one?\n"
	for _, tc := range []struct {
		name   string
		report string
		marked bool
		prs    []github.Pr
		change func(*state.Dispatched)
		// The group with the session closed, done, idle, working, blocked and failed.
		want [6]Group
	}{
		{"no report", "", false, nil, nil, [6]Group{Closed, Idle, Idle, Working, NeedsYou, NeedsYou}},
		{"a report", done, false, nil, nil, [6]Group{ToReview, ToReview, ToReview, Working, NeedsYou, NeedsYou}},
		{"a report I marked", done, true, nil, nil, [6]Group{Closed, Idle, Idle, Working, NeedsYou, NeedsYou}},
		{"a question", asks, false, nil, nil, [6]Group{ToReview, ToReview, ToReview, Working, NeedsYou, NeedsYou}},
		{"its work in a PR", done, false, []github.Pr{pr}, nil, [6]Group{Closed, Idle, Idle, Working, NeedsYou, NeedsYou}},
		{"a question about work in a PR", asks, false, []github.Pr{pr}, nil, [6]Group{ToReview, ToReview, ToReview, Working, NeedsYou, NeedsYou}},
		{"a commit past its PR", done, false, []github.Pr{unpushed}, nil, [6]Group{ToReview, ToReview, ToReview, Working, NeedsYou, NeedsYou}},
		{"its worktree kept once its PR merged", done, false, nil, func(d *state.Dispatched) { d.PrEnded, d.Kept = "merged", "untracked files" },
			[6]Group{ToReview, ToReview, ToReview, Working, NeedsYou, NeedsYou}},
		{"its ticket done", done, false, nil, func(d *state.Dispatched) { d.Ended = "done" }, [6]Group{ToReview, ToReview, ToReview, Working, NeedsYou, NeedsYou}},
	} {
		if err := os.WriteFile(file, []byte(tc.report), 0o644); err != nil {
			t.Fatal(err)
		}
		if tc.report == "" {
			_ = os.Remove(file)
		}
		for n, agent := range []string{"", "done", "idle", "working", "blocked", "error"} {
			s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: dir, Session: "s1", StartedFrom: start}}, Dismissed: map[string]string{}}
			if tc.change != nil {
				s.Change("FLD-1", tc.change)
			}
			var sessions []rex.Session
			if agent != "" {
				sessions = []rex.Session{{ID: "s1", Label: "fld-1", State: agent}}
			}
			item := func() Item {
				items := Items(s, sessions, tc.prs)
				return items[slices.IndexFunc(items, func(it Item) bool { return it.Kind == AgentItem })]
			}
			if tc.marked && agent != "blocked" && agent != "error" {
				s.Dismissed["FLD-1"] = item().Sig
			}
			if got := item().Group; got != tc.want[n] {
				t.Errorf("%s, session %q: %v, want %v", tc.name, agent, got, tc.want[n])
			}
		}
	}
}

// A draft waits on me once the agent whose work it holds is done with it, until I mark it.
func TestQueueDraftToMarkReady(t *testing.T) {
	testkit.TempState(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q", "-b", "rf/fld-1-x")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	start := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
	p := github.Pr{Key: "app#7", Mine: true, Draft: true, Branch: "rf/fld-1-x", Checkout: dir, Head: testkit.Git(t, dir, "rev-parse", "HEAD")}
	testkit.MarkDispatched(t, "FLD-1", dir)
	if err := os.WriteFile(filepath.Join(state.EvidenceDir("FLD-1"), "report.md"), []byte("# done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: dir, Session: "s1", StartedFrom: start, Pr: p.Key}}, Dismissed: map[string]string{}}
	row := func(agent string, p github.Pr) Item {
		items := Items(s, []rex.Session{{ID: "s1", Label: "fld-1", State: agent}}, []github.Pr{p})
		return items[slices.IndexFunc(items, func(it Item) bool { return it.Kind == PrItem })]
	}
	if it := row("working", p); it.Group != Waiting {
		t.Errorf("while its agent works: %v, %q", it.Group, it.Wait)
	}
	it := row("done", p)
	if it.Group != ToReview || it.Wait != "draft to mark ready" || it.Next.Do != StepReady {
		t.Errorf("its agent done: %v, %q, next %q", it.Group, it.Wait, it.Next.Do)
	}
	s.Dismissed[PrDismissKey(p.Key)] = it.Sig
	if it := row("done", p); it.Group != Waiting {
		t.Errorf("marked: %v", it.Group)
	}
	if stale := StaleDismissals(s, []github.Pr{p}); len(stale) != 0 {
		t.Errorf("its mark is dropped: %q", stale)
	}
	news := p
	news.News, news.NewsAt = "a comment", time.Now()
	if it := row("done", news); it.Group != ToReview || it.News == "" {
		t.Errorf("with news: %v, %q", it.Group, it.News)
	}

	// Its CI sent back to the agent, it waits on that one while it works.
	failed := p
	failed.CI = "failed"
	s.Change("FLD-1", func(d *state.Dispatched) { d.CIAsked = p.Head })
	if it := row("working", failed); it.Group != Waiting || it.Next.Do != "" || !strings.HasSuffix(it.Wait, "FLD-1 is on it") {
		t.Errorf("its CI being fixed: %v, %q, next %q", it.Group, it.Wait, it.Next.Do)
	}
	if it := row("done", failed); it.Next.Do != StepCI {
		t.Errorf("its CI failed, nobody on it: next %q", it.Next.Do)
	}

	// A fix at work beside its ticket's agent holds the draft back, whichever is read first.
	delete(s.Dismissed, PrDismissKey(p.Key))
	s.Dispatched["fix:app#7"] = state.Dispatched{Dir: dir, Session: "s2", StartedFrom: start}
	for range 30 {
		items := Items(s, []rex.Session{{ID: "s1", Label: "fld-1", State: "done"}, {ID: "s2", Label: "fix-app-7", State: "working"}}, []github.Pr{p})
		if it := items[slices.IndexFunc(items, func(it Item) bool { return it.Kind == PrItem })]; it.Group != Waiting {
			t.Fatalf("a fix still on it: %v, %q", it.Group, it.Wait)
		}
	}
}

// Within a group a repo's items sit together, the repo with the newest report first.
func TestQueueGroupsByRepo(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	at := time.Now()
	report := func(key string, ago time.Duration) {
		dir := state.EvidenceDir(key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "report.md")
		if err := os.WriteFile(p, []byte("# done\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at.Add(-ago), at.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	report("FLD-1", 3*time.Minute)       // app, oldest
	report("task:tool-1", 2*time.Minute) // tool
	report("FLD-2", time.Minute)         // app, newest
	s := state.State{
		Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/gone/app-fld-1"}, "FLD-2": {Dir: "/gone/app-fld-2"}, "task:tool-1": {Dir: "/gone/tool-task-1"}},
		Dismissed:  map[string]string{},
	}
	var got []string
	for _, it := range Items(s, nil, nil) {
		got = append(got, it.Repo+" "+it.Key)
	}
	if want := []string{"app FLD-2", "app FLD-1", "tool task:tool-1"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

// A PR that asks for my review is listed, the longest-waiting first, until I mark it, and again once
// it asks anew. The agent reviewing it stands for it while that one works or has something for me.
func TestQueueListsReviewsOwed(t *testing.T) {
	old := paths.EvidenceRoot
	paths.EvidenceRoot = t.TempDir()
	t.Cleanup(func() { paths.EvidenceRoot = old })
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	ask := func(key string, on time.Time) github.Pr {
		return github.Pr{Key: key, Requested: true, Assignee: "ana", Since: on}
	}
	draft, mine := ask("app#4", at), ask("app#5", at)
	draft.Draft, mine.Mine = true, true
	prs := []github.Pr{ask("app#1", at.Add(time.Hour)), ask("tool#2", at), {Key: "app#3", Assignee: "ana"}, draft, mine}
	s := state.State{Dispatched: map[string]state.Dispatched{}, Dismissed: map[string]string{}}
	owed := func(sessions ...rex.Session) string {
		var out []string
		for _, it := range Items(s, sessions, prs) {
			if it.Group == Owed {
				out = append(out, it.Key+" "+it.Wait)
			}
		}
		return strings.Join(out, ", ")
	}
	if got := owed(); got != "tool#2 ana asks, app#1 ana asks" {
		t.Errorf("owed: %q", got)
	}
	s.Dismissed["pr:app#1"] = Items(s, nil, prs[:1])[0].Sig
	if got := owed(); got != "tool#2 ana asks" {
		t.Errorf("one marked: %q", got)
	}
	if got := StaleDismissals(s, prs); len(got) != 0 {
		t.Errorf("forgets %q, which would show again", got)
	}
	prs[0].Since = at.Add(2 * time.Hour)
	if got := owed(); got != "tool#2 ana asks, app#1 ana asks" {
		t.Errorf("asked again: %q", got)
	}
	s.Dispatched["tool#2"] = state.Dispatched{Dir: "/w/2", Session: "s2", Drafted: "https://x/2#r", DraftedAt: at.Add(time.Hour)}
	if got := owed(rex.Session{ID: "s2", State: "working"}); got != "app#1 ana asks" {
		t.Errorf("under review: %q", got)
	}
	if got := owed(rex.Session{ID: "s2", State: "idle"}); got != "tool#2 draft to submit, app#1 ana asks" {
		t.Errorf("drafted: %q", got)
	}
	prs[1].Since = at.Add(3 * time.Hour)
	if got := owed(rex.Session{ID: "s2", State: "idle"}); got != "app#1 ana asks, tool#2 ana asks" {
		t.Errorf("asked again since it was drafted: %q", got)
	}
}

func TestFindSession(t *testing.T) {
	sessions := []rex.Session{
		{ID: "session:a", Label: "fld-1704", State: "done"},
		{ID: "session:b", Label: "review-reports-app-1185-x", State: "idle"},
		{ID: "session:d", Label: "fix-reports-app-1185-address-review", State: "idle"},
		{ID: "session:c", Label: "fld-17040-other", State: "working"},
	}
	for _, tc := range []struct{ key, recorded, want string }{
		{"FLD-1704", "session:c", "session:c"},                 // the recorded ID wins
		{"FLD-1704", "fld-1704-test-work-orders", "session:a"}, // renamed: matched by the key
		{"reports-app#1185", "gone", "session:b"},
		{"fix:reports-app#1185", "gone", "session:d"}, // a fix's session isn't its review's
		{"FLD-170", "", ""},                           // a prefix of another key doesn't match
		{"FLD-1679", "", ""},
	} {
		got, _ := rex.FindSession(sessions, tc.key, tc.recorded)
		if got.ID != tc.want {
			t.Errorf("findSession(%s, %s) = %q, want %q", tc.key, tc.recorded, got.ID, tc.want)
		}
	}
	s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1704": {Dir: "/w", Session: "fld-1704-test-work-orders"}, "FLD-1679": {Dir: "/w"}}}
	if got := SessionFixes(s, sessions); !maps.Equal(got, map[string]string{"FLD-1704": "session:a"}) {
		t.Errorf("sessionFixes = %v", got)
	}
}

func TestStaleDismissals(t *testing.T) {
	s := state.State{
		Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1"}},
		Dismissed:  map[string]string{"FLD-1": "a", "FLD-9": "b", "pr:repo#2": "c", "pr:repo#3": "d", "pr:repo#4": "f", "repo#2": "e"},
	}
	// A mark on what someone wrote on a PR holds while that is the last word there.
	prs := []github.Pr{{Key: "repo#2", Mine: true, Category: "Blocked"}, {Key: "repo#3", Mine: true, Category: "In Progress"}, {Key: "repo#4", Mine: true, Category: "To Do", News: "ana commented"}}
	got := StaleDismissals(s, prs)
	slices.Sort(got)
	if !slices.Equal(got, []string{"FLD-9", "pr:repo#3", "repo#2"}) {
		t.Errorf("staleDismissals = %v", got)
	}
}

// A prompt taller than the seen lines reaches up to the rule above it; a short one is the seen lines.
func TestPaneAsks(t *testing.T) {
	var cmd []string
	for n := range 15 {
		cmd = append(cmd, fmt.Sprintf("   echo %d", n))
	}
	tall := "earlier output\n" + strings.Repeat("─", 30) + "\n Bash command\n" + strings.Join(cmd, "\n") +
		"\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"
	got := PaneAsks(tall)
	if len(got) != 19 || got[0] != " Bash command" || got[len(got)-1] != "   2. No" {
		t.Errorf("tall prompt: %q", got)
	}
	// Claude Code 2.1's prompt, as captured: dashed rules split it within the seen lines, and its
	// header sits above them, under the solid rule.
	solid, dashed := strings.Repeat("─", 80), strings.Repeat("╌", 80)
	claude := "  ⎿  $ touch /tmp/fw-demo/hello.txt\n\n" + solid + "\n Bash command\n Tip: auto mode handles these prompts for you\n below\n" +
		" Create empty hello.txt file\n" + dashed + "\n touch /tmp/fw-demo/hello.txt\n" + dashed + "\n Do you want to proceed?\n" +
		" ❯ 1. Yes\n   2. Yes, and always allow access to /tmp/fw-demo from this project\n   3. Yes, and switch to auto mode\n   4. No\n\n" +
		" Esc to cancel · Tab to amend\n"
	got = PaneAsks(claude)
	if len(got) != 11 || got[0] != " Bash command" || got[4] != " touch /tmp/fw-demo/hello.txt" || got[10] != " Esc to cancel · Tab to amend" {
		t.Errorf("Claude Code's prompt: %q", got)
	}
	short := strings.Repeat("line\n", 30) + "Pick one\n1. a\n2. b\n"
	if got := PaneAsks(short); len(got) != seenLines || got[seenLines-1] != "2. b" {
		t.Errorf("short prompt: %q", got)
	}
}

// A seen token covers the agent's state and its pane's last lines, not output further up.
func TestSeenToken(t *testing.T) {
	var older []string
	for n := range 30 {
		older = append(older, fmt.Sprintf("output %d", n))
	}
	prompt := "Bash command\n  rm -rf dist\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	screen := strings.Join(older, "\n") + "\n" + prompt
	token := SeenToken("blocked", screen)
	if !strings.HasPrefix(token, "blocked-") || len(token) != len("blocked-")+8 {
		t.Errorf("token = %q", token)
	}
	for name, same := range map[string]string{
		"a clock further up":  strings.Replace(screen, "output 2\n", "output 2 12:31\n", 1),
		"padding":             strings.ReplaceAll(screen, "\n", "  \n") + "\n\n",
		"blank lines between": strings.Replace(screen, "Esc to cancel", "\n\nEsc to cancel", 1),
	} {
		if got := SeenToken("blocked", same); got != token {
			t.Errorf("%s changed the token: %s, was %s", name, got, token)
		}
	}
	answered := strings.Join(older, "\n") + "\n⏺ Bash(rm -rf dist)\n✻ Working… (2s)\n❯ \n"
	for name, other := range map[string]string{
		"the prompt answered": SeenToken("blocked", answered),
		"the state":           SeenToken("idle", screen),
	} {
		if other == token {
			t.Errorf("%s left the token as it was", name)
		}
	}
	if got := SeenToken("", ""); got != SeenToken("", "\n \n") || !strings.HasPrefix(got, "closed-") {
		t.Errorf("an empty pane: %q", got)
	}
}

// A mark on an agent that asks holds for what it asked: neither another prompt nor the same one after
// it worked again stays hidden.
func TestReviewedStop(t *testing.T) {
	testkit.TempState(t)
	s := state.State{Dispatched: map[string]state.Dispatched{"FLD-1": {Dir: "/w/1", Session: "s1"}}, Dismissed: map[string]string{}}
	item := func(status, kind, msg string) Item {
		return Items(s, []rex.Session{{ID: "s1", Label: "fld-1-a", State: status, Kind: kind, Msg: msg}}, nil)[0]
	}
	asks := item("blocked", "permission", "wants to run git push")
	s.Dismissed["FLD-1"] = asks.Sig
	if it := item("blocked", "permission", "wants to run git push"); it.Group != Idle {
		t.Errorf("marked: under %v, want idle", it.Group)
	}
	for _, it := range []Item{item("blocked", "permission", "wants to run rm"), item("blocked", "question", "wants to run git push"), item("error", "", "")} {
		if it.Group != NeedsYou {
			t.Errorf("%s %s %q after the mark: under %v, want needs you", it.Agent, it.Waits, it.Doing, it.Group)
		}
	}
	if got := PassedStops(s, []Item{asks}); len(got) != 0 {
		t.Errorf("still asking: forgets %v", got)
	}
	works := item("working", "", "")
	if got := PassedStops(s, []Item{works}); !slices.Equal(got, []string{"FLD-1"}) {
		t.Errorf("at work again: forgets %v, want FLD-1's mark", got)
	}
	s.Dismissed["FLD-1"] = "a report's mark"
	if got := PassedStops(s, []Item{works}); len(got) != 0 {
		t.Errorf("a report's mark: forgets %v", got)
	}
}
