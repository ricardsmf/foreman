package cli

// foreman status and foreman assign: the Jira writes foreman makes.

import (
	"context"
	"fmt"
	"io"
	"strings"

	"foreman/internal/jira"
)

// A choice is a status the ticket can take, or a person it can go to.
type choice struct {
	ID   string `json:"id"` // the transition's, or the account's: "" unassigns
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
	also string // what names it on the command line besides
}

// pickChoice is the one want names, by its id or else by a name only one has.
func pickChoice(all []choice, want string) (choice, error) {
	var found []choice
	var names []string
	for _, c := range all {
		if c.ID != "" && c.ID == want {
			return c, nil
		}
		if strings.EqualFold(c.Name, want) || c.also != "" && strings.EqualFold(c.also, want) {
			found = append(found, c)
		}
		names = append(names, c.Name+" ("+c.ID+")")
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return choice{}, fmt.Errorf("no %q among %s", want, strings.Join(names, ", "))
	}
	return choice{}, fmt.Errorf("%q names %d of %s: give its id", want, len(found), strings.Join(names, ", "))
}

// statusChoices are the transitions Jira allows the ticket now, by the status each leads to.
func statusChoices(ts []jira.Transition) []choice {
	out := []choice{}
	for _, t := range ts {
		c := choice{ID: t.ID, Name: t.To.Name, also: t.Name}
		if c.Name == "" {
			c.Name = t.Name
		}
		// A transition is named apart from where it leads only sometimes; say so when it is.
		if !strings.EqualFold(t.Name, c.Name) {
			c.Note = "via " + t.Name
		}
		out = append(out, c)
	}
	return out
}

// peopleChoices starts with me and nobody, then the users Jira matched.
func peopleChoices(users []jira.JiraUser, me *jira.JiraUser) []choice {
	out := []choice{}
	if me != nil {
		out = append(out, choice{me.AccountID, me.DisplayName, "me", "me"})
	}
	out = append(out, choice{Name: "unassigned", also: "none"})
	for _, u := range users {
		if me == nil || u.AccountID != me.AccountID {
			out = append(out, choice{u.AccountID, u.DisplayName, u.Email, u.Email})
		}
	}
	return out
}

// editTicket lists what the ticket can be changed to, or with want changes it and reads it back:
// a workflow can land somewhere other than where its transition says.
func editTicket(ctx context.Context, out io.Writer, jc *jira.Jira, key, want string, asJSON bool, all []choice, set func(id string) error, says func(jira.Issue, choice) string) error {
	if want == "" {
		if asJSON {
			return printJSON(out, struct {
				Choices []choice `json:"choices"`
			}{all})
		}
		for _, c := range all {
			if _, err := fmt.Fprintln(out, strings.TrimRight(fmt.Sprintf("%-28s  %s", c.Name, c.Note), " ")); err != nil {
				return err
			}
		}
		return nil
	}
	c, err := pickChoice(all, want)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if err := set(c.ID); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	// The write went through; if the read fails, say what was picked.
	issue, err := jc.Issue(ctx, key)
	said := "✓ " + key + " " + says(issue, c)
	if !asJSON {
		_, err := fmt.Fprintln(out, said)
		return err
	}
	res := struct {
		Said   string      `json:"said"`
		Ticket *ticketInfo `json:"ticket,omitempty"`
	}{Said: said}
	if err == nil {
		info := ticketInfoOf(issue)
		res.Ticket = &info
	}
	return printJSON(out, res)
}

// RunStatus lists the statuses a ticket can take now, or moves it to one.
func RunStatus(argv []string, out io.Writer) error {
	fs := newFlags("status")
	asJSON := fs.Bool("json", false, "")
	key, want, err := editArgs(fs.Name(), argv, func(argv []string) ([]string, error) { return parseFlags(fs, argv, -1) })
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
	defer cancel()
	jc := newJira()
	defer jc.Close()
	ts, err := jc.Transitions(ctx, key)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return editTicket(ctx, out, jc, key, want, *asJSON, statusChoices(ts),
		func(id string) error { return jc.Transition(ctx, key, id) },
		func(i jira.Issue, c choice) string {
			if i.Status != "" {
				return "is " + i.Status
			}
			return "is " + c.Name
		})
}

// RunAssign lists who a ticket can go to, or assigns it.
func RunAssign(argv []string, out io.Writer) error {
	fs := newFlags("assign")
	asJSON, find := fs.Bool("json", false, ""), fs.String("find", "", "")
	key, want, err := editArgs(fs.Name(), argv, func(argv []string) ([]string, error) { return parseFlags(fs, argv, -1) })
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), jira.Timeout)
	defer cancel()
	jc := newJira()
	defer jc.Close()
	var me *jira.JiraUser
	if u, err := jc.CurrentUser(ctx); err == nil {
		me = &u
	} else if strings.EqualFold(want, "me") {
		return fmt.Errorf("%s: who you are: %w", key, err)
	}
	// Jira returns at most 50, so it is asked for the one wanted; me and none it wouldn't match.
	query := *find
	if query == "" && !strings.EqualFold(want, "me") && !strings.EqualFold(want, "none") {
		query = want
	}
	var users []jira.JiraUser
	if want == "" || query != "" {
		if users, err = jc.AssignableUsers(ctx, key, query); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return editTicket(ctx, out, jc, key, want, *asJSON, peopleChoices(users, me),
		func(id string) error { return jc.Assign(ctx, key, id) },
		func(_ jira.Issue, c choice) string {
			if c.ID == "" {
				return "is assigned to nobody"
			}
			return "is assigned to " + c.Name
		})
}

// editArgs is the ticket and what to change it to, "" to list.
func editArgs(name string, argv []string, parse func([]string) ([]string, error)) (key, want string, err error) {
	args, err := parse(argv)
	if err != nil {
		return "", "", err
	}
	if len(args) == 0 || len(args) > 2 || strings.Contains(args[0], "#") || (len(args) == 2 && args[1] == "") {
		return "", "", usageError(fmt.Errorf("%s takes a ticket's KEY, and what to change it to", name))
	}
	if len(args) == 2 {
		want = args[1]
	}
	return strings.ToUpper(args[0]), want, nil
}
