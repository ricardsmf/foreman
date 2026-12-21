package place

// The host's side of a dispatch on an agent host: foreman there prepares the worktree, bundles the
// agent's work and hands back its evidence. cli's host.go runs these as foreman host, which this
// machine reaches through Rex (rex's hosts_cli.go).

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"

	"foreman/internal/paths"
)

// HostForemanBin is foreman on a host, from the home directory a host command starts in.
const HostForemanBin = "./.local/bin/foreman"

// FileSum is the SHA-256 of the file at p, "" when it can't be read: the dispatching machine
// compares a host's foreman with the build it keeps for it, byte for byte.
func FileSum(p string) string {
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

// HostFile is a file of an agent's evidence on the host: its path in the evidence directory, size
// and modification time in seconds.
type HostFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Mod  int64  `json:"mod"`
}

type HostEvidence struct {
	Dir   string     `json:"dir"`
	Files []HostFile `json:"files"`
}

// HostBundle is an agent's branch since it started, as a git bundle on the host; Bundle is "" when
// it has no commit of its own.
type HostBundle struct {
	Head   string `json:"head"`
	Bundle string `json:"bundle,omitempty"`
}

// HostWorktree is what cleanup needs of a worktree on the host.
type HostWorktree struct {
	Exists bool   `json:"exists"`
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	Dirty  bool   `json:"dirty,omitempty"`
}

// homePath is p with this machine's home directory as ~/, for another machine to read as its own.
func homePath(p string) string {
	if rest, ok := strings.CutPrefix(p, paths.Home+"/"); ok {
		return "~/" + rest
	}
	return p
}
