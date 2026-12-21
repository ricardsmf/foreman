package cli

// foreman host: what foreman on an agent host does for the foreman that dispatched there, which
// runs it through Rex (rex's hosts_cli.go). Each command prints JSON.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"foreman/internal/config"
	"foreman/internal/git"
	"foreman/internal/paths"
	"foreman/internal/place"
	"foreman/internal/shell"
	"foreman/internal/state"
)

func RunHost(argv []string, out io.Writer) error {
	err := RunHostCmd(argv, out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return err
}

func RunHostCmd(argv []string, out io.Writer) error {
	if len(argv) == 0 {
		return errors.New("foreman host takes version, prepare, files, bundle, status or remove")
	}
	enc := json.NewEncoder(out)
	args := argv[1:]
	switch argv[0] {
	case "version":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, place.FileSum(exe))
		return err
	case "prepare":
		if len(args) != 1 {
			return errors.New("foreman host prepare takes the spec, as base64 JSON")
		}
		var spec place.WorktreeSpec
		b, err := base64.StdEncoding.DecodeString(args[0])
		if err == nil {
			err = json.Unmarshal(b, &spec)
		}
		if err != nil {
			return fmt.Errorf("reading the spec: %w", err)
		}
		p, err := hostPrepare(spec)
		if err != nil {
			return err
		}
		return enc.Encode(p)
	case "files":
		found := map[string]place.HostEvidence{}
		for _, key := range args {
			found[key] = evidenceFiles(state.EvidenceDir(key))
		}
		return enc.Encode(found)
	case "bundle":
		if len(args) != 3 {
			return errors.New("foreman host bundle takes DIR FROM FILE")
		}
		b, err := bundleWork(args[0], args[1], paths.ExpandHome(args[2]))
		if err != nil {
			return err
		}
		return enc.Encode(b)
	case "status":
		found := map[string]place.HostWorktree{}
		for _, dir := range args {
			found[dir] = worktreeStatus(dir)
		}
		return enc.Encode(found)
	case "remove":
		if len(args) != 4 {
			return errors.New("foreman host remove takes REPO DIR BRANCH HEAD")
		}
		// REPO as the dispatching machine names it, ~/ for the home directory; DIR as the host gave it.
		deleted, err := git.RemoveWorktree(paths.ExpandHome(args[0]), args[1], args[2], args[3])
		if err != nil {
			return err
		}
		return enc.Encode(map[string]bool{"deleted": deleted})
	}
	return fmt.Errorf("foreman host has no %q", argv[0])
}

// hostPrepare makes the worktree the spec asks for, as a dispatch on this machine would (here),
// cloning the repo first when this host has no checkout of it. What it did is the result's Log.
func hostPrepare(spec place.WorktreeSpec) (place.Prepared, error) {
	var log []string
	logf := func(line string) { log = append(log, line) }
	spec.Repo = paths.ExpandHome(spec.Repo)
	if !paths.Exists(spec.Repo) {
		if spec.Origin == "" {
			return place.Prepared{}, fmt.Errorf("no checkout at %s to work in", paths.Tilde(spec.Repo))
		}
		logf("Cloning " + spec.Origin + " to " + paths.Tilde(spec.Repo))
		if _, err := shell.RunFor(shell.FetchTimeout, "", "git", "clone", "--quiet", spec.Origin, spec.Repo); err != nil {
			return place.Prepared{}, fmt.Errorf("cloning %s: %w", spec.Origin, err)
		}
	}
	if spec.BranchPrefix != "" {
		config.BranchPrefix = spec.BranchPrefix
	}
	p, err := place.Here{}.Prepare(spec, logf)
	p.Log = log
	return p, err
}

// evidenceFiles lists the regular files under dir.
func evidenceFiles(dir string) place.HostEvidence {
	ev := place.HostEvidence{Dir: dir, Files: []place.HostFile{}}
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		st, err := e.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		ev.Files = append(ev.Files, place.HostFile{Path: rel, Size: st.Size(), Mod: st.ModTime().Unix()})
		return nil
	})
	return ev
}

// bundleWork writes the commits dir's HEAD has since from to file, a git bundle, when it has any.
// With no from, the whole history goes.
func bundleWork(dir, from, file string) (place.HostBundle, error) {
	head := git.HeadCommit(dir)
	if head == "" {
		return place.HostBundle{}, fmt.Errorf("%s has no commit", paths.Tilde(dir))
	}
	b := place.HostBundle{Head: head}
	if head == from {
		return b, nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return b, err
	}
	args := []string{"-C", dir, "bundle", "create", "--quiet", file, "HEAD"}
	if from != "" {
		args = append(args, "^"+from)
	}
	if _, err := shell.Run("", "git", args...); err != nil {
		return b, err
	}
	b.Bundle = file
	return b, nil
}

func worktreeStatus(dir string) place.HostWorktree {
	if !paths.Exists(dir) {
		return place.HostWorktree{}
	}
	w := place.HostWorktree{Exists: true}
	w.Branch, w.Head = git.WorktreeHead(dir)
	if out, err := shell.Run(dir, "git", "status", "--porcelain"); err == nil {
		w.Dirty = strings.TrimSpace(out) != ""
	}
	return w
}
