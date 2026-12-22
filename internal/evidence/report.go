package evidence

// What a report says to me: how the work came out, and what it asks.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"strings"
)

var questionHead = regexp.MustCompile(`(?i)^#+\s+questions?\W*$`)

// Outcome is the report's first line, which states how the work came out, and the text under its
// Question heading, "" when it asks nothing.
func Outcome(report string) (headline, question string) {
	b, err := os.ReadFile(report)
	if err != nil {
		return "", ""
	}
	asks, fenced := false, false
	var asked []string
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line)
		if headline == "" {
			headline = strings.Join(strings.Fields(strings.TrimLeft(line, "#")), " ")
			continue
		}
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		} else if !fenced && strings.HasPrefix(line, "#") {
			asks = questionHead.MatchString(line)
			continue
		}
		if asks {
			asked = append(asked, strings.Fields(line)...)
		}
	}
	return headline, strings.Join(asked, " ")
}

// OutcomeSig stands for what a report says to me, and Told is whether one marked as was tells me
// nothing that sig does not: a report that only drops its question has nothing new.
func OutcomeSig(headline, question string) string {
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:6])
	}
	sig := "says " + sum(headline)
	if question != "" {
		sig += " asks " + sum(question)
	}
	return sig
}

func Told(was, sig string) bool { return was == sig || strings.HasPrefix(was, sig+" ") }
