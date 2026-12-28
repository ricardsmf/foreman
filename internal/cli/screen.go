package cli

// foreman screen, reply and answer: what an agent's pane shows, a message typed into it, and the key
// that answers its permission prompt.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"foreman/internal/queue"
	"foreman/internal/rex"
	"foreman/internal/state"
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

// RunAnswer is `foreman answer`: enter for yes or escape for no, pressed once in the pane of an agent
// on a permission prompt, as y and n in the blocks do.
func RunAnswer(argv []string, out io.Writer) error {
	fs := newFlags("answer")
	seen := fs.String("seen", "", "")
	args, err := parseFlags(fs, argv, 2)
	if err != nil {
		return err
	}
	key := map[string]string{"yes": "enter", "no": "escape"}[args[1]]
	if key == "" {
		return usageError(fmt.Errorf("answer takes yes or no, not %q", args[1]))
	}
	if *seen == "" {
		return usageError(errors.New("answer needs --seen TOKEN, which foreman screen prints under the prompt"))
	}
	if asker := dispatchedCaller(state.Load()); asker != "" {
		return fmt.Errorf("nothing pressed: this runs in the dispatched agent %s, and an agent doesn't answer permission prompts, its own or another's", asker)
	}
	_, it, err := lookup(args[0])
	if err != nil {
		return err
	}
	if err := answerAllowed(it); err != nil {
		return err
	}
	if err := queue.StillSeen(it, *seen, queue.CapturePane); err != nil {
		var c queue.ChangedError
		if errors.As(err, &c) {
			return fmt.Errorf("nothing pressed: %s since you read it (seen %s, now %s), so the prompt may be gone. Run foreman screen %s again and answer what it shows now",
				c.Changed, c.Seen, c.Now, c.Key)
		}
		return fmt.Errorf("nothing pressed: %w", err)
	}
	// Never pressed again on an error: the key may have gone through, and a second would answer
	// whatever comes next.
	if err := rex.Client.Press(it.Session, it.Block, key); err != nil {
		return fmt.Errorf("pressing %s in %s's pane failed, and it isn't tried again; foreman screen %s shows whether it went through: %w", key, it.Key, it.Key, err)
	}
	fmt.Fprintf(out, "✓ Pressed %s (%s) in %s's pane, %s in %s\n", key, args[1], it.Key, it.Block, it.Session)
	return nil
}

// dispatchedCaller is the dispatched agent foreman runs in, "" for none: by FOREMAN_KEY, which one on
// an agent host has, or by its recorded pane. Not by the directory, as askerKey does: I may have a
// shell in a worktree.
func dispatchedCaller(s state.State) string {
	if key := os.Getenv("FOREMAN_KEY"); key != "" {
		return key
	}
	return paneKey(s, os.Getenv("REX_BLOCK"))
}

// answerAllowed refuses an answer to an agent that isn't on a permission prompt. A blocked one that
// names nothing is on one, as M.on_prompt in rex/foreman_agents.lua has it.
func answerAllowed(it queue.Item) error {
	why := ""
	switch {
	case it.Agent == "":
		why = "'s session is closed"
	case it.Agent == "working":
		why = " is working, not waiting on a prompt"
	case it.Agent != "blocked":
		why = fmt.Sprintf(" isn't waiting on a prompt (%s)", it.Agent)
	case it.Waits == "question":
		why = " asks a question, which yes or no doesn't answer; go to its session"
	case it.Waits == "auth":
		why = " needs a sign-in, which yes or no doesn't answer; go to its session"
	default:
		return nil
	}
	return fmt.Errorf("nothing pressed: %s%s", it.Key, why)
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
