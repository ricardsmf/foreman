package cli

// foreman oracle: an agent records a check's result as it runs it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"foreman/internal/evidence"
	"foreman/internal/state"
)

func RunOracle(argv []string, out io.Writer) error {
	fs := newFlags("oracle")
	key := fs.String("key", "", "")
	stays := fs.Bool("stays-green", false, "")
	words, err := parseFlags(fs, argv, -1)
	if err != nil {
		return err
	}
	if len(words) < 2 {
		return usageError(errors.New("oracle takes the oracle's name and its result, red or green"))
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
	if *key == "" {
		// An agent on a host knows its dispatch by FOREMAN_KEY: foreman there keeps no state.
		*key = os.Getenv("FOREMAN_KEY")
	}
	if *key == "" {
		cwd, _ := os.Getwd()
		if *key, err = askerKey(state.Load(), os.Getenv("REX_BLOCK"), cwd); err != nil {
			return err
		}
	}
	run := evidence.OracleRun{At: time.Now(), Name: name, Result: result, Note: strings.Join(words[2:], " "), StaysGreen: *stays}
	if err := recordOracle(*key, run); err != nil {
		return err
	}
	oracles := evidence.ReadOracles(*key)
	fmt.Fprintf(out, "%s: %s\n", *key, evidence.OracleCount(oracles))
	for _, o := range oracles {
		if strings.EqualFold(o.Name, name) && o.NeverRed() {
			fmt.Fprintf(out, "%q is green and was never recorded red: an oracle that could not fail before the change checks nothing. Where nothing can make it red first, record it with --stays-green.\n", o.Name)
		}
	}
	return nil
}

func recordOracle(key string, run evidence.OracleRun) error {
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
