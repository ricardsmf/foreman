package main

// A dispatch's key says what it is: a ticket's Jira key (FLD-1671), a PR's (reports-app#1185), a
// fix's (fix:reports-app#1260), or a task's (task:foreman-3, and task:3 with no repo). What is
// named after a dispatch derives from its key.

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// isTicket is whether the key is a Jira ticket's: not a task's, and not a PR's or its fix's.
func isTicket(key string) bool { return !isTask(key) && !strings.Contains(key, "#") }

// A task is work I describe myself, with no ticket or PR behind it. Its key, task:<repo>-<n>,
// reads as neither a Jira key nor a PR's (`#`). A task with no repo is task:<n>.
const taskPrefix = "task:"

func isTask(key string) bool { return strings.HasPrefix(key, taskPrefix) }

// noRepoTask is whether the key is a task's with no repo, whose number has no repo name before it.
func noRepoTask(key string) bool {
	n, ok := strings.CutPrefix(key, taskPrefix)
	return ok && n != "" && !strings.Contains(n, "-")
}

// taskDir is the scratch directory a task with no repo works in, beside the state file.
func taskDir(key string) string { return filepath.Join(filepath.Dir(stateFile), "tasks", keySlug(key)) }

// A fix's key is its PR's with this prefix, fix:reports-app#1260: a review of the same PR keeps
// its own state, session and report.
const fixPrefix = "fix:"

func isFix(key string) bool { return strings.HasPrefix(key, fixPrefix) }

func fixKey(prKey string) string { return fixPrefix + prKey }

// newTaskKey reserves the repo's next task number, or with repo "", the next of the tasks with no
// repo. Numbers are never reused, so a new task's worktree and report can't land on an old one's.
func newTaskKey(repo string) (key string, n int, err error) {
	name := ""
	if repo != "" {
		name = filepath.Base(repo)
	}
	_, err = updateState(func(s *State) {
		s.TaskSeq[name]++
		n = s.TaskSeq[name]
	})
	if name == "" {
		return fmt.Sprintf("%s%d", taskPrefix, n), n, err
	}
	return fmt.Sprintf("%s%s-%d", taskPrefix, name, n), n, err
}

// taskTitle is the task's first line, short enough for the queue.
func taskTitle(task string) string {
	r := []rune(strings.TrimSpace(firstLine(strings.TrimSpace(task))))
	if len(r) > 72 {
		return string(r[:71]) + "…"
	}
	return string(r)
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func slug(text string) string {
	// NFKD splits é into e and a combining accent; drop the accent so it doesn't become a dash.
	plain := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFKD.String(strings.ToLower(text)))
	s := nonAlnum.ReplaceAllString(plain, "-")
	parts := strings.Split(strings.Trim(s, "-"), "-")
	return strings.Join(parts[:min(6, len(parts))], "-")
}

// keySlug is the key in lower case with dashes for everything else, whole: slug keeps six words,
// and a task in a repo with a long name has more.
func keySlug(key string) string {
	return strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(key), "-"), "-")
}

// sessionLabel names a dispatch's Rex session: a ticket's key and the start of its summary
// (fld-1671-my-van-always), a review's PR key (review-reports-app-1185), a task's key and the start
// of its title (task-foreman-3-add-a-dispatch). findSession relies on the key leading it.
// A fix's key and the start of its title lead its label the same way
// (fix-reports-app-1260-address-review-comments).
func sessionLabel(key, summary string) string {
	if strings.Contains(key, "#") && !isFix(key) {
		return "review-" + slug(key)
	}
	label := strings.ToLower(key)
	if isTask(key) || isFix(key) {
		label = keySlug(key)
	}
	if s := slug(summary); s != "" {
		words := strings.Split(s, "-")
		label += "-" + strings.Join(words[:min(3, len(words))], "-")
	}
	return label
}
