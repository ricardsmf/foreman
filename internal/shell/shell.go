package shell

// Running a program and reading what it prints.

import (
	"context"
	"errors"
	"fmt"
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
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = cwd
	// Without a delay, a killed git can leave its children holding the pipes open.
	cmd.WaitDelay = 5 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("%s %s: timed out after %s", name, strings.Join(args, " "), timeout)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return string(out), errors.New(ErrorLines(msg))
		}
		return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// RunInput is sh with input on the command's stdin.
func RunInput(timeout time.Duration, input, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = 5 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("%s: timed out after %s", name, timeout)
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
