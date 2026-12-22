package config

// config.json: the settings that are mine by default and another machine's or person's by this file.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"foreman/internal/paths"
)

// Settings that depend on whose Jira and whose branches these are. The defaults are mine;
// ~/.config/foreman/config.json overrides any of them.
var (
	File           = filepath.Join(paths.Home, ".config", "foreman", "config.json")
	Site           = "https://bloqit.atlassian.net"
	CloudID        = "1eb9eb54-74a9-4d94-8eb1-a1a7696be552" // bloqit.atlassian.net
	DefaultProject = "FLD"
	BranchPrefix   = "rf/"
	// ReviewCheck is the commit status that fails until a PR has the reviews its repo asks for, and
	// IgnoreChecks the checks that say nothing about the code, such as the job that posts it.
	ReviewCheck  = "review-tier"
	IgnoreChecks = []string{"post review-tier status"}
	// DraftPrs are the repos, by their checkout's directory name, whose agents may push their branch
	// and open a draft PR of it.
	DraftPrs = []string{"reports-app"}
)

type config struct {
	Site           *string `json:"site"`
	CloudID        *string `json:"cloudId"`
	DefaultProject *string `json:"defaultProject"`
	BranchPrefix   *string `json:"branchPrefix"`
	// ReviewCheck names the commit status that says whether a PR's reviews are in; "" for none.
	ReviewCheck *string `json:"reviewCheck"`
	// IgnoreChecks replaces the checks left out of a PR's CI state.
	IgnoreChecks *[]string `json:"ignoreChecks"`
	// DraftPrs replaces the repos whose agents may open a draft PR.
	DraftPrs *[]string `json:"draftPrs"`
	// Hosts are the machines a dispatch's agent can run on instead of this one: none unless named.
	Hosts []Host `json:"hosts"`
	// Roots replaces the directories whose checkouts are the repos; ~/ is the home directory.
	Roots *[]string `json:"roots"`
	// PrRoots replaces those of them whose checkouts' PRs the board lists.
	PrRoots *[]string `json:"prRoots"`
}

// OpensDraftPrs is whether agents may push and open draft PRs in the repo, by its checkout's directory
// name.
func OpensDraftPrs(repo string) bool { return slices.Contains(DraftPrs, repo) }

// LoadConfig applies the config file, if there is one, over the defaults.
func LoadConfig() error {
	b, err := os.ReadFile(File)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var c config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	// A misspelt key would otherwise be ignored without a word.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return fmt.Errorf("%s: %w", paths.Tilde(File), err)
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&Site, c.Site)
	set(&CloudID, c.CloudID)
	set(&DefaultProject, c.DefaultProject)
	set(&BranchPrefix, c.BranchPrefix)
	set(&ReviewCheck, c.ReviewCheck)
	if c.IgnoreChecks != nil {
		IgnoreChecks = *c.IgnoreChecks
	}
	if c.DraftPrs != nil {
		DraftPrs = *c.DraftPrs
	}
	Hosts = c.Hosts
	roots := func(dst *[]string, v *[]string) {
		if v == nil {
			return
		}
		*dst = nil
		for _, r := range *v {
			*dst = append(*dst, paths.ExpandHome(r))
		}
	}
	roots(&paths.RepoRoots, c.Roots)
	roots(&PrRoots, c.PrRoots)
	Site = strings.TrimRight(Site, "/")
	return nil
}

// An Host is a host as config.json's hosts names it: its label is Rex's (rex hosts), and a
// repo whose origin is under one of owners dispatches there.
type Host struct {
	Label  string   `json:"label"`
	Owners []string `json:"owners"`
}

var Hosts []Host

// PrRoots are the roots whose checkouts' PRs the board lists; config.json's PrRoots replaces them.
// Only work checkouts by default: ~/projects holds third-party clones whose PRs are noise here.
var PrRoots = []string{filepath.Join(paths.Home, "work", "code")}
