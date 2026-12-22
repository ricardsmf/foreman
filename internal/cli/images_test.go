package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foreman/internal/agents"
	"foreman/internal/dispatch"
	"foreman/internal/jira"
	"foreman/internal/jira/jiratest"
	"foreman/internal/state"
)

// A ticket's images are saved beside the prompt, which names them, on this machine and on a host.
// One that can't be downloaded is named without its link, and the dispatch goes on.
func TestDispatchHandsOverTheTicketsImages(t *testing.T) {
	_, repo := hostSetup(t, nil)
	const png = "\x89PNG\r\n\x1a\nmock"
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1":
			_, _ = w.Write([]byte(png))
		case "/2":
			_, _ = w.Write([]byte("<html>expired</html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer files.Close()
	j, f := jiratest.New(t, func(tool string, args map[string]any) (string, bool) {
		if tool == "getJiraIssue" {
			return `{"data":{"fields":{"attachment":[
				{"id":"1","filename":"../new screen.png","mimeType":"image/png"},
				{"id":"2","filename":"old.png","mimeType":"image/png"},
				{"id":"3","filename":"gone.png","mimeType":"image/png"},
				{"id":"4","filename":"rows.csv","mimeType":"text/csv"}]}}}`, false
		}
		id, _ := args["inputs"].(map[string]any)["attachmentId"].(string)
		return `{"data":{"downloadUrl":"` + files.URL + "/" + id + `?token=secret"}}`, false
	})
	for key, host := range map[string]string{"FLD-1": "vps", "FLD-2": "here"} {
		var said []string
		_, err := dispatch.Ticket(context.Background(), j, dispatch.Dispatch{
			Issue: jira.Issue{Key: key, Summary: "Thing"}, Agent: agents.Claude, Worktree: true, Repo: repo, Host: host, Ticket: "the ticket",
		}, func(s string) { said = append(said, s) })
		if err != nil {
			t.Fatal(err)
		}
		dir := state.EvidenceDir(key)
		if d := state.Load().Dispatched[key]; host == "vps" {
			if d.Host != "vps" || d.HostEvidence == dir {
				t.Fatalf("%s recorded %+v", key, d)
			}
			dir = d.HostEvidence
		}
		image := filepath.Join(dir, "ticket", "1-..-new-screen.png")
		if b, err := os.ReadFile(image); err != nil || string(b) != png {
			t.Errorf("%s: image %q, %v", key, b, err)
		}
		if left, _ := os.ReadDir(filepath.Join(dir, "ticket")); len(left) != 1 {
			t.Errorf("%s: %d files saved, want the one image", key, len(left))
		}
		b, err := os.ReadFile(filepath.Join(dir, "prompt.md"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"the ticket\n\n## Images on the ticket\n", "- `" + image + "`", "- old.png: couldn't be downloaded", "- gone.png: couldn't be downloaded"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s: the prompt lacks %q:\n%s", key, want, b)
			}
		}
		if all := string(b) + strings.Join(said, "\n"); strings.Contains(all, "rows.csv") || strings.Contains(all, "secret") {
			t.Errorf("%s: names a file that isn't an image, or a link:\n%s", key, all)
		}
	}
	if n := len(f.Sent("executeRead")); n != 6 {
		t.Errorf("asked for %d links, want the three images' twice", n)
	}
}
