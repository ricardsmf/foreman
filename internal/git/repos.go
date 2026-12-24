package git

// The repos a dispatch can go to: the main checkouts under the roots, which foreman repos lists,
// and the checkout a directory belongs to.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"foreman/internal/paths"
	"foreman/internal/shell"
	"foreman/internal/state"
)

func ListRepos() []string {
	var repos []string
	for _, root := range paths.RepoRoots {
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

// RepoAt is the main checkout of the repo dir is in, from anywhere inside it or inside one of its
// worktrees; "" outside git.
func RepoAt(dir string) string {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if main := MainCheckout(d); main != "" {
			return main
		}
		if d == filepath.Dir(d) {
			return ""
		}
	}
}

// gitDir is the git directory of the checkout in dir: its .git, or the one its .git file points to.
// "" when dir isn't a checkout. It reads files rather than run git, since the queue asks for every
// item at each poll.
func gitDir(dir string) string {
	dotGit := filepath.Join(dir, ".git")
	st, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if st.IsDir() {
		return dotGit
	}
	b, _ := os.ReadFile(dotGit)
	to, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return ""
	}
	if !filepath.IsAbs(to) {
		to = filepath.Join(dir, to)
	}
	return to
}

// MainCheckout is the checkout that owns dir: dir itself when its .git is a directory, else the one
// its .git file points into. "" when dir isn't a checkout.
func MainCheckout(dir string) string {
	gitdir := gitDir(dir)
	if gitdir == filepath.Join(dir, ".git") {
		return dir
	}
	// <main>/.git/worktrees/<name>
	worktrees := filepath.Dir(gitdir)
	if filepath.Base(worktrees) != "worktrees" {
		return ""
	}
	return filepath.Dir(filepath.Dir(worktrees))
}

// Owner is the main checkout that owns dir, and whether dir is that checkout itself rather than a
// worktree of it.
func Owner(dir string) (repo string, main bool, err error) {
	out, err := shell.Run("", "git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", false, err
	}
	dirs := strings.Split(strings.TrimSpace(out), "\n")
	if len(dirs) != 2 {
		return "", false, fmt.Errorf("git rev-parse in %s: %q", paths.Tilde(dir), out)
	}
	// A worktree's git directory is its own, under the main checkout's; the main checkout's is the common one.
	return filepath.Dir(dirs[1]), dirs[0] == dirs[1], nil
}

// RepoOf names the repo a dispatch works in, by its main checkout's directory: from the key for a
// PR, a fix or a task, else from the worktree's .git file. A worktree that is gone gives its name
// less the ticket key; a directory outside git gives "".
func RepoOf(key, dir string) string {
	if r, ok := strings.CutPrefix(key, "task:"); ok {
		if i := strings.LastIndex(r, "-"); i > 0 {
			return r[:i]
		}
		if state.NoRepoTask(key) {
			return ""
		}
	}
	if r, _, ok := strings.Cut(strings.TrimPrefix(key, "fix:"), "#"); ok {
		return r
	}
	if dir == "" {
		return ""
	}
	if main := MainCheckout(dir); main != "" {
		return filepath.Base(main)
	}
	if paths.Exists(dir) {
		return ""
	}
	base := filepath.Base(dir)
	if key != "" {
		base = strings.TrimSuffix(base, "-"+strings.ToLower(key))
	}
	return base
}

// RemoteRepo is the owner/name a remote URL ends in, lowercased, in any of git's URL forms
// (scheme://user@host:port/o/r.git, user@host:o/r): a clone on another host may reach the same repo
// by another URL. "" when the URL has no owner and name.
func RemoteRepo(url string) string {
	url = strings.ToLower(strings.TrimSpace(url))
	url = strings.TrimSuffix(strings.TrimSuffix(url, "/"), ".git")
	parts := strings.FieldsFunc(url, func(r rune) bool { return r == '/' || r == ':' })
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}
