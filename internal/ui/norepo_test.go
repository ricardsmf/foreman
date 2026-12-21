package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"foreman/internal/agents"
	"foreman/internal/cli"
	"foreman/internal/git"
	"foreman/internal/jira"
	"foreman/internal/paths"
	"foreman/internal/queue"
	"foreman/internal/rex/rextest"
	"foreman/internal/state"
	"foreman/internal/testkit"
)

// A task with no repo runs in a scratch directory of its own, keyed task:<n> apart from the repos'
// numbers, and its agent answers in the report with nothing to commit.
func TestTaskWithoutARepo(t *testing.T) {
	f := rextest.Use(t)
	testkit.TempState(t)
	if err := cli.RunDispatch([]string{"--agent", "claude", "What does the queue's g key do?"}); err != nil {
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

	if err := cli.RunDispatch([]string{"--agent", "claude", "another"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Load().Dispatched["task:2"]; !ok {
		t.Error("the second task with no repo isn't task:2")
	}
	if key, _, _ := state.NewTaskKey("/w/foreman"); key != "task:foreman-1" {
		t.Errorf("a repo's task after two with no repo: %s", key)
	}
	if err := cli.RunDispatch([]string{"--no-worktree", "do it"}); err == nil {
		t.Error("--no-worktree took a task with no repo")
	}

	for _, dir := range []string{want, "/gone/task-1"} {
		if got := git.RepoOf("task:1", dir); got != "" {
			t.Errorf("repoOf(task:1, %s) = %q", dir, got)
		}
	}
	if got := shortKey(queue.Item{Key: "task:1"}); got != "task 1" {
		t.Errorf("shortKey = %q", got)
	}
}

// The task form offers no repo after the repos; picking it dispatches a task with no repo and
// remembers the agent for it.
func TestTaskFormWithoutARepo(t *testing.T) {
	testkit.TempState(t)
	m := &Board{
		State:    state.State{RepoByProject: map[string]string{}, AgentByRepo: map[string]string{}},
		Repos:    []string{"/r/one", "/r/two"},
		Details:  map[string][]string{},
		DetailOK: map[string]bool{},
		Agents:   map[string]string{},
	}
	m.boardInput(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	f := m.form
	f.field = fieldRepo
	for range 3 {
		m.formInput(tea.KeyPressMsg{Code: tea.KeyRight})
	}
	if m.formRepo() != "" {
		t.Fatalf("the last choice is %q, want no repo", m.formRepo())
	}
	f.field = fieldContext
	m.paste("What is x?")
	if form := strings.Join(m.renderForm(100, 40), "\n"); !strings.Contains(form, "no repo") {
		t.Errorf("form:\n%s", form)
	}
	// The worktree option means nothing with no repo: it isn't shown, and tab passes it by.
	if form := strings.Join(m.renderForm(100, 40), "\n"); strings.Contains(form, "git worktree") {
		t.Errorf("the form offers a worktree with no repo:\n%s", form)
	}
	f.field = fieldAgent
	m.formInput(tea.KeyPressMsg{Code: tea.KeyTab})
	if f.field != fieldPoteto {
		t.Errorf("tab from the agent went to field %d, want poteto-mode %d", f.field, fieldPoteto)
	}
	m.formInput(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if f.field != fieldAgent {
		t.Errorf("shift+tab from poteto-mode went to field %d, want the agent", f.field)
	}
	f.field = fieldContext
	// Typing filters to it as well.
	f.repoQuery, f.repo = "no re", 0
	if choices := m.repoChoices(); len(choices) != 1 || choices[0] != "" {
		t.Errorf("no re filters to %q", choices)
	}
	if cmd := m.formInput(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil || !f.busy {
		t.Fatal("the task didn't dispatch")
	}
	if a, ok := state.Load().AgentByRepo[""]; !ok || a == "" {
		t.Errorf("the agent isn't remembered for no repo: %+v", state.Load().AgentByRepo)
	}
	// A ticket's form has no such choice.
	m.form = &form{row: issueRow(jira.Issue{Key: "FLD-1"})}
	if choices := m.repoChoices(); len(choices) != 2 {
		t.Errorf("a ticket's repos: %q", choices)
	}
}
