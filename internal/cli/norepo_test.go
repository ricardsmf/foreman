package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	lua "github.com/yuin/gopher-lua"

	"foreman/internal/agents"
	"foreman/internal/git"
	"foreman/internal/paths"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// A task with no repo runs in a scratch directory of its own, keyed task:<n> apart from the repos'
// numbers, and its agent answers in the report with nothing to commit.
func TestTaskWithoutARepo(t *testing.T) {
	f := rextest.Use(t)
	testkit.TempState(t)
	if err := RunDispatch([]string{"--agent", "claude", "What does the queue's g key do?"}); err != nil {
		t.Fatal(err)
	}
	d, ok := state.Load().Dispatched["task:1"]
	want := filepath.Join(filepath.Dir(paths.StateFile), "tasks", "task-1")
	if !ok || d.Dir != want || !paths.Exists(d.Dir) || git.MainCheckout(d.Dir) != "" || d.Agent != agents.Claude {
		t.Fatalf("dispatched %+v (%t), want it in %s", d, ok, want)
	}
	if _, ok := f.Cmds["task-1-what-does-the"]; !ok {
		t.Errorf("sessions started: %v", f.Cmds)
	}
	b, err := os.ReadFile(agents.PromptFile("task:1"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(b)
	for _, want := range []string{
		`# task:1: "What does the queue's g key do?"`,
		"no repo",
		"Working directory: " + want,
		"## Task\n\nWhat does the queue's g key do?",
		"put the question in your report",
		state.EvidenceDir("task:1") + "/report.md",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, prompt)
		}
	}
	for _, not := range []string{"Branch:", "**Commit**", "foreman oracle"} {
		if strings.Contains(prompt, not) {
			t.Errorf("the prompt has %q:\n%s", not, prompt)
		}
	}

	if err := RunDispatch([]string{"--agent", "claude", "another"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Load().Dispatched["task:2"]; !ok {
		t.Error("the second task with no repo isn't task:2")
	}
	if key, _, _ := state.NewTaskKey("/w/foreman"); key != "task:foreman-1" {
		t.Errorf("a repo's task after two with no repo: %s", key)
	}
	if err := RunDispatch([]string{"--no-worktree", "do it"}); err == nil {
		t.Error("--no-worktree took a task with no repo")
	}

	for _, dir := range []string{want, "/gone/task-1"} {
		if got := git.RepoOf("task:1", dir); got != "" {
			t.Errorf("repoOf(task:1, %s) = %q", dir, got)
		}
	}
}

// The palette offers no repo after the repos, with the agent a task with no repo starts on, and
// dispatches without --repo.
func TestPaletteTaskWithoutARepo(t *testing.T) {
	h := newRexHost(t)
	paletteRepos(t, h)
	if _, err := state.Update(func(s *state.State) { s.AgentByRepo[""] = agents.Auto }); err != nil {
		t.Fatal(err)
	}
	h.answers = []func(*lua.LTable) (lua.LValue, string){
		func(spec *lua.LTable) (lua.LValue, string) {
			got := items(spec)
			if len(got) != 3 || got[2] != "none|No repo|" {
				t.Errorf("repos offered: %q, want No repo last", got)
			}
			return lua.LString("none"), ""
		},
		func(spec *lua.LTable) (lua.LValue, string) {
			if got := items(spec); len(got) == 0 || got[0] != agents.Auto+"|"+agents.Auto+"|" {
				t.Errorf("agents offered: %q, want %s first", got, agents.Auto)
			}
			if title := spec.RawGetString("title").String(); title != "Agent, with no repo" {
				t.Errorf("the agent prompt is titled %q", title)
			}
			return lua.LString(agents.Claude), ""
		},
		answer("what is x?"),
	}
	if err := h.do("foreman_task", map[string]string{"block_id": "block:1"}); err != nil {
		t.Fatal(err)
	}
	if len(h.started) != 1 {
		t.Fatalf("started %d commands, want the dispatch", len(h.started))
	}
	got := h.started[0]
	if want := `foreman dispatch --notify --agent "$FOREMAN_AGENT" -- "$FOREMAN_TASK"`; len(got.argv) != 3 || got.argv[2] != want {
		t.Errorf("started %q", got.argv)
	}
	a, err := parseDispatchArgs([]string{"--notify", "--agent", got.env["FOREMAN_AGENT"], "--", got.env["FOREMAN_TASK"]}, nil)
	if err != nil || a.repo != "" || a.text != "what is x?" {
		t.Errorf("foreman dispatch reads %+v, %v", a, err)
	}
}
