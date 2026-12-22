package github

// GitHub through gh: the open PRs the board and the queue list, with their checks, their reviews
// and their threads.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"foreman/internal/config"
	"foreman/internal/git"
	"foreman/internal/shell"
)

// Pr is a PR in the board's row shape: key `repo#n`, status, author as assignee.
type Pr struct {
	Key       string
	Summary   string
	Status    string
	Category  string
	Assignee  string
	Repo      string // owner/name
	Number    int
	URL       string
	Branch    string // the head branch
	Checkout  string
	Requested bool
	Mine      bool

	// What my PR waits on; others' PRs have none of it, but for Since and Draft of one that asks for my
	// review.
	Head string // its head commit
	// Since is when it was opened for review: made, or last taken out of draft. Of a PR that asks for
	// my review, when it asked.
	Since time.Time
	// News is the last thing someone else did on it, a bot aside ("ana approved"), and NewsAt when.
	News      string
	NewsAt    time.Time
	Base      string // the branch it merges into
	Draft     bool
	Conflict  bool     // it conflicts with its base
	Review    string   // "approved", "changes", or "" while its reviews aren't in
	CI        string   // "failed", "running", "passed", or "" without checks
	Failing   []string // the checks that failed, once each
	Needs     string   // what its failing or pending review check says it still needs
	Reviewers []string // who its review is requested from, people and teams
	Threads   int      // the open review threads whose last word isn't mine
}

type PrView struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	URL    string `json:"url"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	HeadRefName       string `json:"headRefName"`
	BaseRefName       string `json:"baseRefName"`
	HeadRefOid        string `json:"headRefOid"`
	IsCrossRepository bool   `json:"isCrossRepository"` // from a fork
	Additions         int    `json:"additions"`
	Deletions         int    `json:"deletions"`
	ChangedFiles      int    `json:"changedFiles"`
	IsDraft           bool   `json:"isDraft"`
	ReviewDecision    string `json:"reviewDecision"`
	Mergeable         string `json:"mergeable"`
	StatusCheckRollup []struct {
		Name       string `json:"name"`
		Context    string `json:"context"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		State      string `json:"state"`
	} `json:"statusCheckRollup"`
	Files []struct {
		Path      string `json:"path"`
		Additions int    `json:"additions"`
		Deletions int    `json:"deletions"`
	} `json:"files"`
}

var githubRemote = regexp.MustCompile(`(?i)github\.com[:/]([^/]+/[^/]+?)(?:\.git)?/?$`)

