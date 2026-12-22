package cli

// What the board shows, as commands: foreman tickets, prs and show. The board drawn in Lua
// (rex/foreman_board.lua) runs them.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"foreman/internal/config"
	"foreman/internal/github"
	"foreman/internal/jira"
	"foreman/internal/tui"
)

// searchTickets runs a search, and ticketText reads one ticket; tests put fakes here.
var (
	searchTickets = func(jql string) ([]jira.Issue, bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
		defer cancel()
		jc := newJira()
		defer jc.Close()
		return jc.Issues(ctx, jql)
	}
	ticketText = func(key string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
		defer cancel()
		jc := newJira()
		defer jc.Close()
		return jc.Detail(ctx, key)
	}
	openPrs = github.OpenPrs
)

// newJira is a connection to Jira, made at its first call; tests put a fake here.
var newJira = func() *jira.Jira {
	return &jira.Jira{Log: func(l string) { fmt.Fprintln(os.Stderr, l) }}
}

type ticketInfo struct {
	Key string `json:"key"`
	// Title is the summary without the tags it starts with, which are Tags.
	Title    string   `json:"title"`
	Tags     []string `json:"tags,omitempty"`
	Status   string   `json:"status"`
	Category string   `json:"category,omitempty"` // To Do, In Progress, Blocked, Done
	Assignee string   `json:"assignee,omitempty"`
	Mine     bool     `json:"mine,omitempty"`
	Type     string   `json:"type,omitempty"`
	Priority string   `json:"priority,omitempty"`
	URL      string   `json:"url"`
}

func ticketInfoOf(i jira.Issue) ticketInfo {
	return ticketInfo{i.Key, tui.DisplayTitle(i.Summary), tui.TitleTags(i.Summary), i.Status, i.Category,
		i.Assignee, i.Mine, i.Type, i.Priority, config.Site + "/browse/" + i.Key}
}

type prInfo struct {
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	Category  string    `json:"category,omitempty"`
	Author    string    `json:"author,omitempty"`
	Requested bool      `json:"requested,omitempty"` // my review is
	Mine      bool      `json:"mine,omitempty"`
	Branch    string    `json:"branch,omitempty"`
	Failing   []string  `json:"failing,omitempty"` // the checks that failed, on a PR of mine
	Since     time.Time `json:"since,omitzero"`
	URL       string    `json:"url"`
}

func printJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// RunTickets lists the tickets the board opens on, or a project's or a JQL's, in its order.
func RunTickets(argv []string, out io.Writer) error {
	fs := newFlags("tickets")
	asJSON := fs.Bool("json", false, "")
	upkeep := fs.Bool("upkeep", false, "")
	args, err := parseFlags(fs, argv, -1)
	if err != nil {
		return err
	}
	jql, _ := ParseArgs(args)
	issues, truncated, err := searchTickets(jql)
	if err != nil {
		return fmt.Errorf("Jira: %w", err)
	}
	if *upkeep {
		ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
		defer cancel()
		jc := newJira()
		defer jc.Close()
		keepTickets(ctx, jc, issues, os.Stderr)
	}
	infos := []ticketInfo{}
	for _, i := range issues {
		infos = append(infos, ticketInfoOf(i))
	}
	if *asJSON {
		return printJSON(out, struct {
			Tickets   []ticketInfo `json:"tickets"`
			Truncated bool         `json:"truncated,omitempty"` // Jira had more
		}{infos, truncated})
	}
	for _, t := range infos {
		if _, err := fmt.Fprintf(out, "%-10s  %-20s  %s\n", t.Key, t.Status, t.Title); err != nil {
			return err
		}
	}
	return nil
}

// RunPrs lists the open PRs of the repos checked out here: my review requests, mine, then others'.
func RunPrs(argv []string, out io.Writer) error {
	fs := newFlags("prs")
	asJSON := fs.Bool("json", false, "")
	if _, err := parseFlags(fs, argv, 0); err != nil {
		return err
	}
	prs, truncated, err := openPrs()
	if err != nil {
		return fmt.Errorf("PRs: %w", err)
	}
	infos := []prInfo{}
	for _, p := range prs {
		infos = append(infos, prInfo{p.Key, tui.DisplayTitle(p.Summary), p.Status, p.Category, p.Assignee, p.Requested, p.Mine,
			p.Branch, p.Failing, p.Since, p.URL})
	}
	if *asJSON {
		return printJSON(out, struct {
			Prs       []prInfo `json:"prs"`
			Truncated bool     `json:"truncated,omitempty"`
		}{infos, truncated})
	}
	for _, p := range infos {
		if _, err := fmt.Fprintf(out, "%-24s  %-14s  %-16s  %s\n", p.Key, p.Status, p.Author, p.Title); err != nil {
			return err
		}
	}
	return nil
}

// RunShow prints a ticket, or with REPO#N a PR, as the markdown an agent dispatched on it gets.
func RunShow(argv []string, out io.Writer) error {
	args, err := parseFlags(newFlags("show"), argv, 1)
	if err != nil {
		return err
	}
	var text string
	if strings.Contains(args[0], "#") {
		pr, v, err := viewPr(args[0])
		if err != nil {
			return err
		}
		text = github.PrMarkdown(pr, v)
	} else if text, err = ticketText(strings.ToUpper(args[0])); err != nil {
		return fmt.Errorf("%s: %w", args[0], err)
	}
	_, err = fmt.Fprintln(out, text)
	return err
}
