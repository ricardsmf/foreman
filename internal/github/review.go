package github

// A review of mine that an agent drafts: left pending on the PR, where only I see it until I submit
// it.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"foreman/internal/shell"
)

// A ReviewDraft is a review as an agent writes it.
type ReviewDraft struct {
	Body     string          `json:"body"`
	Comments []ReviewComment `json:"comments"`
}

type ReviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	// StartLine is the first of several lines, Line then being the last.
	StartLine int `json:"startLine"`
	// Side is LEFT for a line the PR removed, numbered as the base has it; "" is RIGHT.
	Side string `json:"side"`
	Body string `json:"body"`
}

const (
	left  = "LEFT"
	right = "RIGHT"
)

var hunkHead = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

type diffLine struct {
	path, side string
	n          int
}

// diffLines are the lines a git diff shows, which are those a review can comment on.
func diffLines(diff string) map[diffLine]bool {
	out := map[diffLine]bool{}
	path := ""
	var was, is, oldLeft, newLeft int
	for line := range strings.Lines(diff) {
		line = strings.TrimSuffix(line, "\n")
		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(line, "-"):
				out[diffLine{path, left, was}] = true
				was, oldLeft = was+1, oldLeft-1
			case strings.HasPrefix(line, "+"):
				out[diffLine{path, right, is}] = true
				is, newLeft = is+1, newLeft-1
			case strings.HasPrefix(line, "\\"):
			default:
				out[diffLine{path, left, was}], out[diffLine{path, right, is}] = true, true
				was, oldLeft, is, newLeft = was+1, oldLeft-1, is+1, newLeft-1
			}
			continue
		}
		if name, ok := strings.CutPrefix(line, "--- a/"); ok {
			path = name
		} else if name, ok := strings.CutPrefix(line, "+++ b/"); ok {
			path = name
		} else if m := hunkHead.FindStringSubmatch(line); m != nil {
			count := func(s string) int {
				if s == "" {
					return 1
				}
				n, _ := strconv.Atoi(s)
				return n
			}
			was, _ = strconv.Atoi(m[1])
			is, _ = strconv.Atoi(m[3])
			oldLeft, newLeft = count(m[2]), count(m[4])
		}
	}
	return out
}

// OnDiff is the draft with the comments on lines that diff doesn't show moved into its body: GitHub
// refuses a whole review for one of those.
func (d ReviewDraft) OnDiff(diff string) ReviewDraft {
	shown := diffLines(diff)
	out := ReviewDraft{Body: strings.TrimSpace(d.Body)}
	var rest []string
	for _, c := range d.Comments {
		if c.Side = strings.ToUpper(c.Side); c.Side != left {
			c.Side = right
		}
		if !shown[diffLine{c.Path, c.Side, c.Line}] {
			rest = append(rest, fmt.Sprintf("- `%s:%d`: %s", c.Path, c.Line, strings.TrimSpace(c.Body)))
			continue
		}
		if c.StartLine >= c.Line || !shown[diffLine{c.Path, c.Side, c.StartLine}] {
			c.StartLine = 0
		}
		out.Comments = append(out.Comments, c)
	}
	if len(rest) > 0 {
		out.Body = strings.TrimSpace(out.Body + "\n\nOn lines outside the diff:\n\n" + strings.Join(rest, "\n"))
	}
	return out
}

// DraftReview leaves d on the PR as a review of mine at commit, pending, and returns its page. It
// names no event, which is what GitHub takes for pending: only I see it, and submitting it is mine.
func DraftReview(pr Pr, commit string, d ReviewDraft) (string, error) {
	reviews := fmt.Sprintf("repos/%s/pulls/%d/reviews", pr.Repo, pr.Number)
	// GitHub lists a pending review to its author alone, and takes one a person on a PR.
	mine, err := shell.Run("", "gh", "api", "--paginate", reviews+"?per_page=100", "-q", `.[] | select(.state == "PENDING") | .html_url`)
	if err != nil {
		return "", err
	}
	if mine = strings.TrimSpace(mine); mine != "" {
		return "", fmt.Errorf("a review of yours is pending on %s already: submit or discard %s first", pr.Key, shell.FirstLine(mine))
	}
	comments := []map[string]any{}
	for _, c := range d.Comments {
		m := map[string]any{"path": c.Path, "line": c.Line, "side": c.Side, "body": c.Body}
		if c.StartLine > 0 {
			m["start_line"], m["start_side"] = c.StartLine, c.Side
		}
		comments = append(comments, m)
	}
	b, err := json.Marshal(map[string]any{"commit_id": commit, "body": d.Body, "comments": comments})
	if err != nil {
		return "", err
	}
	out, err := shell.RunInput(shell.RunTimeout, string(b), "gh", "api", "--method", "POST", reviews, "--input", "-")
	if err != nil {
		// gh says what GitHub refused on stdout.
		return "", fmt.Errorf("%w %s", err, strings.TrimSpace(out))
	}
	var made struct {
		URL string `json:"html_url"`
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil {
		return "", err
	}
	return made.URL, nil
}
