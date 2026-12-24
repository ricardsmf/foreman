package github

// What becomes of PRs: mine out of draft and on main, and how one ended.

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"foreman/internal/shell"
)

// MarkReady takes a PR of mine out of draft, which asks its reviewers.
func MarkReady(p Pr) error {
	_, err := shell.Run("", "gh", "pr", "ready", strconv.Itoa(p.Number), "--repo", p.Repo)
	return err
}

// OnMain are those of the merged PRs, by key, whose merge is on their repo's main branch: main, or
// master, or else GitHub's default. A PR may merge into another branch first, as into develop.
func OnMain(keys []string) (map[string]bool, error) {
	repos := map[string]string{} // owner/name, by the name a key has
	for r := range Checkouts() {
		repos[filepath.Base(r)] = r
	}
	numbers := map[string][]string{}
	for _, k := range keys {
		name, num, _ := strings.Cut(k, "#")
		if _, err := strconv.Atoi(num); err == nil && repos[strings.ToLower(name)] != "" && !slices.Contains(numbers[name], num) {
			numbers[name] = append(numbers[name], num)
		}
	}
	on := map[string]bool{}
	for name, nums := range numbers {
		owner, repo, _ := strings.Cut(repos[strings.ToLower(name)], "/")
		ask := func(fields string, into any) error {
			out, err := shell.Run("", "gh", "api", "graphql", "-f", "owner="+owner, "-f", "name="+repo,
				"-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){"+fields+"}}")
			if err != nil {
				return err
			}
			return json.Unmarshal([]byte(out), into)
		}
		fields := `main:ref(qualifiedName:"refs/heads/main"){name} master:ref(qualifiedName:"refs/heads/master"){name} other:defaultBranchRef{name}`
		for _, n := range nums {
			fields += fmt.Sprintf(" p%[1]s:pullRequest(number:%[1]s){mergeCommit{oid}}", n)
		}
		var found struct {
			Data struct {
				Repository map[string]*struct {
					Name        string
					MergeCommit *struct{ Oid string }
				}
			}
		}
		if err := ask(fields, &found); err != nil {
			return on, err
		}
		branch, compare := "", ""
		for _, b := range []string{"main", "master", "other"} {
			if ref := found.Data.Repository[b]; ref != nil && branch == "" {
				branch = ref.Name
			}
		}
		for _, n := range nums {
			if p := found.Data.Repository["p"+n]; p != nil && p.MergeCommit != nil {
				compare += fmt.Sprintf(" p%s:compare(headRef:%q){status}", n, p.MergeCommit.Oid)
			}
		}
		if branch == "" || compare == "" {
			continue
		}
		var stands struct {
			Data struct {
				Repository struct {
					Ref map[string]*struct{ Status string }
				}
			}
		}
		if err := ask(fmt.Sprintf("ref(qualifiedName:%q){%s}", "refs/heads/"+branch, compare), &stands); err != nil {
			return on, err
		}
		for _, n := range nums {
			// Nothing of the merge is ahead of the branch.
			if c := stands.Data.Repository.Ref["p"+n]; c != nil && (c.Status == "BEHIND" || c.Status == "IDENTICAL") {
				on[name+"#"+n] = true
			}
		}
	}
	return on, nil
}

// A PrOutcome is a PR as GitHub has it now: "OPEN", "MERGED" or "CLOSED", with its head and when it
// ended.
type PrOutcome struct {
	State    string    `json:"state"`
	Head     string    `json:"headRefOid"`
	Branch   string    `json:"headRefName"`
	MergedAt time.Time `json:"mergedAt"`
	ClosedAt time.Time `json:"closedAt"`
}

// Ended is whether the PR is merged or closed.
func (o PrOutcome) Ended() bool { return o.State == "MERGED" || o.State == "CLOSED" }

// Outcome asks GitHub how the PR numbered num, in the repo dir is a checkout of, stands; tests put a
// fake here.
var Outcome = func(dir, num string) (PrOutcome, error) {
	var o PrOutcome
	out, err := shell.Run(dir, "gh", "pr", "view", num, "--json", "state,headRefOid,headRefName,mergedAt,closedAt")
	if err != nil {
		return o, err
	}
	return o, json.Unmarshal([]byte(out), &o)
}
