package main

// Plannotator's Inbox, as the queue reads it: the questions agents put there with their
// plannotator_inbox tool, which wait in the Inbox's own window and nowhere in Rex.

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// inboxRegistry is where a running Inbox says how it is reached.
var inboxRegistry = filepath.Join(cmp.Or(os.Getenv("PLANNOTATOR_DATA_DIR"), filepath.Join(home, ".plannotator")), "inbox", "inbox.json")

var inboxClient = &http.Client{Timeout: 2 * time.Second}

// An inboxAsk is a thread of the Inbox with a question I haven't answered.
type inboxAsk struct {
	Thread string `json:"thread"`
	// Prompt is its first open question, of Open.
	Prompt string    `json:"prompt"`
	Open   int       `json:"open"`
	Since  time.Time `json:"since"`
	URL    string    `json:"url"`
	// session is the conversation that asked, by the ID its agent gives it.
	session string
}

// inbox is what the Inbox last said waits on me. The queue builds its rows as it draws, and
// doesn't wait on the Inbox there: each poll asks it.
var inbox struct {
	sync.Mutex
	asks []inboxAsk
}

func setInbox(asks []inboxAsk) {
	inbox.Lock()
	defer inbox.Unlock()
	inbox.asks = asks
}

// readInbox asks the running Inbox for its threads with an open question, the longest wait
// first. None without an Inbox, or from one that doesn't answer.
func readInbox() []inboxAsk {
	b, err := os.ReadFile(inboxRegistry)
	if err != nil {
		return nil
	}
	var registry struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(b, &registry) != nil || registry.URL == "" {
		return nil
	}
	base := strings.TrimRight(registry.URL, "/")
	res, err := inboxClient.Get(base + "/api/inbox/threads?archived=exclude")
	if err != nil {
		return nil
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	var list struct {
		Sections []struct {
			Threads []struct {
				ID      string `json:"thread_id"`
				Subject string `json:"subject"`
				Author  struct {
					Session string `json:"session"`
				} `json:"author"`
				Questions struct {
					Open   int    `json:"open"`
					Prompt string `json:"prompt"`
				} `json:"questions"`
				Since time.Time `json:"waiting_since"`
			} `json:"threads"`
		} `json:"sections"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&list) != nil {
		return nil
	}
	var out []inboxAsk
	for _, s := range list.Sections {
		for _, t := range s.Threads {
			// The session names a file under the agent's conversations: nothing else is one.
			if t.Questions.Open == 0 || t.Author.Session == "" || filepath.Base(t.Author.Session) != t.Author.Session {
				continue
			}
			out = append(out, inboxAsk{Thread: t.ID, Prompt: cmp.Or(t.Questions.Prompt, t.Subject), Open: t.Questions.Open,
				Since: t.Since, URL: base + "/#thread=" + t.ID, session: t.Author.Session})
		}
	}
	slices.SortStableFunc(out, func(a, b inboxAsk) int { return a.Since.Compare(b.Since) })
	return out
}

// inboxAsks are the questions the agent dispatched in dir has open in the Inbox: those of the
// conversations Claude Code keeps for dir. A dispatch in a main checkout has none, since the
// conversations there are every session's that was started in it.
func inboxAsks(dir string) []inboxAsk {
	inbox.Lock()
	asks := inbox.asks
	inbox.Unlock()
	if len(asks) == 0 || dir == "" || mainCheckout(dir) == dir {
		return nil
	}
	var out []inboxAsk
	for _, a := range asks {
		if exists(filepath.Join(claudeProjectDir(dir), a.session+".jsonl")) {
			out = append(out, a)
		}
	}
	return out
}

// inboxNote says under a question from the Inbox where its answer goes, and what else waits there.
func inboxNote(it queueItem) string {
	more := -1
	for _, a := range it.Inbox {
		more += a.Open
	}
	if more > 0 {
		return "i opens its thread, with " + plural(more, "more question")
	}
	return "i opens its thread"
}

// inboxLines head an item's whole text with what it asks in the Inbox.
func inboxLines(it queueItem) []string {
	var out []string
	for _, a := range it.Inbox {
		out = append(out, "# Asks in the Plannotator Inbox", "", a.Prompt, "")
		if a.Open > 1 {
			out = append(out, plural(a.Open-1, "more question")+" in the thread.", "")
		}
		out = append(out, "`i` opens its thread, where the answer goes: "+a.URL, "")
	}
	return out
}
