package evidence

// Oracles: the checks an agent names for its change. foreman runs those that are commands and
// records how each ended and on what code; the others the agent claims. The queue says how many are
// green, which it only claims, which ran on other code, and which were never seen red.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"foreman/internal/git"
	"foreman/internal/state"
)

// An OracleRun is one result: a line of oracles.jsonl, beside the report.
type OracleRun struct {
	At     time.Time `json:"at"`
	Name   string    `json:"name"`
	Result string    `json:"result"` // red or green
	Note   string    `json:"note,omitempty"`
	// StaysGreen marks an oracle nothing can make red first, as the check a refactor must keep.
	StaysGreen bool `json:"staysGreen,omitempty"`
	// Cmd is the command foreman ran, and Exit its exit code; "" for a result the agent claims.
	Cmd  string `json:"cmd,omitempty"`
	Exit int    `json:"exit,omitempty"`
	// Commit is the commit the worktree was on, and Tree what its files made then, those not
	// committed included.
	Commit string `json:"commit,omitempty"`
	Tree   string `json:"tree,omitempty"`
}

// An Oracle is one of a dispatch's oracles as it stands: its last run, and whether it was ever red
// before.
type Oracle struct {
	Name       string    `json:"name"`
	Result     string    `json:"result"`
	Note       string    `json:"note,omitempty"`
	At         time.Time `json:"at"`
	WasRed     bool      `json:"wasRed"`
	StaysGreen bool      `json:"staysGreen,omitempty"`
	Cmd        string    `json:"cmd,omitempty"`
	Exit       int       `json:"exit,omitempty"`
	Commit     string    `json:"commit,omitempty"`
	// Stale is whether what is committed since isn't the code it ran on.
	Stale bool `json:"stale,omitempty"`

	tree string
}

const (
	Red   = "red"
	Green = "green"
)

// Claimed is whether the agent said the result rather than have foreman run the check.
func (o Oracle) Claimed() bool { return o.Cmd == "" }

// Passes is whether the oracle is green on the code as it is committed.
func (o Oracle) Passes() bool { return o.Result == Green && !o.Stale }

// NeverRed is whether the oracle is green without having been red, when it could have been: it
// may have been written to fit the change, and then it checks nothing.
func (o Oracle) NeverRed() bool { return o.Result == Green && !o.WasRed && !o.StaysGreen }

func OraclesFile(key string) string { return filepath.Join(state.EvidenceDir(key), "oracles.jsonl") }

// ReadOracles is the dispatch's oracles, in the order each was first recorded. A name is one
// oracle whatever its case. repo has the commit head, which the agent's work has reached: an oracle
// that ran on other code is stale; with no head, none is.
func ReadOracles(key, repo, head string) []Oracle {
	f, err := os.Open(OraclesFile(key))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []Oracle
	at := map[string]int{}
	// What was red, by name and command: another command under the name is another check, and a red
	// only claimed doesn't count for one. A claim, with no command, goes by any red of the name.
	reds := map[[2]string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var run OracleRun
		if json.Unmarshal(sc.Bytes(), &run) != nil || run.Name == "" {
			continue
		}
		name := strings.ToLower(run.Name)
		n, seen := at[name]
		if !seen {
			n = len(out)
			at[name] = n
			out = append(out, Oracle{Name: run.Name})
		}
		if run.Result == Red {
			reds[[2]string{name, run.Cmd}], reds[[2]string{name, ""}] = true, true
		}
		o := &out[n]
		o.Result, o.Note, o.At, o.Cmd, o.Exit, o.Commit, o.tree = run.Result, run.Note, run.At, run.Cmd, run.Exit, run.Commit, run.Tree
		o.StaysGreen = o.StaysGreen || run.StaysGreen
		o.WasRed = reds[[2]string{name, run.Cmd}]
	}
	markStale(key, repo, head, out)
	return out
}

