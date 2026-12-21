package main

// The repos a dispatch can go to: the main checkouts under the roots, which foreman repos lists,
// and the checkout a directory belongs to.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func listRepos() []string {
	var repos []string
	for _, root := range repoRoots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
		for _, name := range names {
			dir := filepath.Join(root, name)
			// A main checkout has a .git directory; worktrees have a .git file.
			if st, err := os.Stat(filepath.Join(dir, ".git")); err == nil && st.IsDir() {
				repos = append(repos, dir)
			}
		}
	}
	return repos
}

// repoAt is the main checkout of the repo dir is in, from anywhere inside it or inside one of its
// worktrees; "" outside git.
func repoAt(dir string) string {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if main := mainCheckout(d); main != "" {
			return main
		}
		if d == filepath.Dir(d) {
			return ""
		}
	}
}

// mainCheckout is the checkout that owns dir: dir itself when its .git is a directory, else the one
// its .git file points into. "" when dir isn't a checkout. It reads files rather than run git, since
// the queue asks for every item at each poll.
func mainCheckout(dir string) string {
	dotGit := filepath.Join(dir, ".git")
	st, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if st.IsDir() {
		return dir
	}
	b, err := os.ReadFile(dotGit)
	if err != nil {
		return ""
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return ""
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(dir, gitdir)
	}
	// <main>/.git/worktrees/<name>
	worktrees := filepath.Dir(gitdir)
	if filepath.Base(worktrees) != "worktrees" {
		return ""
	}
	return filepath.Dir(filepath.Dir(worktrees))
}

// owner is the main checkout that owns dir, and whether dir is that checkout itself rather than a
// worktree of it.
func owner(dir string) (repo string, main bool, err error) {
	out, err := sh("", "git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", false, err
	}
	dirs := strings.Split(strings.TrimSpace(out), "\n")
	if len(dirs) != 2 {
		return "", false, fmt.Errorf("git rev-parse in %s: %q", tilde(dir), out)
	}
	// A worktree's git directory is its own, under the main checkout's; the main checkout's is the common one.
	return filepath.Dir(dirs[1]), dirs[0] == dirs[1], nil
}

// repoOf names the repo a dispatch works in, by its main checkout's directory: from the key for a
// PR, a fix or a task, else from the worktree's .git file. A worktree that is gone gives its name
// less the ticket key; a directory outside git gives "".
func repoOf(key, dir string) string {
	if r, ok := strings.CutPrefix(key, "task:"); ok {
		if i := strings.LastIndex(r, "-"); i > 0 {
			return r[:i]
		}
		if noRepoTask(key) {
			return ""
		}
	}
	if r, _, ok := strings.Cut(strings.TrimPrefix(key, "fix:"), "#"); ok {
		return r
	}
	if dir == "" {
		return ""
	}
	if main := mainCheckout(dir); main != "" {
		return filepath.Base(main)
	}
	if exists(dir) {
		return ""
	}
	base := filepath.Base(dir)
	if key != "" {
		base = strings.TrimSuffix(base, "-"+strings.ToLower(key))
	}
	return base
}

// A repoInfo is a repo a dispatch can go to, as the repos command reports it.
type repoInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Agent is the agent a dispatch there starts on.
	Agent string `json:"agent"`
	// Here is whether the directory asked about is inside the repo or one of its worktrees.
	Here bool `json:"here,omitempty"`
}

// runRepos lists the repos a dispatch takes, each with the agent it would start on, and the
// agents there are: what a picker outside foreman shows, such as the one in Rex's palette.
func runRepos(argv []string, out io.Writer) error {
	fs := newFlags("repos")
	asJSON := fs.Bool("json", false, "")
	dir := fs.String("in", "", "")
	origin := fs.String("origin", "", "")
	if _, err := parseFlags(fs, argv, 0); err != nil {
		return err
	}
	if *dir == "" {
		*dir, _ = os.Getwd()
	}
	here, s, clone := repoAt(*dir), loadState(), remoteRepo(*origin)
	infos := []repoInfo{}
	nameW, pathW := 0, 0
	for _, r := range listRepos() {
		info := repoInfo{Name: filepath.Base(r), Path: r, Agent: defaultAgent(s, r), Here: samePath(r, here)}
		if clone != "" && !info.Here {
			url, _ := sh("", "git", "-C", r, "remote", "get-url", "origin")
			info.Here = remoteRepo(url) == clone
		}
		infos = append(infos, info)
		nameW, pathW = max(nameW, len(info.Name)), max(pathW, len(tilde(r)))
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Repos  []repoInfo `json:"repos"`
			Agents []Agent    `json:"agents"`
			// NoRepoAgent is the agent a task with no repo starts on.
			NoRepoAgent string `json:"noRepoAgent"`
		}{infos, agents, defaultAgent(s, "")})
	}
	for _, r := range infos {
		note := ""
		if r.Here {
			note = "  here"
		}
		if _, err := fmt.Fprintf(out, "%-*s  %-*s  %s%s\n", nameW, r.Name, pathW, tilde(r.Path), r.Agent, note); err != nil {
			return err
		}
	}
	return nil
}

// remoteRepo is the owner/name a remote URL ends in, lowercased, in any of git's URL forms
// (scheme://user@host:port/o/r.git, user@host:o/r): a clone on another host may reach the same repo
// by another URL. "" when the URL has no owner and name.
func remoteRepo(url string) string {
	url = strings.ToLower(strings.TrimSpace(url))
	url = strings.TrimSuffix(strings.TrimSuffix(url, "/"), ".git")
	parts := strings.FieldsFunc(url, func(r rune) bool { return r == '/' || r == ':' })
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}
