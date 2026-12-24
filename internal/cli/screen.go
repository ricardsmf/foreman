package cli

// foreman screen and reply: what an agent's pane shows, and an answer typed into it.

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"foreman/internal/queue"
	"foreman/internal/rex"
)

func RunScreen(argv []string, out io.Writer) error {
	fs := newFlags("screen")
	lines := fs.Int("lines", 40, "")
	args, err := parseFlags(fs, argv, 1)
	if err != nil {
		return err
	}
	_, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	switch it.Agent {
	case "":
		return fmt.Errorf("%s's session is closed", it.Key)
	case queue.Unreachable:
		return unreachable(it)
	}
	screen, err := queue.CapturePane(it)
	if err != nil {
		return err
	}
	all := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	if *lines > 0 {
		all = all[max(0, len(all)-*lines):]
	}
	fmt.Fprintln(out, strings.Join(all, "\n"))
	fmt.Fprintln(out, "\n"+seenHint(it, screen))
	return nil
}

func RunReply(argv []string, stdin io.Reader, out io.Writer) error {
	fs := newFlags("reply")
	now := fs.Bool("now", false, "")
	seen := fs.String("seen", "", "")
	if err := fs.Parse(argv); err != nil {
		return usageError(err)
	}
	if fs.NArg() < 2 {
		return usageError(errors.New("reply takes KEY and TEXT"))
	}
	text := strings.Join(fs.Args()[1:], " ")
	if text == "-" {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		text = string(b)
	}
	if text = strings.TrimSpace(text); text == "" {
		return errors.New("nothing to send")
	}
	_, it, err := lookup(fs.Arg(0))
	if err != nil {
		return err
	}
	if err := ReplyAllowed(it, *now); err != nil {
		return err
	}
	if *seen != "" {
		if err := queue.StillSeen(it, *seen, queue.CapturePane); err != nil {
			return err
		}
	}
	if err := rex.SendToAgent(it.Session, it.Block, text); err != nil {
		return fmt.Errorf("reply to %s: %w", it.Key, err)
	}
	fmt.Fprintln(out, "✓ Sent to "+it.Key)
	return nil
}

// seenHint is the line under a pane that gives its seen token and how reply takes it.
func seenHint(it queue.Item, screen string) string {
	token := queue.SeenToken(it.Agent, screen)
	return fmt.Sprintf("seen %s: foreman reply --seen %s %s TEXT answers what this shows", token, token, it.Key)
}

// unreachable is why nothing can be done with an agent on a host that doesn't answer.
func unreachable(it queue.Item) error {
	return fmt.Errorf("%s doesn't answer, so %s may still be running there", it.Host, it.Key)
}

// ReplyAllowed refuses a reply to a closed session, and to a working agent unless now: Claude Code
// handles text typed mid-turn its own way.
func ReplyAllowed(it queue.Item, now bool) error {
	switch {
	case it.Agent == queue.Unreachable:
		return unreachable(it)
	case it.Agent == "":
		return fmt.Errorf("%s's session is closed; enter on it in the queue resumes it", it.Key)
	case it.Agent == "working" && !now:
		return fmt.Errorf("%s is working; foreman wait %s, then reply, or pass --now", it.Key, it.Key)
	}
	return nil
}