// markStale marks the oracles that ran on other code than head's. Comparing trees takes git, and the
// queue asks at every poll, so the answers for a head are kept beside the oracles.
func markStale(key, repo, head string, oracles []Oracle) {
	if head == "" || repo == "" {
		return
	}
	file := filepath.Join(state.EvidenceDir(key), ".stale.json")
	var known struct {
		Head  string          `json:"head"`
		Trees map[string]bool `json:"trees"`
	}
	if b, err := os.ReadFile(file); err != nil || json.Unmarshal(b, &known) != nil || known.Head != head {
		known.Head, known.Trees = head, map[string]bool{}
	}
	asked := false
	for i := range oracles {
		o := &oracles[i]
		// Nothing committed since: what the agent changes meanwhile shows once it commits.
		if o.tree == "" || o.Commit == head {
			continue
		}
		stale, ok := known.Trees[o.tree]
		if !ok {
			stale, asked = !git.SameCode(repo, o.tree, o.Commit, head), true
			known.Trees[o.tree] = stale
		}
		o.Stale = stale
	}
	if b, err := json.Marshal(known); asked && err == nil {
		_ = state.ReplaceFile(file, b)
	}
}

// OracleCount is the oracles in a few words: 3/5 green, then of those how many the agent only
// claims and how many were never red, and how many ran on other code; "" without any.
func OracleCount(oracles []Oracle) string {
	if len(oracles) == 0 {
		return ""
	}
	var greens, claimed, unseen, stale int
	for _, o := range oracles {
		switch {
		case o.Stale:
			stale++
		case o.Result == Green:
			greens++
			if o.Claimed() {
				claimed++
			}
			if o.NeverRed() {
				unseen++
			}
		}
	}
	count := fmt.Sprintf("%d/%d green", greens, len(oracles))
	for _, n := range []struct {
		n    int
		what string
	}{{claimed, "claimed"}, {unseen, "never red"}, {stale, "stale"}} {
		if n.n > 0 {
			count += fmt.Sprintf(", %d %s", n.n, n.what)
		}
	}
	return count
}

// OracleLines list the oracles, as foreman report does.
func OracleLines(oracles []Oracle) []string {
	if len(oracles) == 0 {
		return nil
	}
	out := []string{"## Oracles", "", OracleCount(oracles), ""}
	for _, o := range oracles {
		mark, line := "✓", " `"+o.Name+"` green"
		switch {
		case o.Result != Green:
			mark, line = "✗", " `"+o.Name+"` **"+o.Result+"**"
		case o.StaysGreen && !o.WasRed:
			line += ", stays green"
		case !o.WasRed:
			line += ", **never red**"
		default:
			line += ", was red"
		}
		if o.Stale {
			mark = "○"
			line += ", **stale**: the code changed since " + git.Short(o.Commit)
		}
		line = "- " + mark + line
		if o.Claimed() {
			line += ", claimed"
		} else {
			line += ", `" + o.Cmd + "`"
		}
		if o.Note != "" {
			line += ": " + strings.Join(strings.Fields(o.Note), " ")
		}
		out = append(out, line)
	}
	return out
}

// OracleSection tells an implementing agent to have foreman run each oracle, or to say what it saw.
func OracleSection() []string {
	return []string{
		"",
		"## Oracles",
		"",
		"Have foreman run each oracle that is a command, under one name: `foreman oracle run \"<name>\" -- <command>`, before the change to see it red and after it until it is green. It runs the command here, shows its output and exits as it did, and records the exit code and the code it ran on: 0 is green, anything else red. Several commands or a pipe go in `sh -c '…'`. Keep the command the same: another one under the name is another check, never seen red.",
		"A result goes stale once other code is committed, so after your last change run them all again.",
		"For a check that is no command, such as a screenshot you compared, record what you saw: `foreman oracle claim \"<name>\" red \"<what it showed>\"`, then `green`. My queue counts the oracles, and marks those you only claim and one that was never red.",
		"For an oracle that nothing can make red first, add `--stays-green` after `run` or `claim`.",
	}
}
