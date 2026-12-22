package cli

// foreman repos: the repos a dispatch can go to, with the agent each starts on.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"foreman/internal/agents"
	"foreman/internal/git"
	"foreman/internal/paths"
	"foreman/internal/shell"
	"foreman/internal/state"
)

// RunRepos lists the repos a dispatch takes, each with the agent it would start on, and the
// agents there are: what a picker outside foreman shows, such as the one in Rex's palette.
func RunRepos(argv []string, out io.Writer) error {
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
	here, s, clone := git.RepoAt(*dir), state.Load(), git.RemoteRepo(*origin)
	infos := []repoInfo{}
	nameW, pathW := 0, 0
	for _, r := range git.ListRepos() {
		info := repoInfo{Name: filepath.Base(r), Path: r, Agent: agents.Default(s, r), Here: paths.SamePath(r, here)}
		if clone != "" && !info.Here {
			url, _ := shell.Run("", "git", "-C", r, "remote", "get-url", "origin")
			info.Here = git.RemoteRepo(url) == clone
		}
		infos = append(infos, info)
		nameW, pathW = max(nameW, len(info.Name)), max(pathW, len(paths.Tilde(r)))
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Repos  []repoInfo     `json:"repos"`
			Agents []agents.Agent `json:"agents"`
			// NoRepoAgent is the agent a task with no repo starts on.
			NoRepoAgent string `json:"noRepoAgent"`
			// Projects gives each Jira project's last repo, the one a ticket of it goes to.
			Projects map[string]string `json:"projects,omitempty"`
		}{infos, agents.All, agents.Default(s, ""), s.RepoByProject})
	}
	for _, r := range infos {
		note := ""
		if r.Here {
			note = "  here"
		}
		if _, err := fmt.Fprintf(out, "%-*s  %-*s  %s%s\n", nameW, r.Name, pathW, paths.Tilde(r.Path), r.Agent, note); err != nil {
			return err
		}
	}
	return nil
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
