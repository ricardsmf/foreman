package testkit

// Test helpers the packages' tests share: a state file and a home of their own, git repos,
// the event log, and how a screen looks.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"foreman/internal/paths"
	"foreman/internal/state"
)

// LoggedEvents reads the event log beside the state file, failing on a line that isn't whole JSON.
func LoggedEvents(t *testing.T) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(filepath.Dir(paths.StateFile), "events.jsonl"))
	if err != nil {
		t.Fatalf("the event log: %v", err)
	}
	defer func() { _ = f.Close() }()
	var out []map[string]any
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if len(line) == 0 && err != nil {
			break
		}
		var e map[string]any
		if json.Unmarshal(line, &e) != nil || line[len(line)-1] != '\n' {
			t.Fatalf("line %d isn't whole: %.80q…", n, line)
		}
		out = append(out, e)
	}
	return out
}

func EventsOf(evs []map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, e := range evs {
		if e["kind"] == kind {
			out = append(out, e)
		}
	}
	return out
}

// Git runs git in dir for test setup.
func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TempState points the state file and the evidence at a temporary directory.
func TempState(t *testing.T) {
	t.Helper()
	oldState, oldEvidence := paths.StateFile, paths.EvidenceRoot
	dir := t.TempDir()
	paths.StateFile, paths.EvidenceRoot = filepath.Join(dir, "state.json"), filepath.Join(dir, "evidence")
	t.Cleanup(func() { paths.StateFile, paths.EvidenceRoot = oldState, oldEvidence })
}

// MarkDispatched records a dispatch with a report, as one that ran would leave it.
func MarkDispatched(t *testing.T, key, dir string) {
	t.Helper()
	if _, err := state.Update(func(s *state.State) { s.Dispatched[key] = state.Dispatched{Dir: dir, Title: key} }); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state.EvidenceDir(key), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state.EvidenceDir(key), "report.md"), []byte("# done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// SkillRepo is a checkout with the given skills; a name ending in ! is one only I can invoke.
func SkillRepo(t *testing.T, skills ...string) string {
	t.Helper()
	repo := t.TempDir()
	for _, s := range skills {
		head := "---\nname: " + strings.TrimSuffix(s, "!") + "\n"
		if strings.HasSuffix(s, "!") {
			head += "disable-model-invocation: true\n"
		}
		dir := filepath.Join(repo, ".claude", "skills", strings.TrimSuffix(s, "!"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// The body repeats the key: only the frontmatter counts.
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(head+"---\n\ndisable-model-invocation: true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func Key(name string) tea.KeyPressMsg {
	switch name {
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "home":
		return tea.KeyPressMsg{Code: tea.KeyHome}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "alt+backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt}
	case "alt+left":
		return tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModAlt}
	case "ctrl+u":
		return tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}
	case "ctrl+k":
		return tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl}
	}
	return tea.KeyPressMsg{Code: []rune(name)[0], Text: name}
}

// GitCheckout makes a main checkout and a worktree of it under a temp dir, as git lays them out.
func GitCheckout(t *testing.T, repo, worktree string) (main, wt string) {
	t.Helper()
	root := t.TempDir()
	main, wt = filepath.Join(root, repo), filepath.Join(root, worktree)
	gitdir := filepath.Join(main, ".git", "worktrees", worktree)
	if err := os.MkdirAll(gitdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return main, wt
}

// Looks is a screen as the terminal shows it: each line's text, then the runs of cells that carry
// a style, by column, with their colours and attributes. Two encodings of one look read the same.
func Looks(s string) string {
	var b strings.Builder
	for _, line := range uv.NewStyledString(s).Lines(ansi.WcWidth) {
		var text strings.Builder
		var runs []string
		from, last := 0, ""
		end := func(to int) {
			if last != "" {
				runs = append(runs, fmt.Sprintf("%d-%d %s", from, to-1, last))
			}
		}
		for x, c := range line {
			text.WriteString(c.Content)
			if s := styleOf(c.Style); s != last {
				end(x)
				from, last = x, s
			}
		}
		end(len(line))
		b.WriteString(strings.TrimRight(text.String(), " ") + "\n")
		for _, r := range runs {
			b.WriteString("    " + r + "\n")
		}
	}
	return b.String()
}

func styleOf(s uv.Style) string {
	var parts []string
	if s.Fg != nil {
		parts = append(parts, "fg="+ColourName(s.Fg))
	}
	if s.Bg != nil {
		parts = append(parts, "bg="+ColourName(s.Bg))
	}
	for _, a := range []struct {
		bit  uint8
		name string
	}{{uv.AttrBold, "bold"}, {uv.AttrFaint, "faint"}, {uv.AttrItalic, "italic"}, {uv.AttrReverse, "reverse"}} {
		if s.Attrs&a.bit != 0 {
			parts = append(parts, a.name)
		}
	}
	if s.Underline != 0 {
		parts = append(parts, "underline")
	}
	return strings.Join(parts, " ")
}

func ColourName(c color.Color) string {
	switch c := c.(type) {
	case ansi.BasicColor:
		return fmt.Sprintf("ansi%d", c)
	case ansi.IndexedColor:
		return fmt.Sprintf("index%d", c)
	}
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}

// TempHome moves home, where the agents keep their conversations, to a temp dir.
func TempHome(t *testing.T) {
	t.Helper()
	oldHome := paths.Home
	paths.Home = t.TempDir()
	t.Cleanup(func() { paths.Home = oldHome })
}

// ClaudeMsg is an assistant message as Claude Code writes it: write is kept an hour.
func ClaudeMsg(at time.Time, id, model string, in, out, read, write int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"model":%q,"content":[],"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d,"ephemeral_5m_input_tokens":0}}}}`,
		at.Format(time.RFC3339Nano), id, model, in, out, read, write, write)
}

func Near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