// Checkouts maps owner/name to the local checkout, for checkouts under config.PrRoots whose origin is on GitHub.
func Checkouts() map[string]string {
	out := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, dir := range git.ListRepos() {
		if !slices.ContainsFunc(config.PrRoots, func(root string) bool { return strings.HasPrefix(dir, root+"/") }) {
			continue
		}
		wg.Go(func() {
			url, _ := shell.Run("", "git", "-C", dir, "remote", "get-url", "origin")
			if m := githubRemote.FindStringSubmatch(strings.TrimSpace(url)); m != nil {
				mu.Lock()
				out[strings.ToLower(m[1])] = dir
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return out
}

var (
	loginMu sync.Mutex
	Login   string
)

// GhLogin is the signed-in GitHub user. Only success is cached: a board started offline or before
// `gh auth login` must still load PRs once that is fixed.
func GhLogin() (string, error) {
	loginMu.Lock()
	defer loginMu.Unlock()
	if Login != "" {
		return Login, nil
	}
	s, err := shell.Run("", "gh", "api", "user", "-q", ".login")
	if err != nil {
		return "", err
	}
	Login = strings.TrimSpace(s)
	return Login, nil
}

// One GraphQL request carries every search, so review requests and my PRs ride on the first page of
// all open PRs. Only mine ask for what they wait on (review, threads, checks and merge state): on
// every PR those fields make the search several times slower. Search pages hold 100, so each
// further 100 PRs is another request.
const prsQuery = `query($all: String!, $requested: String!, $mine: String!, $first: Boolean!, $after: String) {
  all: search(query: $all, type: ISSUE, first: 100, after: $after) {
    pageInfo { hasNextPage endCursor }
    nodes { ... on PullRequest { number title url headRefName isDraft updatedAt repository { name nameWithOwner } author { __typename login } } }
  }
  requested: search(query: $requested, type: ISSUE, first: 100) @include(if: $first) {
    nodes { ... on PullRequest {
      number createdAt repository { nameWithOwner }
      timelineItems(last: 20, itemTypes: [REVIEW_REQUESTED_EVENT]) { nodes { ... on ReviewRequestedEvent {
        createdAt requestedReviewer { ... on User { login } ... on Team { slug } }
      } } }
    } }
  }
  mine: search(query: $mine, type: ISSUE, first: 100) @include(if: $first) {
    nodes { ... on PullRequest {
      number reviewDecision mergeable baseRefName headRefOid createdAt repository { nameWithOwner }
      timelineItems(last: 1, itemTypes: [READY_FOR_REVIEW_EVENT]) { nodes { ... on ReadyForReviewEvent { createdAt } } }
      comments(last: 10) { nodes { author { __typename login } createdAt } }
      reviews(last: 10) { nodes { author { __typename login } state submittedAt } }
      reviewRequests(first: 20) { nodes { requestedReviewer { ... on User { login } ... on Team { name } } } }
      reviewThreads(first: 100) { nodes { isResolved comments(last: 1) { nodes { author { login } } } } }
      commits(last: 1) { nodes { commit { committedDate statusCheckRollup { contexts(first: 100) { nodes {
        ... on CheckRun { name status conclusion } ... on StatusContext { context state description }
      } } } } } }
    } }
  }
}`

type PrNode struct {
	Number     int    `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	Branch     string `json:"headRefName"`
	IsDraft    bool   `json:"isDraft"`
	UpdatedAt  string `json:"updatedAt"`
	Repository struct {
		Name          string `json:"name"`
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Author *struct {
		Typename string `json:"__typename"`
		Login    string `json:"login"`
	} `json:"author"`
	ReviewDecision string `json:"reviewDecision"`
	Mergeable      string `json:"mergeable"`
	Base           string `json:"baseRefName"`
	Head           string `json:"headRefOid"`
	CreatedAt      string `json:"createdAt"`
	TimelineItems  struct {
		Nodes []struct {
			CreatedAt         string `json:"createdAt"`
			RequestedReviewer *struct {
				Login string `json:"login"`
				Slug  string `json:"slug"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"timelineItems"`
	Comments struct {
		Nodes []prEvent `json:"nodes"`
	} `json:"comments"`
	Reviews struct {
		Nodes []prEvent `json:"nodes"`
	} `json:"reviews"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer *struct {
				Login string `json:"login"`
				Name  string `json:"name"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	ReviewThreads struct {
		Nodes []struct {
			IsResolved bool `json:"isResolved"`
			Comments   struct {
				Nodes []ghComment `json:"nodes"`
			} `json:"comments"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				CommittedDate     string `json:"committedDate"`
				StatusCheckRollup *struct {
					Contexts struct {
						Nodes []PrCheck `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// A PrCheck is a check run (name, status, conclusion) or a commit status (context, state).
type PrCheck struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Context    string `json:"context"`
	State      string `json:"state"`
	// Description is what a commit status says of itself.
	Description string `json:"description"`
}

// A prEvent is a comment on my PR (createdAt) or a review of it (state, submittedAt).
type prEvent struct {
	Author *struct {
		Typename string `json:"__typename"`
		Login    string `json:"login"`
	} `json:"author"`
	State       string `json:"state"`
	CreatedAt   string `json:"createdAt"`
	SubmittedAt string `json:"submittedAt"`
}

// News is the last thing someone else did on my PR, and when: a comment or a review, a reply in
// a thread being a review too. Bots' aren't news, nor is a review still being written. Nor is
// anything I answered since, by a comment, a review or a commit: I have read it then.
func (p PrNode) News(me string) (string, time.Time) {
	what, newest, mine := "", "", ""
	if n := p.Commits.Nodes; len(n) > 0 {
		mine = n[0].Commit.CommittedDate
	}
	for _, e := range append(slices.Clone(p.Comments.Nodes), p.Reviews.Nodes...) {
		at := cmp.Or(e.CreatedAt, e.SubmittedAt)
		switch {
		case at == "" || e.Author == nil || e.Author.Typename == "Bot" || e.State == "PENDING" || e.State == "DISMISSED":
		case strings.EqualFold(e.Author.Login, me):
			mine = max(mine, at)
		case at > newest:
			did := map[string]string{"": "commented", "APPROVED": "approved", "CHANGES_REQUESTED": "asked for changes"}[e.State]
			what, newest = e.Author.Login+" "+cmp.Or(did, "reviewed"), at
		}
	}
	if newest == "" || mine >= newest {
		return "", time.Time{}
	}
	at, _ := time.Parse(time.RFC3339, newest)
	return what, at
}

// AskedAt is when the PR last asked for my review: of me by name, else of a team, one of mine being
// why it is listed, else when it was made.
func (p PrNode) AskedAt(me string) time.Time {
	at, team := "", ""
	for _, e := range p.TimelineItems.Nodes {
		switch who := e.RequestedReviewer; {
		case who == nil:
		case strings.EqualFold(who.Login, me):
			at = e.CreatedAt
		case who.Slug != "":
			team = e.CreatedAt
		}
	}
	asked, _ := time.Parse(time.RFC3339, cmp.Or(at, team, p.CreatedAt))
	return asked
}

func (p PrNode) id() string {
	return strings.ToLower(fmt.Sprintf("%s#%d", p.Repository.NameWithOwner, p.Number))
}

// A check's state, whichever of a check run's conclusion and status or a commit status's state says it.
var (
	failedChecks  = []string{"FAILURE", "ERROR", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED"}
	runningChecks = []string{"", "PENDING", "QUEUED", "IN_PROGRESS", "EXPECTED", "WAITING"}
)

// WaitsOn fills in what my PR waits on, from its review, threads, checks and merge state. The
// review check stands for the reviews: failing or pending, they aren't in, whatever else GitHub
// says; passed, they are. Neither it nor an ignored check counts as CI.
func (p *Pr) WaitsOn(isDraft bool, own PrNode, me string) {
	p.Base, p.Head, p.Draft, p.Conflict = own.Base, own.Head, isDraft, own.Mergeable == "CONFLICTING"
	p.Since, _ = time.Parse(time.RFC3339, own.CreatedAt)
	if ready := own.TimelineItems.Nodes; len(ready) > 0 {
		if at, err := time.Parse(time.RFC3339, ready[len(ready)-1].CreatedAt); err == nil {
			p.Since = at
		}
	}
	p.News, p.NewsAt = own.News(me)
	for _, r := range own.ReviewRequests.Nodes {
		if who := r.RequestedReviewer; who != nil && cmp.Or(who.Login, who.Name) != "" {
			p.Reviewers = append(p.Reviewers, cmp.Or(who.Login, who.Name))
		}
	}
	for _, t := range own.ReviewThreads.Nodes {
		if last := t.Comments.Nodes; !t.IsResolved && (len(last) == 0 || !strings.EqualFold(last[len(last)-1].login(), me)) {
			p.Threads++
		}
	}
	var checks []PrCheck
	if n := own.Commits.Nodes; len(n) > 0 && n[0].Commit.StatusCheckRollup != nil {
		checks = n[0].Commit.StatusCheckRollup.Contexts.Nodes
	}
	reviewed := own.ReviewDecision == "APPROVED"
	running := false
	for _, c := range checks {
		name := cmp.Or(c.Name, c.Context)
		state := strings.ToUpper(cmp.Or(c.Conclusion, c.State, c.Status))
		failed, runs := slices.Contains(failedChecks, state), slices.Contains(runningChecks, state)
		switch {
		case slices.Contains(config.IgnoreChecks, name):
		case config.ReviewCheck != "" && name == config.ReviewCheck:
			reviewed = !failed && !runs
			if !reviewed {
				p.Needs = cmp.Or(c.Description, name+" hasn't passed")
			}
		case failed:
			if !slices.Contains(p.Failing, name) {
				p.Failing = append(p.Failing, name)
			}
		case runs:
			running = true
		default:
			p.CI = cmp.Or(p.CI, "passed")
		}
	}
	switch {
	case len(p.Failing) > 0:
		p.CI = "failed"
	case running:
		p.CI = "running"
	}
	switch {
	case own.ReviewDecision == "CHANGES_REQUESTED":
		p.Review = "changes"
	case reviewed:
		p.Review = "approved"
	}
}

// MyStatus is my PR's status cell and colour category from what it waits on.
func MyStatus(p Pr) (string, string) {
	mark := map[string]string{"passed": " ✓", "failed": " ✗", "running": " ●"}[p.CI]
	review := "in review"
	switch {
	case p.Draft:
		review = "draft"
	case p.Conflict:
		review = "conflict"
	case p.Review == "approved":
		review = "approved"
	case p.Review == "changes":
		review = "changes"
	case p.Threads > 0:
		review = "threads"
	}
	category := "To Do"
	switch {
	case p.CI == "failed" || review == "conflict" || review == "changes" || review == "threads":
		category = "Blocked"
	case review == "approved" && p.CI != "running":
		category = "Done"
	case p.CI == "running":
		category = "In Progress"
	}
	return review + mark, category
}

// MaxPrs bounds the list: a search page holds 100, and each further page is another request.
const MaxPrs = 500

// OpenPrs lists open PRs in repos I have checked out: review requests, then mine with their status,
// then other humans'. It loads up to MaxPrs; truncated says GitHub had more.
func OpenPrs() (prs []Pr, truncated bool, err error) {
	me, err := GhLogin()
	if err != nil {
		return nil, false, err
	}
	repos := Checkouts()
	if len(repos) == 0 {
		return nil, false, nil
	}
	names := make([]string, 0, len(repos))
	for r := range repos {
		names = append(names, "repo:"+r)
	}
	scope := "is:pr is:open archived:false " + strings.Join(names, " ")

	var nodes, requested, mine []PrNode
	after := ""
	for page := 0; ; page++ {
		args := []string{"api", "graphql", "-f", "query=" + prsQuery,
			"-f", "all=" + scope, "-f", "requested=" + scope + " review-requested:@me", "-f", "mine=" + scope + " author:@me"}
		if after != "" {
			args = append(args, "-f", "after="+after)
		}
		args = append(args, "-F", "first="+strconv.FormatBool(page == 0))
		out, err := shell.Run("", "gh", args...)
		if err != nil {
			return nil, false, err
		}
		var res struct {
			Data struct {
				All struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []PrNode `json:"nodes"`
				} `json:"all"`
				Requested struct{ Nodes []PrNode } `json:"requested"`
				Mine      struct{ Nodes []PrNode } `json:"mine"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			return nil, false, err
		}
		nodes = append(nodes, res.Data.All.Nodes...)
		if page == 0 {
			requested, mine = res.Data.Requested.Nodes, res.Data.Mine.Nodes
		}
		if !res.Data.All.PageInfo.HasNextPage {
			break
		}
		if len(nodes) >= MaxPrs {
			truncated = true
			break
		}
		after = res.Data.All.PageInfo.EndCursor
	}

	wanted := map[string]PrNode{}
	for _, p := range requested {
		wanted[p.id()] = p
	}
	status := map[string]PrNode{}
	for _, p := range mine {
		status[p.id()] = p
	}
	type row struct {
		pr      Pr
		updated string
	}
	var rows []row
	for _, p := range nodes {
		if p.Number == 0 || (p.Author != nil && p.Author.Typename == "Bot") {
			continue
		}
		own, isMine := status[p.id()]
		asked, isRequested := wanted[p.id()]
		author := ""
		if p.Author != nil {
			author = p.Author.Login
		}
		repo := p.Repository.NameWithOwner
		pr := Pr{
			Key:       fmt.Sprintf("%s#%d", p.Repository.Name, p.Number),
			Summary:   p.Title,
			Assignee:  author,
			Repo:      repo,
			Number:    p.Number,
			URL:       p.URL,
			Branch:    p.Branch,
			Checkout:  repos[strings.ToLower(repo)],
			Requested: isRequested,
			Mine:      isMine,
		}
		switch {
		case isMine:
			pr.WaitsOn(p.IsDraft, own, me)
			pr.Status, pr.Category = MyStatus(pr)
		case isRequested:
			pr.Status, pr.Category = "requested", "In Progress"
			pr.Since, pr.Draft = asked.AskedAt(me), p.IsDraft
		case p.IsDraft:
			pr.Status, pr.Category = "draft", "To Do"
		default:
			pr.Status, pr.Category = "open", "To Do"
		}
		rows = append(rows, row{pr, p.UpdatedAt})
	}
	prRank := func(p Pr) int {
		if p.Requested {
			return 2
		}
		if p.Mine {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		if d := prRank(b.pr) - prRank(a.pr); d != 0 {
			return d
		}
		return strings.Compare(b.updated, a.updated)
	})
	prs = make([]Pr, len(rows))
	for n, r := range rows {
		prs[n] = r.pr
	}
	return prs, truncated, nil
}

func ViewPr(pr Pr) (PrView, error) {
	const fields = "title,body,url,author,headRefName,baseRefName,headRefOid,isCrossRepository,additions,deletions,changedFiles,isDraft,reviewDecision,mergeable,statusCheckRollup,files"
	var v PrView
	out, err := shell.Run("", "gh", "pr", "view", strconv.Itoa(pr.Number), "-R", pr.Repo, "--json", fields)
	if err != nil {
		return v, err
	}
	return v, json.Unmarshal([]byte(out), &v)
}

func PrMarkdown(pr Pr, v PrView) string {
	var meta []string
	meta = append(meta,
		"Author: "+v.Author.Login,
		fmt.Sprintf("`%s` → `%s`", v.HeadRefName, v.BaseRefName),
		fmt.Sprintf("+%d −%d in %d files", v.Additions, v.Deletions, v.ChangedFiles))
	if v.IsDraft {
		meta = append(meta, "Draft")
	}
	if v.ReviewDecision != "" {
		meta = append(meta, "Review: "+strings.ReplaceAll(strings.ToLower(v.ReviewDecision), "_", " "))
	}
	if v.Mergeable == "CONFLICTING" {
		meta = append(meta, "Merge conflicts")
	}
	body := strings.TrimSpace(strings.ReplaceAll(v.Body, "\r", ""))
	if body == "" {
		body = "_No description._"
	}
	lines := []string{fmt.Sprintf("# %s: %s", pr.Key, v.Title), "", v.URL, strings.Join(meta, " · "), "", body, ""}
	lines = append(lines, Checks(v)...)
	lines = append(lines, "## Files", "")
	for _, f := range v.Files {
		lines = append(lines, fmt.Sprintf("- `%s` +%d −%d", f.Path, f.Additions, f.Deletions))
	}
	return strings.Join(lines, "\n")
}

// Checks is a Checks section listing failing and running checks, or one line when all pass. A
// review check that hasn't passed waits for reviews rather than fails, and ignored checks are left out.
func Checks(v PrView) []string {
	if len(v.StatusCheckRollup) == 0 {
		return nil
	}
	var bad, running []string
	total := 0
	for _, c := range v.StatusCheckRollup {
		name := cmp.Or(c.Name, c.Context, "?")
		state := strings.ToUpper(cmp.Or(c.Conclusion, c.State, c.Status))
		failed, runs := slices.Contains(failedChecks, state), slices.Contains(runningChecks, state)
		if slices.Contains(config.IgnoreChecks, name) {
			continue
		}
		total++
		switch {
		case config.ReviewCheck != "" && name == config.ReviewCheck && (failed || runs):
			running = append(running, fmt.Sprintf("- ○ %s waits for its reviews", name))
		case failed:
			bad = append(bad, fmt.Sprintf("- ✗ **%s** %s", name, strings.ReplaceAll(strings.ToLower(state), "_", " ")))
		case runs:
			running = append(running, fmt.Sprintf("- ● %s running", name))
		}
	}
	lines := append(bad, running...)
	out := append([]string{"## Checks", ""}, lines...)
	if len(lines) > 0 {
		out = append(out, "")
	}
	return append(out, fmt.Sprintf("%d/%d passed", total-len(lines), total), "")
}

var jiraKeyRe = regexp.MustCompile(`\b[A-Z][A-Z0-9]+-\d+\b`)

// JiraKey is the first Jira key in the PR's title or branch, e.g. FLD-1574.
func JiraKey(pr Pr, v *PrView) string {
	branch := pr.Branch
	if v != nil {
		branch = v.HeadRefName
	}
	return jiraKeyRe.FindString(strings.ToUpper(pr.Summary + " " + branch))
}

// A PR's conversation, reviews and inline review threads: what a fix works from. One page of each;
// the markdown says when there is more.
const discussionQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviews(first: 100) { totalCount nodes { author { login } state body submittedAt } }
      comments(first: 100) { totalCount nodes { author { login } body createdAt } }
      reviewThreads(first: 100) { totalCount nodes {
        isResolved isOutdated path line originalLine
        comments(first: 50) { totalCount nodes { author { login } body createdAt } }
      } }
    }
  }
}`

type ghComment struct {
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
	State       string `json:"state"` // a review's
	Body        string `json:"body"`
	CreatedAt   string `json:"createdAt"`
	SubmittedAt string `json:"submittedAt"`
}

func (c ghComment) login() string {
	if c.Author == nil {
		return "ghost"
	}
	return c.Author.Login
}

type ghThread struct {
	IsResolved   bool   `json:"isResolved"`
	IsOutdated   bool   `json:"isOutdated"`
	Path         string `json:"path"`
	Line         int    `json:"line"`
	OriginalLine int    `json:"originalLine"`
	Comments     struct {
		TotalCount int         `json:"totalCount"`
		Nodes      []ghComment `json:"nodes"`
	} `json:"comments"`
}

type PrDiscussion struct {
	Reviews struct {
		TotalCount int         `json:"totalCount"`
		Nodes      []ghComment `json:"nodes"`
	} `json:"reviews"`
	Comments struct {
		TotalCount int         `json:"totalCount"`
		Nodes      []ghComment `json:"nodes"`
	} `json:"comments"`
	ReviewThreads struct {
		TotalCount int        `json:"totalCount"`
		Nodes      []ghThread `json:"nodes"`
	} `json:"reviewThreads"`
}

func Discussion(pr Pr) (PrDiscussion, error) {
	owner, name, _ := strings.Cut(pr.Repo, "/")
	out, err := shell.Run("", "gh", "api", "graphql", "-f", "query="+discussionQuery,
		"-f", "owner="+owner, "-f", "name="+name, "-F", "number="+strconv.Itoa(pr.Number))
	if err != nil {
		return PrDiscussion{}, err
	}
	var res struct {
		Data struct {
			Repository struct {
				PullRequest *PrDiscussion `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return PrDiscussion{}, err
	}
	if res.Data.Repository.PullRequest == nil {
		return PrDiscussion{}, fmt.Errorf("GitHub has no PR %s#%d", pr.Repo, pr.Number)
	}
	return *res.Data.Repository.PullRequest, nil
}

