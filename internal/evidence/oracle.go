package evidence

// Oracles: the checks an agent names for its change. It records each result as it runs them,
// with foreman oracle, and the queue says how many are green and which were never seen red.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"foreman/internal/state"
	"foreman/internal/tui"
)

// An OracleRun is one result an agent recorded: a line of oracles.jsonl, beside its report.
type OracleRun struct {
	At     time.Time `json:"at"`
	Name   string    `json:"name"`
	Result string    `json:"result"` // red or green
	Note   string    `json:"note,omitempty"`
	// StaysGreen marks an oracle nothing can make red first, as the check a refactor must keep.
	StaysGreen bool `json:"staysGreen,omitempty"`
}

// An Oracle is one of a dispatch's oracles as it stands: its last result and note, and whether
// it was ever recorded red.
type Oracle struct {
	Name       string    `json:"name"`
	Result     string    `json:"result"`
	Note       string    `json:"note,omitempty"`
	At         time.Time `json:"at"`
	WasRed     bool      `json:"wasRed"`
	StaysGreen bool      `json:"staysGreen,omitempty"`
}

const (
	Red   = "red"
	Green = "green"
)

// NeverRed is whether the oracle is green without having been red, when it could have been: it
// may have been written to fit the change, and then it checks nothing.
func (o Oracle) NeverRed() bool { return o.Result == Green && !o.WasRed && !o.StaysGreen }

func OraclesFile(key string) string { return filepath.Join(state.EvidenceDir(key), "oracles.jsonl") }

// ReadOracles is the dispatch's oracles, in the order each was first recorded. A name is one
// oracle whatever its case.
func ReadOracles(key string) []Oracle {
	f, err := os.Open(OraclesFile(key))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []Oracle
	at := map[string]int{}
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
		o := &out[n]
		o.Result, o.Note, o.At = run.Result, run.Note, run.At
		o.WasRed = o.WasRed || run.Result == Red
		o.StaysGreen = o.StaysGreen || run.StaysGreen
	}
	return out
}

// OracleTally counts the oracles that are green, and those of them never seen red.
func OracleTally(oracles []Oracle) (greens, unseen int) {
	for _, o := range oracles {
		if o.Result == Green {
			greens++
		}
		if o.NeverRed() {
			unseen++
		}
	}
	return greens, unseen
}

// OracleCount is the oracles in a few words, 3/5 green, with those never red; "" without any.
func OracleCount(oracles []Oracle) string {
	if len(oracles) == 0 {
		return ""
	}
	greens, unseen := OracleTally(oracles)
	count := fmt.Sprintf("%d/%d green", greens, len(oracles))
	if unseen > 0 {
		count += fmt.Sprintf(", %d never red", unseen)
	}
	return count
}

// OracleMark is that count for a queue row, green once every oracle is and each was seen red.
func OracleMark(oracles []Oracle) string {
	if len(oracles) == 0 {
		return ""
	}
	if greens, unseen := OracleTally(oracles); greens < len(oracles) || unseen > 0 {
		return tui.Fg(tui.Yellow, OracleCount(oracles))
	}
	return tui.Fg(tui.Green, OracleCount(oracles))
}

// OracleLines list the oracles for the queue's detail pane.
func OracleLines(oracles []Oracle) []string {
	if len(oracles) == 0 {
		return nil
	}
	out := []string{"## Oracles", "", OracleCount(oracles), ""}
	for _, o := range oracles {
		line := "- ✓ `" + o.Name + "` green"
		switch {
		case o.Result != Green:
			line = "- ✗ `" + o.Name + "` **" + o.Result + "**"
		case o.StaysGreen && !o.WasRed:
			line += ", stays green"
		case !o.WasRed:
			line += ", **never red**"
		default:
			line += ", was red"
		}
		if o.Note != "" {
			line += ": " + strings.Join(strings.Fields(o.Note), " ")
		}
		out = append(out, line)
	}
	return out
}

// oracleSection tells an implementing agent to record each oracle's result as it runs it.
func OracleSection() []string {
	return []string{
		"",
		"## Oracles",
		"",
		"Record each oracle's result when you run it, under one name: `foreman oracle \"<name>\" red \"<what it showed>\"` before the change, and `foreman oracle \"<name>\" green \"<what it showed>\"` once it passes. My queue counts them, and marks one that was never red.",
		"For an oracle that nothing can make red first, add `--stays-green`.",
	}
}
