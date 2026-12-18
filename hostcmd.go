package main

// foreman host: what foreman on an agent host does for foreman on the Mac, which runs it through
// Rex (hosts.go). Each command prints JSON.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// hostForemanBin is foreman on a host, from the home directory a host command starts in.
const hostForemanBin = "./.local/bin/foreman"

// fileSum is the SHA-256 of the file at p, "" when it can't be read: the Mac compares a host's
// foreman with the Linux build it keeps for it, byte for byte.
func fileSum(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// A hostSpec is the worktree a dispatch on a host needs, as the Mac asks for it.
type hostSpec struct {
	Kind string `json:"kind"` // ticket or task
	// Repo is the repo's checkout on the host, ~/ for its home directory: where it is on the Mac.
	Repo string `json:"repo"`
	// Origin is cloned to Repo when the host has no checkout there.
	Origin   string `json:"origin,omitempty"`
	Key      string `json:"key"`
	Summary  string `json:"summary,omitempty"` // a ticket's
	Last     string `json:"last,omitempty"`    // the branch a ticket's last worktree was on
	Title    string `json:"title,omitempty"`   // a task's
	N        int    `json:"n,omitempty"`       // a task's number
	Base     string `json:"base,omitempty"`    // the branch a task starts from
	Worktree bool   `json:"worktree"`
	// BranchPrefix is the Mac's, which a host without its config doesn't know.
	BranchPrefix string `json:"branchPrefix"`
}

// hostPrepared is the worktree prepared, and where the agent's report and evidence go there.
type hostPrepared struct {
	Dir          string   `json:"dir"`
	Branch       string   `json:"branch"`
	From         string   `json:"from"`
	Evidence     string   `json:"evidence"`
	EvidenceRoot string   `json:"evidenceRoot"`
	Log          []string `json:"log"`
}

// hostFile is a file of an agent's evidence on the host: its path in the evidence directory, size
// and modification time in seconds.
type hostFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Mod  int64  `json:"mod"`
}

type hostEvidence struct {
	Dir   string     `json:"dir"`
	Files []hostFile `json:"files"`
}

// hostBundle is an agent's branch since it started, as a git bundle on the host; Bundle is "" when
// it has no commit of its own.
type hostBundle struct {
	Head   string `json:"head"`
	Bundle string `json:"bundle,omitempty"`
}

// hostWorktree is what cleanup needs of a worktree on the host.
type hostWorktree struct {
	Exists bool   `json:"exists"`
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	Dirty  bool   `json:"dirty,omitempty"`
}

func runHost(argv []string, out io.Writer) error {
	err := runHostCmd(argv, out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return err
}

func runHostCmd(argv []string, out io.Writer) error {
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
		_, err = fmt.Fprintln(out, fileSum(exe))
		return err
	case "prepare":
		if len(args) != 1 {
			return errors.New("foreman host prepare takes the spec, as base64 JSON")
		}
		var spec hostSpec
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
		found := map[string]hostEvidence{}
		for _, key := range args {
			found[key] = evidenceFiles(evidenceDir(key))
		}
		return enc.Encode(found)
	case "bundle":
		if len(args) != 3 {
			return errors.New("foreman host bundle takes DIR FROM FILE")
		}
		b, err := bundleWork(args[0], args[1], hostPath(args[2]))
		if err != nil {
			return err
		}
		return enc.Encode(b)
	case "status":
		found := map[string]hostWorktree{}
		for _, dir := range args {
			found[dir] = worktreeStatus(dir)
		}
		return enc.Encode(found)
	case "remove":
		if len(args) != 4 {
			return errors.New("foreman host remove takes REPO DIR BRANCH HEAD")
		}
		// REPO as the Mac names it, ~/ for the home directory; DIR as the host gave it.
		deleted, err := removeWorktree(hostPath(args[0]), args[1], args[2], args[3])
		if err != nil {
			return err
		}
		return enc.Encode(map[string]bool{"deleted": deleted})
	}
	return fmt.Errorf("foreman host has no %q", argv[0])
}

// hostPath is p with a leading ~/ in this machine's home directory.
func hostPath(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

// homePath is p with this machine's home directory as ~/, for another machine to read as its own.
func homePath(p string) string {
	if rest, ok := strings.CutPrefix(p, home+"/"); ok {
		return "~/" + rest
	}
	return p
}

// hostPrepare makes the worktree the spec asks for, as a dispatch on the Mac would, cloning the
// repo first when this host has no checkout of it, and empties the agent's evidence directory.
func hostPrepare(spec hostSpec) (hostPrepared, error) {
	var p hostPrepared
	logf := func(line string) { p.Log = append(p.Log, line) }
	repo := hostPath(spec.Repo)
	if !exists(repo) {
		if spec.Origin == "" {
			return p, fmt.Errorf("no checkout at %s to work in", tilde(repo))
		}
		logf("Cloning " + spec.Origin + " to " + tilde(repo))
		if _, err := shFor(fetchTimeout, "", "git", "clone", "--quiet", spec.Origin, repo); err != nil {
			return p, fmt.Errorf("cloning %s: %w", spec.Origin, err)
		}
	}
	if spec.BranchPrefix != "" {
		branchPrefix = spec.BranchPrefix
	}
	var err error
	p.Dir = repo
	switch {
	case spec.Kind == "ticket" && spec.Worktree:
		issue := Issue{Key: spec.Key, Summary: spec.Summary}
		p.Dir, p.Branch, err = prepareWorktree(repo, repo+"-"+strings.ToLower(spec.Key), issue, spec.Last, logf)
	case spec.Kind == "task" && spec.Worktree:
		p.Dir = fmt.Sprintf("%s-task-%d", repo, spec.N)
		p.Branch, err = prepareTaskWorktree(repo, p.Dir, spec.Title, spec.N, spec.Base, logf)
	case spec.Kind == "ticket" || spec.Kind == "task":
		p.Branch, err = workBranch(repo)
	default:
		return p, fmt.Errorf("no %q to prepare", spec.Kind)
	}
	if err != nil {
		return p, err
	}
	if err := resetEvidence(spec.Key); err != nil {
		return p, err
	}
	p.From, p.Evidence, p.EvidenceRoot = headCommit(p.Dir), evidenceDir(spec.Key), evidenceRoot
	return p, nil
}

// evidenceFiles lists the regular files under dir.
func evidenceFiles(dir string) hostEvidence {
	ev := hostEvidence{Dir: dir, Files: []hostFile{}}
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		st, err := e.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		ev.Files = append(ev.Files, hostFile{Path: rel, Size: st.Size(), Mod: st.ModTime().Unix()})
		return nil
	})
	return ev
}

// bundleWork writes the commits dir's HEAD has since from to file, a git bundle, when it has any.
// With no from, the whole history goes.
func bundleWork(dir, from, file string) (hostBundle, error) {
	head := headCommit(dir)
	if head == "" {
		return hostBundle{}, fmt.Errorf("%s has no commit", tilde(dir))
	}
	b := hostBundle{Head: head}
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
	if _, err := sh("", "git", args...); err != nil {
		return b, err
	}
	b.Bundle = file
	return b, nil
}

func worktreeStatus(dir string) hostWorktree {
	if !exists(dir) {
		return hostWorktree{}
	}
	w := hostWorktree{Exists: true}
	w.Branch, w.Head = worktreeHead(dir)
	if out, err := sh(dir, "git", "status", "--porcelain"); err == nil {
		w.Dirty = strings.TrimSpace(out) != ""
	}
	return w
}