// DiscussionMarkdown lists the reviews with something to say, the unresolved review threads and the
// conversation, each comment quoted under its author so its own headings can't break the prompt's.
func DiscussionMarkdown(d PrDiscussion) string {
	quote := func(c ghComment, when string) []string {
		lines := []string{fmt.Sprintf("**%s** (%s):", c.login(), cmp.Or(when, "?")), ""}
		for _, l := range strings.Split(strings.TrimSpace(strings.ReplaceAll(c.Body, "\r", "")), "\n") {
			lines = append(lines, strings.TrimRight("> "+l, " "))
		}
		return append(lines, "")
	}
	more := func(shown, total int, what string) []string {
		if total > shown {
			return []string{fmt.Sprintf("_%d more %s not shown; read them with `gh`._", total-shown, what), ""}
		}
		return nil
	}

	out := []string{"## Reviews", ""}
	n := 0
	for _, r := range d.Reviews.Nodes {
		// An empty COMMENTED review only carries inline comments, which the threads show.
		if r.State == "PENDING" || (strings.TrimSpace(r.Body) == "" && r.State != "CHANGES_REQUESTED") {
			continue
		}
		n++
		state := strings.ReplaceAll(strings.ToLower(r.State), "_", " ")
		if strings.TrimSpace(r.Body) == "" {
			out = append(out, fmt.Sprintf("**%s** (%s): %s, no comment.", r.login(), cmp.Or(r.SubmittedAt, "?"), state), "")
			continue
		}
		lines := quote(r, r.SubmittedAt)
		lines[0] = strings.TrimSuffix(lines[0], ":") + ", " + state + ":"
		out = append(out, lines...)
	}
	if n == 0 {
		out = append(out, "_None with a comment._", "")
	}
	out = append(out, more(len(d.Reviews.Nodes), d.Reviews.TotalCount, "reviews")...)

	resolved := 0
	var threads []string
	for _, t := range d.ReviewThreads.Nodes {
		if t.IsResolved {
			resolved++
			continue
		}
		where := "`" + t.Path + "`"
		if line := cmp.Or(t.Line, t.OriginalLine); line != 0 {
			where = fmt.Sprintf("`%s:%d`", t.Path, line)
		}
		if t.IsOutdated {
			where += " (outdated: the code moved since)"
		}
		threads = append(threads, "### "+where, "")
		for _, c := range t.Comments.Nodes {
			threads = append(threads, quote(c, c.CreatedAt)...)
		}
		threads = append(threads, more(len(t.Comments.Nodes), t.Comments.TotalCount, "replies")...)
	}
	out = append(out, "## Unresolved review threads", "")
	if len(threads) == 0 {
		out = append(out, "_None._", "")
	}
	out = append(out, threads...)
	if resolved > 0 {
		out = append(out, fmt.Sprintf("_%d resolved threads left out._", resolved), "")
	}
	out = append(out, more(len(d.ReviewThreads.Nodes), d.ReviewThreads.TotalCount, "threads")...)

	out = append(out, "## Conversation", "")
	if len(d.Comments.Nodes) == 0 {
		out = append(out, "_No comments._", "")
	}
	for _, c := range d.Comments.Nodes {
		out = append(out, quote(c, c.CreatedAt)...)
	}
	out = append(out, more(len(d.Comments.Nodes), d.Comments.TotalCount, "comments")...)
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}
