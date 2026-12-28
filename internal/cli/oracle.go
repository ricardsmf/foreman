package cli

// foreman oracle: an agent has foreman run a check and record how it ended, or claims the result of
// one that is no command.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"foreman/internal/evidence"
	"foreman/internal/git"
	"foreman/internal/state"
)

// RunOracle takes a result with no verb too, which is how agents were told to claim one before run.
func RunOracle(argv []string, out io.Writer) error {
	if len(argv) > 0 && argv[0] == "run" {
		return runOracle(argv[1:], out)
	}
	if len(argv) > 0 && argv[0] == "claim" {
		argv = argv[1:]
	}
	fs := newFlags("oracle")
	key := fs.String("key", "", "")
	stays := fs.Bool("stays-green", false, "")
	words, err := parseFlags(fs, argv, -1)
	if err != nil {
		return err
	}
	if len(words) < 2 {
		return usageError(errors.New("oracle claim takes the oracle's name and its result, red or green"))
	}
	name, result := strings.TrimSpace(words[0]), strings.ToLower(words[1])
	switch {
	case name == "":
		return usageError(errors.New("the oracle needs a name"))
	case result != evidence.Red && result != evidence.Green:
		return usageError(fmt.Errorf("an oracle is red or green, not %q; quote a name of several words", words[1]))
	case *stays && result == evidence.Red:
		return usageError(errors.New("--stays-green is for an oracle that is green"))
	}
	if *key, err = oracleKey(*key); err != nil {
		return err
	}
	run := evidence.OracleRun{At: time.Now(), Name: name, Result: result, Note: strings.Join(words[2:], " "), StaysGreen: *stays}
	run.Commit, run.Tree = oracleCode(*key)
	return recordOracle(*key, run, out)
}

// runOracle runs the command after -- here, showing what it prints, and exits as it does.
func runOracle(argv []string, out io.Writer) error {
	at := slices.Index(argv, "--")
	if at < 0 || at == len(argv)-1 {
		return usageError(errors.New("oracle run takes the oracle's name, then -- and the command"))
	}
	command := argv[at+1:]
	fs := newFlags("oracle run")
	key := fs.String("key", "", "")
	stays := fs.Bool("stays-green", false, "")
	words, err := parseFlags(fs, argv[:at], 1)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(words[0])
	if name == "" {
		return usageError(errors.New("the oracle needs a name"))
	}
	if *key, err = oracleKey(*key); err != nil {
		return err
	}
	run := evidence.OracleRun{At: time.Now(), Name: name, Result: evidence.Green, StaysGreen: *stays, Cmd: strings.Join(command, " ")}
	// Before it runs: the command may write files of its own.
	run.Commit, run.Tree = oracleCode(*key)
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, os.Stderr
	if err := cmd.Run(); err != nil {
		var ended *exec.ExitError
		if !errors.As(err, &ended) {
			return fmt.Errorf("nothing recorded: %w", err)
		}
		// Killed by a signal, it has no code.
		run.Result, run.Exit = evidence.Red, max(ended.ExitCode(), 1)
	}
	if err := recordOracle(*key, run, out); err != nil {
		return err
	}
	if run.Exit != 0 {
		return ExitError{Code: run.Exit}
	}
	return nil
}

// oracleKey is the dispatch whose agent asks, when it doesn't name one.
func oracleKey(key string) (string, error) {
	if key != "" {
		return key, nil
	}
	// An agent on a host knows its dispatch by FOREMAN_KEY: foreman there keeps no state.
	if key = os.Getenv("FOREMAN_KEY"); key != "" {
		return key, nil
	}
	cwd, _ := os.Getwd()
	key, err := askerKey(state.Load(), os.Getenv("REX_BLOCK"), cwd)
	if err != nil {
		// A Claude Code that Rex resumed after its server restarted there has lost FOREMAN_KEY.
		if noted := git.NotedKey(cwd); noted != "" {
			return noted, nil
		}
	}
	return key, err
}

// oracleCode is the code an oracle runs on, as its dispatch's directory has it now: the commit and
// the tree, "" when that is no git checkout.
func oracleCode(key string) (commit, tree string) {
	dir := state.Load().Dispatched[key].Dir
	if dir == "" {
		dir, _ = os.Getwd()
	}
	commit, tree, err := git.WorkTree(dir)
	if err != nil {
		return "", ""
	}
	return commit, tree
}

// recordOracle keeps the run and says how the dispatch's oracles stand with it.
func recordOracle(key string, run evidence.OracleRun, out io.Writer) error {
	if err := appendOracle(key, run); err != nil {
		return err
	}
	oracles := evidence.ReadOracles(key, "", "")
	fmt.Fprintf(out, "%s: %s\n", key, evidence.OracleCount(oracles))
	for _, o := range oracles {
		if strings.EqualFold(o.Name, run.Name) && o.NeverRed() {
			fmt.Fprintf(out, "%q is green and was never recorded red: an oracle that could not fail before the change checks nothing. Where nothing can make it red first, record it with --stays-green.\n", o.Name)
		}
	}
	return nil
}

func appendOracle(key string, run evidence.OracleRun) error {
	if err := os.MkdirAll(state.EvidenceDir(key), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(evidence.OraclesFile(key), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	b, err := json.Marshal(run)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}
