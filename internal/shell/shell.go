package shell

// Running a program and reading what it prints.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Most commands answer in seconds; a fetch of a big repo can take minutes.
const (
	RunTimeout   = time.Minute
	FetchTimeout = 3 * time.Minute
)

// Run runs a command and returns its stdout; a failure carries its stderr.
func Run(cwd, name string, args ...string) (string, error) {
	return RunFor(RunTimeout, cwd, name, args...)
}

func RunFor(timeout time.Duration, cwd, name string, args ...string) (string, error) {
	return run(timeout, cwd, nil, name+" "+strings.Join(args, " "), name, args)
}

// RunInput is RunFor in foreman's own directory, with input on the command's stdin. Its timeout
// names the command alone: the arguments can hold a whole script.
func RunInput(timeout time.Duration, input, name string, args ...string) (string, error) {
	return run(timeout, "", strings.NewReader(input), name, name, args)
}

// run is both; late is what a timeout calls the command.
func run(timeout time.Duration, cwd string, stdin io.Reader, late, name string, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Stdin = cwd, stdin
	// Without a delay, a killed git can leave its children holding the pipes open.
	cmd.WaitDelay = 5 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("%s: timed out after %s", late, timeout)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return string(out), errors.New(ErrorLines(msg))
		}
		return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// ErrorLines puts a command's fatal and error lines first: git prints progress before them
// ("Preparing worktree…"), and the status line shows only the first line.
func ErrorLines(stderr string) string {
	var errs, rest []string
	for _, l := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(l, "fatal: ") || strings.HasPrefix(l, "error: ") {
			errs = append(errs, l)
		} else {
			rest = append(rest, l)
		}
	}
	return strings.Join(append(errs, rest...), "\n")
}

func FirstLine(s string) string { return strings.SplitN(s, "\n", 2)[0] }

func Which(bin string) string {
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	return bin
}
